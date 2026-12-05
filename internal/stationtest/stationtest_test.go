// SPDX-License-Identifier: MIT

package stationtest

import (
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fatalTB records the first Fatalf and ends the goroutine, as testing.T does.
type fatalTB struct {
	testing.TB
	msg string
}

func (f *fatalTB) Helper() {}

func (f *fatalTB) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// fatalOf runs f with a fatalTB and returns what it reported.
func fatalOf(t *testing.T, f func(testing.TB)) string {
	t.Helper()
	tb := &fatalTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(tb)
	}()
	<-done
	return tb.msg
}

// Sync of a station that does not accept connections fails the test.
func TestSyncWithoutAStation(t *testing.T) {
	s := &Station{Host: "127.0.0.1", Port: FreePort(t), logged: make(chan struct{})}
	if msg := fatalOf(t, s.Sync); !strings.HasPrefix(msg, "stationtest: sync: ") {
		t.Fatalf("Sync without a station reported %q", msg)
	}
}

// Sync of a station that never logs its connection fails the test once its bound passes.
func TestSyncWithoutTheEvent(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	defer func(d time.Duration) { syncTimeout = d }(syncTimeout)
	syncTimeout = 10 * time.Millisecond
	s := &Station{Host: "127.0.0.1", Port: port(ln), logged: make(chan struct{})}
	if msg := fatalOf(t, s.Sync); !strings.Contains(msg, "was not logged") {
		t.Fatalf("Sync without the event reported %q", msg)
	}
}
