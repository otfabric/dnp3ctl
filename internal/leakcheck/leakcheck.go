// SPDX-License-Identifier: MIT

// Package leakcheck checks that tests leave no goroutines and, on Linux and macOS, no open
// file descriptors behind them. It is test infrastructure: only tests and the test
// outstation of package stationtest import it.
//
// Goroutines are told apart by their IDs, not counted: a goroutine that was running before
// and ended during the test does not hide one the test left behind (standards/concurrency.md,
// TEST-006).
package leakcheck

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"
)

// Wait is how long a check waits for the goroutines and descriptors of a test to end after
// its cleanups have run: a connection the client closed ends on the outstation's side a
// moment later.
var Wait = 10 * time.Second

// snapshot is what was running, and how many descriptors were open, when a check began.
type snapshot struct {
	goroutines map[uint64]bool
	fds        map[int]bool
	countFDs   bool
}

func take() snapshot {
	warmUp()
	ids, _ := goroutines()
	fds, ok := openFDs()
	return snapshot{goroutines: ids, fds: fds, countFDs: ok}
}

// leaks waits up to Wait for every goroutine started since s to end and for the descriptor
// count to return to that of s, and describes what is left, or returns "".
func (s snapshot) leaks() string {
	deadline := time.Now().Add(Wait)
	for {
		after, stacks := goroutines()
		var leaked [][]byte
		for id := range after {
			if !s.goroutines[id] {
				leaked = append(leaked, stacks[id])
			}
		}
		fds, _ := openFDs()
		fdLeak := s.countFDs && len(fds) > len(s.fds)
		if len(leaked) == 0 && !fdLeak {
			return ""
		}
		if time.Now().After(deadline) {
			var b bytes.Buffer
			if len(leaked) > 0 {
				_, _ = fmt.Fprintf(&b, "leakcheck: %d goroutines after the test that were not running before:\n", len(leaked))
				for _, st := range leaked {
					b.Write(st)
					b.WriteString("\n\n")
				}
			}
			if fdLeak {
				_, _ = fmt.Fprintf(&b, "leakcheck: %d open file descriptors after the test, %d before\n", len(fds), len(s.fds))
				for _, fd := range slices.Sorted(maps.Keys(fds)) {
					if !s.fds[fd] {
						_, _ = fmt.Fprintf(&b, "  descriptor %d, not open before: %s\n", fd, describeFD(fd))
					}
				}
			}
			return b.String()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Check records the goroutines and open file descriptors now and registers a cleanup that
// fails t when, within Wait, a goroutine started since is still running, or the number of
// descriptors has not returned to what it was. Call it first in the test: cleanups run in
// the reverse order of their registration, so this one runs after the test's deferred
// calls and the cleanups registered after it (an outstation's Close included). It must not
// be used in a parallel test, whose goroutines would be counted with the others'.
func Check(t testing.TB) {
	t.Helper()
	s := take()
	t.Cleanup(func() {
		if msg := s.leaks(); msg != "" {
			t.Error(msg)
		}
	})
}

// M is the part of *testing.M that Main needs.
type M interface{ Run() int }

// Main runs the tests of a package and fails the run, exit code 1, when a goroutine started
// by them is still running, or a descriptor they opened is still open, Wait after the last
// test ended. A package calls it from TestMain: os.Exit(leakcheck.Main(m)).
func Main(m M) int { return run(m, os.Stderr) }

func run(m M, w io.Writer) int {
	s := take()
	code := m.Run()
	if code != 0 || fuzzing() {
		// While fuzzing, the engine keeps goroutines, workers and their pipes: they are its
		// own, not the tests'.
		return code
	}
	if msg := s.leaks(); msg != "" {
		_, _ = io.WriteString(w, msg)
		return 1
	}
	return 0
}

// fuzzing reports whether the test binary runs a fuzz target (-test.fuzz) or is a worker of
// the fuzzing engine.
func fuzzing() bool {
	for _, name := range []string{"test.fuzz", "test.fuzzworker"} {
		if f := flag.Lookup(name); f != nil && f.Value.String() != "" && f.Value.String() != "false" {
			return true
		}
	}
	return false
}

// goroutines returns the IDs of the running goroutines, and the stack of each, from
// runtime.Stack.
func goroutines() (map[uint64]bool, map[uint64][]byte) {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return parseStacks(buf)
}

// parseStacks reads the dump of runtime.Stack(buf, true): stacks apart by a blank line,
// each opening with "goroutine <id> [<status>]:". A part that does not open so is skipped.
func parseStacks(buf []byte) (map[uint64]bool, map[uint64][]byte) {
	ids := map[uint64]bool{}
	stacks := map[uint64][]byte{}
	for st := range bytes.SplitSeq(buf, []byte("\n\n")) {
		var id uint64
		if _, err := fmt.Sscanf(string(st), "goroutine %d [", &id); err != nil {
			continue
		}
		ids[id] = true
		stacks[id] = st
	}
	return ids, stacks
}

// warmUp starts what the process keeps once it has started, so that it is there before
// the count: the descriptors of the network poller (a listener opened and closed), and the
// receiver of os/signal with its descriptors (a channel notified and stopped at once), which
// the first signal.Notify starts, of Execute or of the fuzzing engine, and which runs as
// long as the process.
func warmUp() {
	if l, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
		_ = l.Close()
	}
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)
	signal.Stop(c)
}

// openFDs returns the open file descriptors of the process and whether it could list them:
// on Linux and macOS, from /dev/fd. Other systems are not checked.
//
// A leak is a greater number of them, not a new one: descriptors the runtime opens or
// closes on its own (the poller) can take another number. The directory of /dev/fd being
// read is left out. The descriptors not open before are described (describeFD) to tell what
// a test left behind.
func openFDs() (map[int]bool, bool) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, false
	}
	dir, err := os.Open("/dev/fd")
	if err != nil {
		return nil, false
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, false
	}
	self := int(dir.Fd()) // the directory being read: not one of the process's own
	fds := make(map[int]bool, len(names))
	for _, name := range names {
		if fd, err := strconv.Atoi(name); err == nil && fd != self {
			fds[fd] = true
		}
	}
	return fds, true
}
