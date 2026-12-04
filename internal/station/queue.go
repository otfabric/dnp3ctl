// SPDX-License-Identifier: MIT

package station

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/otfabric/dnp3ctl/internal/types"
)

// The events of `server start` wait for the output in a queue of eventQueueSize events;
// when the server stops, Run waits at most eventDrainTimeout for the queue to be written,
// and at most closeTimeout for the outstations to stop. Variables for the tests.
var (
	eventQueueSize    = 1024
	eventDrainTimeout = 2 * time.Second
	closeTimeout      = 5 * time.Second
)

// eventQueue writes the event log on a goroutine of its own. Events are logged on
// go-dnp3's goroutines (the accept loop, the channel and association of every master) and
// on the simulations, none of which may wait for the output: a stdout that does not take
// it (a pipe whose reader stopped, a paused terminal) would hold up every master. An
// event that finds the queue full is dropped and counted; the next event queued carries
// the count, and the writer writes a log-dropped event before it.
type eventQueue struct {
	log    func(types.ServerEvent)
	events chan queued
	stop   chan struct{} // closed by close: write what is queued, then end
	done   chan struct{} // closed when the writer has ended

	pending   atomic.Int64 // dropped since the last event queued
	dropped   atomic.Int64 // dropped in all
	queued    atomic.Int64 // events queued
	written   atomic.Int64 // events written
	abandoned atomic.Bool  // close gave up waiting: write nothing more
}

// queued is an event and the number of events dropped just before it.
type queued struct {
	e       types.ServerEvent
	dropped int64
}

func newEventQueue(log func(types.ServerEvent), size int) *eventQueue {
	q := &eventQueue{log: log, events: make(chan queued, size), stop: make(chan struct{}), done: make(chan struct{})}
	go q.run()
	return q
}

// add queues e without blocking. Several goroutines may call it at once.
func (q *eventQueue) add(e types.ServerEvent) {
	n := q.pending.Swap(0)
	select {
	case q.events <- queued{e: e, dropped: n}:
		q.queued.Add(1)
	default:
		q.pending.Add(n + 1)
		q.dropped.Add(1)
	}
}

func (q *eventQueue) run() {
	defer close(q.done)
	for {
		var item queued
		select {
		case item = <-q.events:
		case <-q.stop:
			select {
			case item = <-q.events:
			default:
				if n := q.pending.Swap(0); n > 0 && !q.abandoned.Load() {
					q.log(droppedEvent(n, ""))
				}
				return
			}
		}
		if q.abandoned.Load() {
			return
		}
		if item.dropped > 0 {
			q.log(droppedEvent(item.dropped, item.e.Timestamp))
		}
		q.log(item.e)
		q.written.Add(1)
	}
}

// droppedEvent reports n events that were not written. ts is the time stamp of the event
// after them; empty, the time is now.
func droppedEvent(n int64, ts string) types.ServerEvent {
	if ts == "" {
		ts = timestamp(time.Now())
	}
	return types.ServerEvent{Timestamp: ts, Event: "log-dropped", Dropped: n,
		Detail: fmt.Sprintf("%d events not written: the output did not keep up", n)}
}

// close writes the queued events, waiting at most timeout, and returns the number of
// events not written: dropped, or still queued when the wait ended. Call it once no more
// events are added.
func (q *eventQueue) close(timeout time.Duration) int64 {
	close(q.stop)
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-q.done:
	case <-t.C:
		q.abandoned.Store(true)
	}
	return q.dropped.Load() + q.queued.Load() - q.written.Load()
}
