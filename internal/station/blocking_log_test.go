// SPDX-License-Identifier: MIT

package station

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/client"
	"github.com/otfabric/go-dnp3/link"

	"github.com/otfabric/dnp3ctl/internal/config"
	"github.com/otfabric/dnp3ctl/internal/types"
)

// gatedLog is an event log whose writes block, once armed, until the gate opens: the
// output of `server start` when the reader of stdout stops reading. It records whether two
// writes ever overlapped.
type gatedLog struct {
	armed    atomic.Bool
	gate     chan struct{}
	inFlight atomic.Int32
	overlap  atomic.Bool
	calls    atomic.Int64
}

func (g *gatedLog) log(types.ServerEvent) {
	if g.inFlight.Add(1) > 1 {
		g.overlap.Store(true)
	}
	defer g.inFlight.Add(-1)
	g.calls.Add(1)
	if g.armed.Load() {
		<-g.gate
	}
}

// TestC01BlockingEventLog: the event log of `server start` stops taking output (stdout
// blocked) while two outstations behind one port are served with --allow. A connection
// from outside --allow is still refused and closed (the accept loop does not wait for the
// "refused" record), both masters are still answered, the log is never written by two
// goroutines at once, and once the server is told to stop, Run returns within its bounds
// and names on stderr the events that were not written.
func TestC01BlockingEventLog(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, addr := range []int{10, 11} {
		path := filepath.Join(dir, strconv.Itoa(addr)+".yaml")
		body := "outstation: {address: " + strconv.Itoa(addr) + "}\npoints: [{type: binary-input, index: 0, value: true}]\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
	}
	probe, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback to connect from outside --allow: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	g := &gatedLog{gate: make(chan struct{})}
	t.Cleanup(func() { close(g.gate) })
	var stderr syncBuffer
	cfg := &config.ServerConfig{Config: files, Port: uint16(port), Allow: []string{"127.0.0.1/32"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, g.log, &stderr, func(net.Addr) { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("Run ended before it served: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run does not serve")
	}
	g.armed.Store(true)

	// The connection from outside --allow is closed without waiting for the output.
	outsider, err := net.Dial("tcp", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outsider.Close() }()
	_ = outsider.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := outsider.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("a connection from outside --allow was not closed while the output is blocked: %v", err)
	}

	// Both outstations still answer their masters.
	for _, addr := range []link.Address{10, 11} {
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		c, err := client.Dial(rctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), client.WithAddresses(1, addr),
			client.WithStartup(client.Startup{}), client.WithAutoIntegrity(false), client.WithTimeSync(client.TimeSyncNone))
		if err != nil {
			rcancel()
			t.Fatalf("master of outstation %d: %v", addr, err)
		}
		res, err := c.Read(rctx, app.AllObjects(app.G1V0))
		if err != nil || len(res.Measurements()) != 1 {
			t.Errorf("outstation %d did not answer while the output is blocked: %v, %v", addr, res, err)
		}
		_ = c.Close()
		rcancel()
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return within its bounds after the server was told to stop")
	}
	if g.overlap.Load() {
		t.Error("two goroutines wrote the event log at once")
	}
	if s := stderr.String(); !strings.Contains(s, "events not written: the output did not keep up") {
		t.Errorf("stderr does not name the events that were not written: %q", s)
	}
}

// syncBuffer is a bytes.Buffer that several goroutines may use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
