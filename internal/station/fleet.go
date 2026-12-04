// SPDX-License-Identifier: MIT

package station

import (
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-dnp3/server"

	"github.com/otfabric/dnp3ctl/internal/types"
)

// Fleet is what `server start` serves: one outstation, or several behind the same
// connections, each at its own link address (a multi-drop channel, served by a
// server.Group).
type Fleet struct {
	stations []*Station
	group    *server.Group

	closeOnce sync.Once
	closed    chan struct{} // closed when the Close of closeWithin has returned
	abandoned atomic.Bool   // a bounded wait for the fleet to stop ran out
}

// NewFleet builds an outstation of every model. With several, every event names the
// outstation it is about, and the models must have distinct link addresses.
func NewFleet(models []*Model, o Options) (*Fleet, error) {
	f := &Fleet{}
	o.Tag = len(models) > 1
	for _, m := range models {
		st, err := New(m, o)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		f.stations = append(f.stations, st)
	}
	if len(f.stations) > 1 {
		servers := make([]*server.Server, 0, len(f.stations))
		for _, st := range f.stations {
			servers = append(servers, st.Server())
		}
		g, err := server.NewGroup(servers...)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		f.group = g
	}
	return f, nil
}

// Stations returns the outstations of the fleet, in the order of the models.
func (f *Fleet) Stations() []*Station { return f.stations }

// Describe names the outstations for the event log: "Demo, link address 10".
func (f *Fleet) Describe() string {
	parts := make([]string, 0, len(f.stations))
	for _, st := range f.stations {
		name := st.model.Outstation.Name
		if name == "" {
			name = "outstation"
		}
		parts = append(parts, fmt.Sprintf("%s, link address %d", name, st.model.Address()))
	}
	return strings.Join(parts, "; ")
}

// Serve accepts connections on l until Close.
func (f *Fleet) Serve(l net.Listener) error {
	if f.group != nil {
		return f.group.Serve(l)
	}
	return f.stations[0].Serve(l)
}

// ServeUDP serves DNP3 over UDP on pc until Close. As for one outstation, the event log of
// every outstation names the master the last datagram came from as the remote.
func (f *Fleet) ServeUDP(pc net.PacketConn) error {
	if f.group != nil {
		pp := f.stations[0].watchUDP(pc, nil)
		for _, st := range f.stations[1:] {
			st.udp.Store(pp)
		}
		return f.group.ServeUDP(pp)
	}
	return f.stations[0].ServeUDP(pc)
}

// ServeConn serves one stream, a serial port for example, until it ends or Close.
func (f *Fleet) ServeConn(rw io.ReadWriteCloser, remote net.Addr) error {
	if f.group != nil {
		return f.group.ServeConn(rw, remote)
	}
	return f.stations[0].ServeConn(rw, remote)
}

// Close stops the outstations, their simulations and the connections.
func (f *Fleet) Close() error {
	if f.group != nil {
		_ = f.group.Close()
	}
	for _, st := range f.stations {
		_ = st.Close()
	}
	return nil
}

// event logs an event about the fleet as a whole, such as listening or stopping.
func (f *Fleet) event(e types.ServerEvent) {
	f.stations[0].emit(e, false)
}

// closeWithin closes the fleet as Close does, on a goroutine of its own, and waits at most
// d for it; it reports whether the fleet has stopped. A fleet that does not stop in time
// is left to stop on its own, and is not waited for again.
func (f *Fleet) closeWithin(d time.Duration) bool {
	f.closeOnce.Do(func() {
		f.closed = make(chan struct{})
		go func() {
			defer close(f.closed)
			_ = f.Close()
		}()
	})
	if f.abandoned.Load() {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-f.closed:
		return true
	case <-t.C:
		f.abandoned.Store(true)
		return false
	}
}

// shutdown closes the fleet and waits for the result of its Serve, both together at most
// closeTimeout. Serve returns nil after Close; anything else went wrong while stopping and
// is logged, as is a fleet that did not stop in time.
func (f *Fleet) shutdown(served <-chan error) {
	f.event(types.ServerEvent{Event: "stopping"})
	start := time.Now()
	if !f.closeWithin(closeTimeout) {
		f.abandon()
		return
	}
	t := time.NewTimer(closeTimeout - time.Since(start))
	defer t.Stop()
	select {
	case err := <-served:
		if err != nil {
			f.event(types.ServerEvent{Event: "error", Detail: fmt.Sprintf("stopping: %v", err)})
		}
	case <-t.C:
		f.abandon()
	}
}

// abandon logs that the fleet did not stop within closeTimeout: what still runs is left
// to end on its own, and the process exits without it.
func (f *Fleet) abandon() {
	f.abandoned.Store(true)
	f.event(types.ServerEvent{Event: "error", Detail: fmt.Sprintf("stopping: the outstation did not stop within %s; its connections and simulations are abandoned", closeTimeout)})
}
