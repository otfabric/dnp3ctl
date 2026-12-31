//go:build interop

// SPDX-License-Identifier: MIT

// Package interop runs dnp3ctl, as a master, against outstations of independent DNP3
// implementations: the reference images of otfabric/dnp3-interop, pinned by digest. It
// shows that the commands of dnp3ctl work with them; what go-dnp3 itself is verified
// against is in go-dnp3's INTEROPERABILITY.md. Docker is needed: without it the suite
// skips, or fails with DNP3CTL_REQUIRE_INTEROP=1 (make interop sets it).
package interop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/cmd"
)

// The reference outstations of otfabric/dnp3-interop v0.13.3 (opendnp3 3.1.2, DSC go-dnp3
// v0.11.0, cB-Sigma dnp3 v0.3.2, dnp3py 0.6.0), by multi-arch index digest from the
// release's manifest.json. Moving to another release means changing these constants. An
// image can be overridden for a candidate: DNP3CTL_INTEROP_<NAME>_IMAGE.
const (
	interopRelease = "v0.13.3"
	opendnp3Image  = "ghcr.io/otfabric/dnp3-interop-opendnp3@sha256:507239db407b77f783ccdfe54cce509102c7fa97ab1abc0f3be38b755e8dc81f"
	dscImage       = "ghcr.io/otfabric/dnp3-interop-dscsystems@sha256:63eb07e0756964563bad8176ab9080e4b71cdb4a0a301733f764a661954f5703"
	cbsigmaImage   = "ghcr.io/otfabric/dnp3-interop-cbsigma@sha256:253e5127a2c3bbbd42473d2f11e2fee1b378985f92edf437d40ae7cc80ac9e3e"
	dnp3pyImage    = "ghcr.io/otfabric/dnp3-interop-dnp3py@sha256:e2825a1e3cec43994553877013047a5611f2e4093d42aaa635a838a6b89f25c8"
)

// adapter is a reference image and the fixture its outstation serves: the baseline, or for
// dnp3py, whose outstation lacks some of its types, the baseline within what it serves.
type adapter struct{ name, image, fixture string }

func adapters() []adapter {
	out := []adapter{
		{"opendnp3", opendnp3Image, "baseline"}, {"dscsystems", dscImage, "baseline"},
		{"cbsigma", cbsigmaImage, "baseline"}, {"dnp3py", dnp3pyImage, "dnp3py"},
	}
	for i, a := range out {
		if v := os.Getenv("DNP3CTL_INTEROP_" + strings.ToUpper(a.name) + "_IMAGE"); v != "" {
			out[i].image = v
		}
	}
	return out
}

// docker runs the docker command with args, never through a shell.
func docker(args ...string) (string, string, error) {
	var out, errb bytes.Buffer
	c := exec.Command("docker")
	c.Args = append(c.Args, args...)
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	return out.String(), errb.String(), err
}

func requireDocker(t *testing.T) {
	t.Helper()
	if _, _, err := docker("version", "--format", "{{.Server.Version}}"); err != nil {
		skipUnlessRequired(t, "Docker is not available: %v", err)
	}
}

// skipUnlessRequired skips the test, or fails it with DNP3CTL_REQUIRE_INTEROP=1, where
// every peer must run.
func skipUnlessRequired(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("DNP3CTL_REQUIRE_INTEROP") == "1" {
		t.Fatalf("DNP3CTL_REQUIRE_INTEROP=1: "+format, args...)
	}
	t.Skipf(format+" (set DNP3CTL_REQUIRE_INTEROP=1 to fail instead)", args...)
}

// capabilities is the part of print-capabilities (dnp3-interop contract 1.6) the suite
// reads.
type capabilities struct {
	Roles struct {
		Server bool `json:"server"`
	} `json:"roles"`
	PointTypes []string `json:"pointTypes"`
}

// point is a point of a fixture.
type point struct {
	Index    uint32          `json:"index"`
	Value    json.RawMessage `json:"value"`
	Selected bool            `json:"selectRequired"`
}

// fixture is the part of a fixture (dnp3-interop fixture format 1.0) the suite
// reads, from the image it runs against, so that the expectations cannot drift from what
// the outstation serves.
type fixture struct {
	Outstation struct {
		Address       uint16 `json:"address"`
		MasterAddress uint16 `json:"masterAddress"`
	} `json:"outstation"`
	BinaryInputs  []point `json:"binaryInputs"`
	Counters      []point `json:"counters"`
	AnalogInputs  []point `json:"analogInputs"`
	BinaryOutputs []point `json:"binaryOutputs"`
}

var seq atomic.Int64

// outstation runs the reference outstation of a with its fixture until the test
// ends, and returns the flags of dnp3ctl that reach it and the fixture.
func outstation(t *testing.T, a adapter) ([]string, *fixture) {
	t.Helper()
	out, stderr, err := docker("run", "--rm", a.image, "print-capabilities")
	if err != nil {
		t.Fatalf("print-capabilities: %v\n%s", err, stderr)
	}
	var caps capabilities
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatalf("capabilities are not JSON: %v", err)
	}
	if !caps.Roles.Server {
		skipUnlessRequired(t, "%s has no outstation", a.name)
	}
	file := "/fixtures/" + a.fixture + "/fixture.json"
	out, stderr, err = docker("run", "--rm", "--entrypoint", "cat", a.image, file)
	if err != nil {
		t.Fatalf("reading the fixture: %v\n%s", err, stderr)
	}
	fx := &fixture{}
	if err := json.Unmarshal([]byte(out), fx); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if len(fx.BinaryInputs) == 0 || len(fx.Counters) == 0 || len(fx.AnalogInputs) == 0 || len(fx.BinaryOutputs) == 0 {
		t.Fatalf("fixture %s lacks the points the suite checks: %+v", file, fx)
	}

	// Docker picks the host port: no port is chosen here and lost to another process
	// before the container takes it.
	name := fmt.Sprintf("dnp3ctl-interop-%s-%d-%d", a.name, os.Getpid(), seq.Add(1))
	if _, stderr, err := docker("run", "-d", "--name", name, "-p", "127.0.0.1::20000", a.image, "server", "--fixture", file); err != nil {
		t.Fatalf("start %s: %v\n%s", a.name, err, stderr)
	}
	t.Cleanup(func() {
		if t.Failed() {
			o, e, _ := docker("logs", "--tail", "60", name)
			t.Logf("%s log:\n%s%s", a.name, o, e)
		}
		_, _, _ = docker("rm", "-f", name)
	})
	// Ready is the file of the contract, never the open port or a delay.
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, _, err := docker("exec", name, "test", "-f", "/run/dnp3-interop/ready"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not ready after 60 s", a.name)
		}
		time.Sleep(100 * time.Millisecond)
	}
	mapped, stderr, err := docker("port", name, "20000/tcp")
	if err != nil {
		t.Fatalf("the port of %s: %v\n%s", a.name, err, stderr)
	}
	ap, err := netip.ParseAddrPort(strings.TrimSpace(strings.SplitN(mapped, "\n", 2)[0]))
	if err != nil {
		t.Fatalf("the port of %s: %q: %v", a.name, mapped, err)
	}
	port := int(ap.Port())
	return []string{"--ip", "127.0.0.1", "--port", strconv.Itoa(port),
		"--outstation", strconv.Itoa(int(fx.Outstation.Address)), "--master", strconv.Itoa(int(fx.Outstation.MasterAddress)),
		"--timeout", "10000"}, fx
}

// result is one invocation of dnp3ctl.
type result struct {
	stdout, stderr string
	code           int
}

func dnp3ctl(t *testing.T, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var out, errb bytes.Buffer
	code := cmd.Run(ctx, args, &out, &errb)
	return result{out.String(), errb.String(), code}
}

// measurements runs a command with --format json and returns the values by type and index.
func measurements(t *testing.T, args ...string) map[string]any {
	t.Helper()
	r := dnp3ctl(t, append(args, "--format", "json")...)
	if r.code != 0 {
		t.Fatalf("dnp3ctl %s: exit code %d\n%s%s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	var res struct {
		Measurements []struct {
			Type  string `json:"type"`
			Index uint32 `json:"index"`
			Value any    `json:"value"`
			Event bool   `json:"event"`
		} `json:"measurements"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	out := map[string]any{}
	for _, m := range res.Measurements {
		if !m.Event {
			out[m.Type+"/"+strconv.FormatUint(uint64(m.Index), 10)] = m.Value
		}
	}
	return out
}

func number(raw json.RawMessage) float64 {
	var f float64
	_ = json.Unmarshal(raw, &f)
	return f
}

// The one-shot commands of dnp3ctl against each reference outstation: an integrity poll
// returns the static values of the fixture, a read of one object returns them, a control
// is executed and read back, a time synchronization and a delay measurement succeed.
func TestCommandsAgainstReferenceOutstations(t *testing.T) {
	requireDocker(t)
	t.Logf("dnp3-interop %s", interopRelease)
	for _, a := range adapters() {
		t.Run(a.name, func(t *testing.T) {
			target, fx := outstation(t, a)

			poll := measurements(t, append([]string{"client", "poll"}, target...)...)
			for _, p := range fx.BinaryInputs {
				var want bool
				_ = json.Unmarshal(p.Value, &want)
				if got, ok := poll["binary-input/"+strconv.Itoa(int(p.Index))]; !ok || got != want {
					t.Errorf("poll: binary input %d = %v, want %v", p.Index, got, want)
				}
			}
			for _, p := range fx.Counters {
				if got, ok := poll["counter/"+strconv.Itoa(int(p.Index))].(float64); !ok || got != number(p.Value) {
					t.Errorf("poll: counter %d = %v, want %v", p.Index, poll["counter/"+strconv.Itoa(int(p.Index))], number(p.Value))
				}
			}

			read := measurements(t, append([]string{"client", "read", "--object", "g30"}, target...)...)
			for _, p := range fx.AnalogInputs {
				got, ok := read["analog-input/"+strconv.Itoa(int(p.Index))].(float64)
				if !ok || math.Abs(got-number(p.Value)) > 1e-3 {
					t.Errorf("read g30: analog input %d = %v, want %v", p.Index, read["analog-input/"+strconv.Itoa(int(p.Index))], number(p.Value))
				}
			}

			// A control of the first binary output that needs no select, direct, then the
			// output read back. A fixture without one checks no control: that fails.
			operated := false
			for _, p := range fx.BinaryOutputs {
				if p.Selected {
					continue
				}
				operated = true
				idx := strconv.Itoa(int(p.Index))
				r := dnp3ctl(t, append([]string{"client", "operate", "--yes", "--type", "crob", "--index", idx, "--op", "latch-on", "--mode", "direct"}, target...)...)
				if r.code != 0 || !strings.Contains(r.stdout, "SUCCESS") {
					t.Errorf("operate crob %s: exit code %d\n%s%s", idx, r.code, r.stdout, r.stderr)
					break
				}
				out := measurements(t, append([]string{"client", "read", "--object", "g10", "--range", idx + "-" + idx}, target...)...)
				if out["binary-output/"+idx] != true {
					t.Errorf("binary output %s after latch-on: %v", idx, out["binary-output/"+idx])
				}
				break
			}
			if !operated {
				t.Errorf("fixture %s has no binary output without select: the control is not checked", a.fixture)
			}

			if r := dnp3ctl(t, append([]string{"client", "time-sync", "--yes"}, target...)...); r.code != 0 {
				t.Errorf("time-sync: exit code %d\n%s%s", r.code, r.stdout, r.stderr)
			}
			if r := dnp3ctl(t, append([]string{"client", "ping", "--count", "2", "--interval", "100"}, target...)...); r.code != 0 {
				t.Errorf("ping: exit code %d\n%s%s", r.code, r.stdout, r.stderr)
			}
			// A refusal of the outstation is exit code 6: an object it does not have.
			if r := dnp3ctl(t, append([]string{"client", "operate", "--yes", "--type", "crob", "--index", "999", "--op", "latch-on", "--mode", "direct"}, target...)...); r.code != 6 {
				t.Errorf("operate of an index the outstation does not have: exit code %d, want 6\n%s%s", r.code, r.stdout, r.stderr)
			}
		})
	}
}
