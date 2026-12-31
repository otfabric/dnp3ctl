// SPDX-License-Identifier: MIT

package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// validArgs are arguments that make each client command a valid request, the required
// flags included, and --yes for those that change the outstation. A command missing here fails TestEveryClientCommandRejectsBadInput:
// every command is in the table.
func validArgs(t *testing.T) map[string][]string {
	in := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string][]string{
		"client assign-class":        {"--class", "2", "--object", "g30", "--yes"},
		"client attributes":          nil,
		"client clear-restart":       {"--yes"},
		"client file get":            {"--path", "/readme.txt", "--output", "-"},
		"client file info":           {"--path", "/readme.txt"},
		"client file ls":             nil,
		"client file put":            {"--input", in, "--path", "/x", "--yes"},
		"client file rm":             {"--path", "/x", "--yes"},
		"client freeze":              {"--yes"},
		"client manage":              {"--function", "save-configuration", "--yes"},
		"client monitor":             {"--duration", "1"},
		"client operate":             {"--type", "crob", "--index", "0", "--op", "latch-on", "--yes"},
		"client ping":                {"--count", "1"},
		"client poll":                nil,
		"client read":                {"--object", "g30"},
		"client restart":             {"--type", "warm", "--yes"},
		"client time-sync":           {"--yes"},
		"client unsolicited disable": {"--yes"},
		"client unsolicited enable":  {"--yes"},
		"client write-attribute":     {"--variation", "location", "--value", "x", "--yes"},
		"client write-deadband":      {"--index", "0", "--value", "0.5", "--yes"},
	}
}

// connecting returns the paths ("client poll") of the client commands that talk to an
// outstation, and the required flags of each.
func connecting(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() && !c.HasSubCommands() && c.Flags().Lookup("outstation") != nil {
			var required []string
			c.LocalFlags().VisitAll(func(f *pflag.Flag) {
				if f.Annotations[cobra.BashCompOneRequiredFlag] != nil {
					required = append(required, "--"+f.Name)
				}
			})
			out[strings.TrimPrefix(c.CommandPath(), "dnp3ctl ")] = required
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCmd())
	if len(out) < 20 {
		t.Fatalf("found %d client commands", len(out))
	}
	return out
}

// connections returns how many connections the outstation has logged.
func connections(st *stationtest.Station) int {
	n := 0
	for _, e := range st.Events() {
		if e.Event == "connected" {
			n++
		}
	}
	return n
}

// Every command that talks to an outstation rejects bad input before it sends anything,
// with the documented exit code and, with --format json, the JSON error object on stdout
// (docs/exitcodes.md): an unknown flag, a value a flag cannot hold and a missing required
// flag are usage errors (2); a flag combination that makes no sense, an environment
// variable that cannot be parsed and an unknown --format are invalid input (3). The
// outstation sees no connection from any of them.
func TestEveryClientCommandRejectsBadInput(t *testing.T) {
	st := stationtest.Start(t, stationtest.Model)
	valid := validArgs(t)
	st.Sync(t)
	before := connections(st)

	for path, required := range connecting(t) {
		base, ok := valid[path]
		if !ok {
			t.Errorf("%s: no valid arguments in validArgs", path)
			continue
		}
		words := strings.Fields(path)
		invoke := func(extra ...string) result {
			args := append(slices.Clone(words), target(st)...)
			args = append(args, base...)
			return run(t, append(args, extra...)...)
		}
		expect := func(what string, r result, code int, kind string) {
			t.Helper()
			if r.code != code {
				t.Errorf("%s, %s: exit code %d, want %d\nstdout: %s\nstderr: %s", path, what, r.code, code, r.stdout, r.stderr)
				return
			}
			if kind == "" {
				return
			}
			if k, _ := r.errorCode(t); k != kind {
				t.Errorf("%s, %s: error kind %q, want %q", path, what, k, kind)
			}
		}

		expect("an unknown flag", invoke("--no-such-flag", "--format", "json"), 2, "usage")
		expect("a negative timeout", invoke("--timeout", "-1", "--format", "json"), 2, "usage")
		expect("a port out of range", invoke("--port", "65536", "--format", "json"), 2, "usage")
		expect("equal link addresses", invoke("--master", "10", "--outstation", "10", "--format", "json"), 3, "invalid_input")
		expect("--url with --ip", invoke("--url", "tcp://127.0.0.1:1", "--format", "json"), 3, "invalid_input")
		r := run(t, append(append(slices.Clone(words), "--url", "http://127.0.0.1", "--format", "json"), base...)...)
		expect("a URL of an unknown scheme", r, 3, "invalid_input")
		expect("an unknown --format", invoke("--format", "yaml"), 3, "")
		if r := invoke("--format", "yaml"); !strings.Contains(r.stderr, `invalid format "yaml"`) {
			t.Errorf("%s: an unknown --format: %s", path, r.stderr)
		}

		t.Setenv("DNP3CTL_TIMEOUT", "soon")
		r = invoke("--format", "json")
		t.Setenv("DNP3CTL_TIMEOUT", "")
		expect("a timeout in the environment that is no number", r, 3, "invalid_input")

		// A command that changes the outstation needs --yes: without it, a usage error.
		if i := slices.Index(base, "--yes"); i >= 0 {
			args := append(slices.Clone(words), target(st)...)
			args = append(append(args, base[:i]...), base[i+1:]...)
			r := run(t, append(args, "--format", "json")...)
			expect("without --yes", r, 2, "usage")
			if r.code == 2 {
				if _, code := r.errorCode(t); code != "confirmation_required" {
					t.Errorf("%s without --yes: code %q, want confirmation_required", path, code)
				}
			}
			// Input that is invalid is that before it is a question of --yes: exit 3.
			bad := append(slices.Clone(args), "--tls-cert", "x.pem", "--format", "json")
			expect("invalid input without --yes", run(t, bad...), 3, "invalid_input")
		}

		for _, flag := range required {
			args := append(slices.Clone(words), target(st)...)
			for i := 0; i < len(base); i++ {
				if base[i] == flag {
					i++ // and its value
					continue
				}
				args = append(args, base[i])
			}
			expect("without "+flag, run(t, append(args, "--format", "json")...), 2, "usage")
		}
	}

	st.Sync(t)
	if n := connections(st) - before; n != 1 {
		t.Errorf("the outstation logged %d connections, only the one of Sync expected: a rejected invocation sent something", n)
	}
}

// The same holds for the commands that do not talk to an outstation.
func TestOtherCommandsRejectBadInput(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("outstation: {address: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(dir, "invalid.yaml")
	if err := os.WriteFile(invalid, []byte("outstation: {address: 70000}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
		err  string
	}{
		{[]string{"version", "extra"}, 2, `unknown command "extra"`},
		{[]string{"version", "--no-such-flag"}, 2, "unknown flag"},
		{[]string{"completion"}, 2, ""},
		{[]string{"completion", "tcsh"}, 2, `invalid argument "tcsh"`},
		{[]string{"client", "objects", "--master", "1"}, 2, "unknown flag: --master"},
		{[]string{"discover"}, 2, `"subnets" not set`},
		{[]string{"discover", "--subnets", "10.0.0.0/33"}, 3, "invalid subnet"},
		{[]string{"discover", "--subnets", "10.0.0.0/8"}, 3, "--force-large-scan"},
		{[]string{"discover", "--subnets", "10.0.0.9-3"}, 3, "below the start"},
		{[]string{"discover", "--subnets", "127.0.0.1", "--ports", "0"}, 3, "invalid port"},
		{[]string{"discover", "--subnets", "127.0.0.1", "--outstations", "70000"}, 3, ""},
		{[]string{"discover", "--subnets", "127.0.0.1", "--parallel", "0"}, 3, ""},
		// The text of a missing file is the system's: "no such file", or on Windows "cannot
		// find the file".
		{[]string{"server", "start", "--config", filepath.Join(dir, "missing.yaml"), "--port", "0"}, 3, "missing.yaml"},
		{[]string{"server", "start", "--config", bad, "--port", "0"}, 3, "yaml"},
		{[]string{"server", "start", "--config", invalid, "--port", "0"}, 3, ""},
		{[]string{"server", "start", "--port", "0", "--udp-peer", "127.0.0.1:1"}, 3, ""},
		{[]string{"server", "generate-config", "--format", "xml"}, 3, `invalid --format "xml"`},
		{[]string{"server", "generate-config", "--output", filepath.Join(dir, "no", "dir", "x.yaml")}, 10, ""},
	} {
		r := run(t, c.args...)
		if r.code != c.code || !strings.Contains(r.stderr, c.err) {
			t.Errorf("dnp3ctl %s: exit code %d, want %d with %q\nstdout: %s\nstderr: %s", strings.Join(c.args, " "), r.code, c.code, c.err, r.stdout, r.stderr)
		}
	}
	// generate-config does not overwrite a model.
	out := filepath.Join(dir, "model.yaml")
	run(t, "server", "generate-config", "--output", out).want(t, 0)
	run(t, "server", "generate-config", "--output", out).want(t, 3)
}

// An environment variable that cannot be parsed stops every command before it runs, with
// exit code 3, and its error follows --format json of the command line (docs/exitcodes.md:
// a fatal error is one JSON error object on stdout when --format json is active). The
// --format of server generate-config is the format of its model: its error stays text.
func TestMalformedEnvironmentFollowsFormat(t *testing.T) {
	t.Setenv("DNP3CTL_PORT", "banana")
	r := run(t, "client", "poll", "--format", "json").want(t, 3)
	if kind, code := r.errorCode(t); kind != "invalid_input" || code != "invalid_input" || r.stderr != "" {
		t.Errorf("JSON error %s/%s, stderr %q", kind, code, r.stderr)
	}
	if !strings.Contains(r.stdout, `DNP3CTL_PORT=\"banana\"`) {
		t.Errorf("the error does not name the variable: %s", r.stdout)
	}
	run(t, "client", "poll", "--format=json").want(t, 3).errorCode(t)
	run(t, "client", "poll").want(t, 3).errHas(t, `error: invalid environment: DNP3CTL_PORT="banana"`)
	run(t, "client", "poll", "--format", "table").want(t, 3).errHas(t, `error: invalid environment`)
	if r := run(t, "server", "generate-config", "--format", "json").want(t, 3); r.stdout != "" || !strings.Contains(r.stderr, "error: invalid environment") {
		t.Errorf("generate-config: stdout %q, stderr %q", r.stdout, r.stderr)
	}
	t.Setenv("DNP3CTL_PORT", "")
	for env, value := range map[string]string{
		"DNP3CTL_RETRIES":  "300",
		"DNP3CTL_SA_USER":  "-1",
		"DNP3CTL_DURATION": "1h",
		"DNP3CTL_PARALLEL": "many",
		"DNP3CTL_INTERVAL": "0x10",
	} {
		t.Setenv(env, value)
		run(t, "version").want(t, 3).errHas(t, "invalid environment: "+env)
		t.Setenv(env, "")
	}
}
