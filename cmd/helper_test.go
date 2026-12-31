// SPDX-License-Identifier: MIT

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// syncBuffer is an output buffer that is safe for concurrent writers: streaming commands
// write from the goroutines of the connection.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lineBuffer is a syncBuffer that signals on lines every line written to it, so that a test
// can act once a streaming command has printed a record.
type lineBuffer struct {
	syncBuffer
	lines chan struct{}
}

func newLineBuffer() *lineBuffer { return &lineBuffer{lines: make(chan struct{}, 1024)} }

func (b *lineBuffer) Write(p []byte) (int, error) {
	n, err := b.syncBuffer.Write(p)
	for range bytes.Count(p[:n], []byte("\n")) {
		select {
		case b.lines <- struct{}{}:
		default:
		}
	}
	return n, err
}

// runTo is run with stdout written to stdout as well.
func runTo(t testing.TB, stdout *lineBuffer, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr syncBuffer
	code := Run(ctx, args, stdout, &stderr)
	return result{stdout.String(), stderr.String(), code}
}

// result is the outcome of one invocation of dnp3ctl.
type result struct {
	stdout, stderr string
	code           int
}

// run executes dnp3ctl with args, as the process would.
func run(t testing.TB, args ...string) result {
	t.Helper()
	return runCtx(t, context.Background(), args...)
}

func runCtx(t testing.TB, ctx context.Context, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var stdout, stderr syncBuffer
	code := Run(ctx, args, &stdout, &stderr)
	return result{stdout.String(), stderr.String(), code}
}

// want fails the test unless the exit code is code.
func (r result) want(t testing.TB, code int) result {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit code %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, code, r.stdout, r.stderr)
	}
	return r
}

// has fails the test unless stdout contains every one of subs.
func (r result) has(t testing.TB, subs ...string) result {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.stdout, s) {
			t.Errorf("stdout does not contain %q:\n%s", s, r.stdout)
		}
	}
	return r
}

// errHas fails the test unless stderr contains every one of subs.
func (r result) errHas(t testing.TB, subs ...string) result {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.stderr, s) {
			t.Errorf("stderr does not contain %q:\n%s", s, r.stderr)
		}
	}
	return r
}

// decode parses stdout as one JSON document into v.
func (r result) decode(t testing.TB, v any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(r.stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("stdout is not the expected JSON: %v\n%s", err, r.stdout)
	}
}

// lines parses stdout as JSON Lines.
func (r result) lines(t testing.TB) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(r.stdout), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("stdout line is not JSON: %v\n%s", err, line)
		}
		out = append(out, m)
	}
	return out
}

// errorCode returns the code of the JSON error object on stdout.
func (r result) errorCode(t testing.TB) (kind, code string) {
	t.Helper()
	var env struct {
		Error struct{ Kind, Code, Message string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &env); err != nil || env.Error.Code == "" {
		t.Fatalf("stdout is not a JSON error object: %v\n%s", err, r.stdout)
	}
	return env.Error.Kind, env.Error.Code
}

// target returns the flags that address st.
func target(st *stationtest.Station) []string {
	return []string{"--ip", st.Host, "--port", strconv.Itoa(int(st.Port)), "--timeout", "5000"}
}

// cli runs `dnp3ctl client <sub…>` against st with extra flags.
func cli(t testing.TB, st *stationtest.Station, args ...string) result {
	t.Helper()
	n := 1
	if args[0] == "file" || args[0] == "unsolicited" {
		n = 2
	}
	full := append([]string{"client"}, args[:n]...)
	full = append(full, target(st)...)
	return run(t, append(full, args[n:]...)...)
}

// eventuallyLimit bounds eventually. It is a limit on a step that has to succeed, not a
// measure of time: long, so that a slow machine (one processor, a Windows runner) does not
// fail a test that is right, and a passing test does not wait for it.
const eventuallyLimit = 30 * time.Second

// eventually polls cond until it holds, for up to eventuallyLimit.
func eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(eventuallyLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
