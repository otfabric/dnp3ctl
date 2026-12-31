// SPDX-License-Identifier: MIT

package cmd

import (
	"bufio"
	"context"
	"encoding/hex"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// example is one invocation of dnp3ctl in a shell block of the README, with the variables
// the block exported before it.
type example struct {
	line int
	args []string
	env  map[string]string
}

// readmeExamples returns the invocations of dnp3ctl in the shell blocks (bash, powershell,
// console) of README.md: a line that starts with dnp3ctl or "$ dnp3ctl", or a part of a
// line after "&&", up to a pipe or a redirection. The block of the command synopsis
// ("dnp3ctl [command] [flags]") is no example and is left out.
func readmeExamples(t *testing.T) []example {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var (
		out      []example
		inShell  bool
		block    []example
		synopsis bool
		env      map[string]string
	)
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if fence, ok := strings.CutPrefix(line, "```"); ok {
			if inShell {
				if !synopsis {
					out = append(out, block...)
				}
				inShell, block, synopsis = false, nil, false
				continue
			}
			inShell = fence == "bash" || fence == "console" || fence == "powershell" || fence == "sh"
			env = map[string]string{}
			continue
		}
		if !inShell {
			continue
		}
		if strings.HasPrefix(line, "dnp3ctl [command]") {
			synopsis = true
		}
		if kv, ok := strings.CutPrefix(line, "export "); ok {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env[k] = v
			}
			continue
		}
		for part := range strings.SplitSeq(line, "&&") {
			part = strings.TrimPrefix(strings.TrimSpace(part), "$ ")
			if !strings.HasPrefix(part, "dnp3ctl ") {
				continue
			}
			if i := strings.IndexAny(part, "|>"); i >= 0 {
				part = part[:i]
			}
			words := shellWords(t, part)
			e := example{line: n, args: words[1:], env: map[string]string{}}
			maps.Copy(e.env, env)
			block = append(block, e)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// shellWords splits s at spaces outside double quotes.
func shellWords(t *testing.T, s string) []string {
	t.Helper()
	var (
		words  []string
		cur    strings.Builder
		quoted bool
		inWord bool
	)
	for _, r := range s {
		switch {
		case r == '"':
			quoted, inWord = !quoted, true
		case r == ' ' && !quoted:
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quoted {
		t.Fatalf("README: unbalanced quotes in %q", s)
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// flagValue returns the value of --name in args and its index, or -1.
func flagValue(args []string, name string) (string, int) {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1], i + 1
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, i
		}
	}
	return "", -1
}

// setFlag sets --name to value: in place when args has it, else appended.
func setFlag(args []string, name, value string) []string {
	if _, i := flagValue(args, name); i >= 0 {
		args[i] = value
		return args
	}
	return append(args, name, value)
}

// The examples of the README are invocations dnp3ctl accepts. Each runs in a directory
// that holds the files the examples name; an example that addresses an outstation by --ip,
// a tcp:// URL or a subnet to discover runs against the simulated outstation, as does one
// whose block exported its address. A long-running command is bounded (--duration, --count);
// a server listens on a free port. What it may not do is end as a usage error (exit code
// 2) or an invalid input (3): the flags, values and their combination of every example are
// valid. An example sent to the outstation must also reach it: not 4 (transport) nor 5
// (timeout); a refusal (6) or a partial result (7) of an object or file the model does not
// have is the outstation's answer, and fine.
func TestReadmeExamplesRun(t *testing.T) {
	st := stationtest.Start(t, stationtest.Model)
	port := strconv.Itoa(int(st.Port))
	closed := strconv.Itoa(int(stationtest.FreePort(t)))
	dir := t.TempDir()
	certs := stationtest.NewCerts(t)
	copyFile := func(from, to string) {
		data, err := os.ReadFile(filepath.Clean(from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for to, from := range map[string]string{
		"ca.pem": certs.CA, "scada.pem": certs.ClientCert, "scada.key": certs.ClientKey,
		"server.pem": certs.ServerCert, "server.key": certs.ServerKey, "rtu.pem": certs.ClientCert, "rtu.key": certs.ClientKey,
	} {
		copyFile(from, to)
	}
	key := []byte(hex.EncodeToString([]byte("0123456789abcdef")))
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("outstation10.update.key", key)
	write("outstation.update.key", key)
	write("settings.xml", []byte("<settings/>\n"))
	write("today.csv", []byte("a,b\n"))
	for i, name := range []string{"rtu10.yaml", "rtu11.yaml", "rtu12.yaml"} {
		write(name, []byte(strings.Replace(stationtest.Model, "address: 10", "address: "+strconv.Itoa(10+i), 1)))
	}
	examples := readmeExamples(t)
	if len(examples) < 80 {
		t.Fatalf("found %d examples in README.md: the parser missed some", len(examples))
	}
	t.Chdir(dir)
	for _, e := range examples {
		args := slices.Clone(e.args)
		for i, a := range args {
			// Absolute paths of key files: the file of that name here.
			if strings.HasPrefix(a, "/etc/") {
				args[i] = path.Base(a)
			}
		}
		// Host names of the documentation (example.net) are not looked up: the address of
		// a closed port of this host stands in for them.
		for _, f := range []string{"--url", "--dial"} {
			if u, i := flagValue(args, f); i >= 0 && strings.Contains(u, ".example.net") {
				scheme, _, _ := strings.Cut(u, "://")
				args[i] = scheme + "://127.0.0.1:" + closed
			}
		}
		toStation := false
		if _, i := flagValue(args, "--ip"); i >= 0 {
			args[i] = st.Host
			args = setFlag(args, "--port", port)
			toStation = true
		}
		if u, i := flagValue(args, "--url"); i >= 0 && strings.HasPrefix(u, "tcp://") {
			args[i] = "tcp://" + st.Addr()
			toStation = true
		}
		for k, v := range e.env {
			if k == "DNP3CTL_URL" && strings.HasPrefix(v, "tcp://") {
				e.env[k] = "tcp://" + st.Addr()
				toStation = true
			}
		}
		if _, i := flagValue(args, "--outstation"); i >= 0 && toStation {
			// The examples of several outstations behind one port name addresses 11 and
			// 12; the simulated outstation is 10.
			args[i] = "10"
		}
		switch strings.Join(args[:min(2, len(args))], " ") {
		case "client monitor":
			args = setFlag(setFlag(args, "--duration", "1"), "--count", "1")
		case "client ping":
			args = setFlag(setFlag(args, "--count", "2"), "--interval", "100")
		case "server start":
			args = setFlag(args, "--duration", "1")
			if _, i := flagValue(args, "--serial"); i < 0 {
				if _, i := flagValue(args, "--dial"); i < 0 {
					args = setFlag(args, "--port", "0")
				}
			}
		}
		if len(args) > 0 && args[0] == "discover" {
			args = setFlag(setFlag(args, "--subnets", st.Host), "--ports", port)
			toStation = true
		}
		if len(args) > 0 && args[0] == "client" {
			if _, i := flagValue(args, "--timeout"); i < 0 {
				args = append(args, "--timeout", "3000")
			}
			if _, i := flagValue(args, "--listen"); i >= 0 {
				// No outstation connects to it: the command ends at its timeout (4).
				args = setFlag(args, "--timeout", "300")
			}
		}
		for k, v := range e.env {
			t.Setenv(k, v)
		}
		var r result
		if strings.Join(args[:min(2, len(args))], " ") == "server start" {
			r = runUntilFirstLine(t, args...)
		} else {
			r = run(t, args...)
		}
		for k := range e.env {
			t.Setenv(k, "")
		}
		bad := r.code == 2 || r.code == 3 || toStation && (r.code == 4 || r.code == 5)
		if bad {
			t.Errorf("README.md:%d: dnp3ctl %s\nran as dnp3ctl %s: exit code %d\nstderr:\n%s",
				e.line, strings.Join(e.args, " "), strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

// runUntilFirstLine runs a streaming command and stops it as a signal does once it has
// written its first line (a server's listening event), or when it ends by itself (its
// --duration, or an error).
func runUntilFirstLine(t *testing.T, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stdout := newLineBuffer()
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- Run(ctx, args, stdout, &stderr) }()
	var code int
	select {
	case <-stdout.lines:
		cancel()
		code = <-done
	case code = <-done:
	}
	return result{stdout.String(), stderr.String(), code}
}
