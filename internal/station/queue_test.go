// SPDX-License-Identifier: MIT

package station

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/internal/types"
)

// recorder collects what an eventQueue writes; the first write blocks until gate opens.
type recorder struct {
	mu     sync.Mutex
	events []types.ServerEvent
	gate   chan struct{}
	once   sync.Once
	first  chan struct{} // closed when the first write has begun
}

func newRecorder() *recorder { return &recorder{gate: make(chan struct{}), first: make(chan struct{})} }

func (r *recorder) log(e types.ServerEvent) {
	blocked := false
	r.once.Do(func() { close(r.first); blocked = true })
	if blocked {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.events {
		name := e.Event
		if e.Dropped > 0 {
			name += "=" + strings.Repeat("x", int(e.Dropped))
		}
		out = append(out, name)
	}
	return out
}

// An event that finds the queue full is dropped and counted; the writer reports the gap
// before the next event queued, and the drops after the last one when the queue closes.
func TestEventQueueDropsAndCounts(t *testing.T) {
	r := newRecorder()
	q := newEventQueue(r.log, 1)
	q.add(types.ServerEvent{Event: "a"}) // taken by the writer, which blocks
	<-r.first
	q.add(types.ServerEvent{Event: "b"}) // queued
	q.add(types.ServerEvent{Event: "c"}) // dropped
	q.add(types.ServerEvent{Event: "d"}) // dropped
	close(r.gate)
	eventually(t, "the queue to drain", func() bool { return len(r.names()) == 2 })
	q.add(types.ServerEvent{Event: "e", Timestamp: "T"}) // carries the two dropped
	eventually(t, "the gap to be reported", func() bool { return len(r.names()) == 4 })
	q.add(types.ServerEvent{Event: "f"})
	eventually(t, "f", func() bool { return len(r.names()) == 5 })
	// Events dropped after the last one queued are reported when the queue closes.
	q.pending.Store(3)
	q.dropped.Add(3)
	if n := q.close(time.Second); n != 5 {
		t.Errorf("not written: %d, want 5", n)
	}
	got := strings.Join(r.names(), " ")
	if want := "a b log-dropped=xx e f log-dropped=xxx"; got != want {
		t.Errorf("written: %s, want %s", got, want)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.events[2]; e.Timestamp != "T" || e.Detail != "2 events not written: the output did not keep up" {
		t.Errorf("log-dropped: %+v", e)
	}
	if r.events[5].Timestamp == "" {
		t.Error("the last log-dropped event has no time stamp")
	}
}

// close waits at most its timeout for a writer that does not return, and counts what it
// leaves unwritten; the writer then writes nothing more.
func TestEventQueueCloseIsBounded(t *testing.T) {
	r := newRecorder()
	q := newEventQueue(r.log, 4)
	q.add(types.ServerEvent{Event: "a"})
	<-r.first
	q.add(types.ServerEvent{Event: "b"})
	q.add(types.ServerEvent{Event: "c"})
	start := time.Now()
	if n := q.close(50 * time.Millisecond); n != 3 {
		t.Errorf("not written: %d, want 3", n)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("close took %s", d)
	}
	close(r.gate)
	<-q.done
	if got := strings.Join(r.names(), " "); got != "a" {
		t.Errorf("written after close gave up: %s", got)
	}
}

// A fleet that does not stop within closeTimeout is abandoned and logged, and not waited
// for again; so is a Serve that does not return after Close.
func TestShutdownIsBounded(t *testing.T) {
	old := closeTimeout
	closeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { closeTimeout = old })

	st, l := newStation(t, simModel)
	st.wg.Add(1) // Close waits for a simulation that does not end
	f := &Fleet{stations: []*Station{st}}
	start := time.Now()
	f.shutdown(make(chan error))
	if !f.abandoned.Load() || !l.has("error", "stopping: the outstation did not stop within 50ms; its connections and simulations are abandoned") {
		t.Errorf("events: %+v", l.events)
	}
	if f.closeWithin(time.Hour) {
		t.Error("an abandoned fleet reported that it stopped")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("shutdown took %s", d)
	}
	st.wg.Done()
	<-f.closed

	st2, l2 := newStation(t, simModel)
	f2 := &Fleet{stations: []*Station{st2}}
	f2.shutdown(make(chan error)) // Serve never returns
	if !f2.abandoned.Load() || !l2.has("error", "stopping: the outstation did not stop within 50ms; its connections and simulations are abandoned") {
		t.Errorf("events: %+v", l2.events)
	}
}
