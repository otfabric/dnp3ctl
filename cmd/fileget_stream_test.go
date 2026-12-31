// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-dnp3/app"
)

// endlessFileOutstation opens every file for reading with an unknown size (0) and answers
// every block that is asked for with 1 KiB more, never the last one.
func endlessFileOutstation(c net.Conn) {
	block := make([]byte, 1024)
	fakeOutstation(c, func(req *app.Fragment) (app.FunctionCode, []app.Header) {
		var v app.Value
		if len(req.Headers) == 1 && len(req.Headers[0].Objects) == 1 {
			v = req.Headers[0].Objects[0].Value
		}
		switch x := v.(type) {
		case app.FileCommand:
			return app.FuncResponse, []app.Header{app.FreeFormat(app.G70V4, app.FileCommandStatus{Handle: 1, MaxBlockSize: 1024, RequestID: x.RequestID, Status: app.FileSuccess})}
		case app.FileTransport:
			return app.FuncResponse, []app.Header{app.FreeFormat(app.G70V5, app.FileTransport{Handle: 1, Block: x.Block, Data: block})}
		case app.FileCommandStatus:
			return app.FuncResponse, []app.Header{app.FreeFormat(app.G70V4, app.FileCommandStatus{Handle: x.Handle, RequestID: x.RequestID, Status: app.FileSuccess})}
		}
		return app.FuncResponse, nil
	})
}

// TestFileGetStreams: `client file get` writes the file to disk as it arrives, so that a
// file of an unknown size that does not end takes no more memory as it grows; a transfer
// that does not complete leaves no file behind, neither the temporary one nor the output.
func TestFileGetStreams(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = l.Close() }()
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { endlessFileOutstation(c) })
		}
	})
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	dir := t.TempDir()
	out := filepath.Join(dir, "out.bin")
	existing := filepath.Join(dir, "existing.bin")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		output string
		force  bool
	}{{out, false}, {existing, true}} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan result, 1)
		args := []string{"client", "file", "get", "--ip", "127.0.0.1", "--port", port, "--timeout", "60000", "--path", "/endless", "--output", c.output}
		if c.force {
			args = append(args, "--force")
		}
		go func() { done <- runCtx(t, ctx, args...) }()
		// The file grows on disk while it arrives.
		grew := false
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !grew; time.Sleep(20 * time.Millisecond) {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				// The size of the open file itself: Windows updates that of its directory
				// entry only now and then while it is written.
				if strings.HasSuffix(e.Name(), ".part") && openSize(filepath.Join(dir, e.Name())) >= 256<<10 {
					grew = true
				}
			}
		}
		cancel()
		r := <-done
		if !grew {
			t.Errorf("%s: no file grew to 256 KiB on disk while the transfer ran", c.output)
		}
		if r.code != 130 {
			t.Errorf("%s: exit %d, want 130\n%s", c.output, r.code, r.stderr)
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() != "existing.bin" {
				t.Errorf("%s: %s is left after a transfer that did not complete", c.output, e.Name())
			}
		}
		if b, err := os.ReadFile(existing); err != nil || string(b) != "keep" {
			t.Errorf("%s: the existing file is %q, %v", c.output, b, err)
		}
	}
}

// openSize is the size of the file at name as its open handle tells, or -1.
func openSize(name string) int64 {
	f, err := os.Open(name)
	if err != nil {
		return -1
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return -1
	}
	return fi.Size()
}
