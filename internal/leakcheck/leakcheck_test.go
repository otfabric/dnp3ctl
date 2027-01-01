// SPDX-License-Identifier: MIT

package leakcheck

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// recorder is a testing.TB that keeps its cleanups and errors.
type recorder struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Error(a ...any)   { r.errors = append(r.errors, fmt.Sprint(a...)) }

func (r *recorder) finish() {
	for _, f := range slices.Backward(r.cleanups) {
		f()
	}
}

func shortWait(t *testing.T) {
	old := Wait
	Wait = 200 * time.Millisecond
	t.Cleanup(func() { Wait = old })
}

func TestNoLeak(t *testing.T) {
	shortWait(t)
	r := &recorder{TB: t}
	Check(r)
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() { <-done; close(ended) }()
	close(done)
	<-ended
	r.finish()
	if len(r.errors) != 0 {
		t.Fatalf("errors without a leak: %v", r.errors)
	}
}

func TestGoroutineLeak(t *testing.T) {
	shortWait(t)
	r := &recorder{TB: t}
	Check(r)
	stop := make(chan struct{})
	defer close(stop)
	go func() { <-stop }()
	r.finish()
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "1 goroutines after the test that were not running before") ||
		!strings.Contains(r.errors[0], "TestGoroutineLeak") {
		t.Fatalf("errors %q, want the leaked goroutine and its stack", r.errors)
	}
}

// A goroutine that was running before the check and ends during it does not hide one that
// is left behind: goroutines are told apart, not counted.
func TestEndedGoroutineDoesNotHideALeak(t *testing.T) {
	shortWait(t)
	before := make(chan struct{})
	beforeEnded := make(chan struct{})
	go func() { <-before; close(beforeEnded) }()
	r := &recorder{TB: t}
	Check(r)
	close(before)
	<-beforeEnded
	stop := make(chan struct{})
	defer close(stop)
	go func() { <-stop }()
	r.finish()
	if len(r.errors) != 1 {
		t.Fatalf("errors %q, want the leaked goroutine", r.errors)
	}
}

func TestFDLeak(t *testing.T) {
	if _, ok := openFDs(); !ok {
		t.Skipf("no file descriptor count on %s", runtime.GOOS)
	}
	shortWait(t)
	r := &recorder{TB: t}
	Check(r)
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r.finish()
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "file descriptors after the test") ||
		!strings.Contains(r.errors[0], "character device") {
		t.Fatalf("errors %q, want the open descriptor, described", r.errors)
	}
}

// A socket left open is described with its addresses, to tell which connection it is.
func TestFDLeakDescribesASocket(t *testing.T) {
	if _, ok := openFDs(); !ok {
		t.Skipf("no file descriptor list on %s", runtime.GOOS)
	}
	shortWait(t)
	r := &recorder{TB: t}
	Check(r)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	r.finish()
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "socket "+l.Addr().String()) {
		t.Fatalf("errors %q, want the listener's socket at %s", r.errors, l.Addr())
	}
}

func TestDescribeAClosedDescriptor(t *testing.T) {
	if _, ok := openFDs(); !ok {
		t.Skipf("no file descriptor list on %s", runtime.GOOS)
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	fd := int(f.Fd())
	_ = f.Close()
	if got := describeFD(fd); !strings.HasPrefix(got, "closed since") {
		t.Errorf("describeFD of a closed descriptor: %q", got)
	}
}

// fakeM is a *testing.M whose Run is a function.
type fakeM func() int

func (f fakeM) Run() int { return f() }

func TestMainPassesWithoutALeak(t *testing.T) {
	shortWait(t)
	var out bytes.Buffer
	if code := run(fakeM(func() int { return 0 }), &out); code != 0 || out.Len() != 0 {
		t.Fatalf("code %d, output %q", code, out.String())
	}
}

func TestMainKeepsTheCodeOfFailedTests(t *testing.T) {
	shortWait(t)
	var out bytes.Buffer
	if code := run(fakeM(func() int { return 3 }), &out); code != 3 || out.Len() != 0 {
		t.Fatalf("code %d, output %q", code, out.String())
	}
}

func TestMainFailsOnALeak(t *testing.T) {
	shortWait(t)
	stop := make(chan struct{})
	defer close(stop)
	var out bytes.Buffer
	code := run(fakeM(func() int {
		go func() { <-stop }()
		return 0
	}), &out)
	if code != 1 || !strings.Contains(out.String(), "goroutines after the test") {
		t.Fatalf("code %d, output %q", code, out.String())
	}
}

func TestParseStacksSkipsWhatIsNoStack(t *testing.T) {
	ids, stacks := parseStacks([]byte("goroutine 7 [running]:\nmain.f()\n\nnot a stack\n\ngoroutine 9 [chan receive]:\nmain.g()"))
	if len(ids) != 2 || !ids[7] || !ids[9] || len(stacks) != 2 {
		t.Fatalf("ids %v", ids)
	}
}

// Main is what a TestMain calls: it runs the tests and reports to stderr.
func TestMainRunsTheTests(t *testing.T) {
	shortWait(t)
	ran := false
	if code := Main(fakeM(func() int { ran = true; return 0 })); code != 0 || !ran {
		t.Fatalf("code %d, ran %v", code, ran)
	}
}

// The receiver of os/signal runs as long as the process once signal.Notify started it: it
// belongs to no test and is no leak.
func TestSignalReceiverIsNoLeak(t *testing.T) {
	shortWait(t)
	r := &recorder{TB: t}
	Check(r)
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	signal.Stop(c)
	r.finish()
	if len(r.errors) != 0 {
		t.Fatalf("errors for the signal receiver: %v", r.errors)
	}
}

// A test run is no fuzzing run: Main checks it.
func TestNotFuzzing(t *testing.T) {
	if fuzzing() {
		t.Fatal("fuzzing() in a test run")
	}
}
