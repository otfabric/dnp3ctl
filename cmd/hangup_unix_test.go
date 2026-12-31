// SPDX-License-Identifier: MIT

//go:build unix

package cmd

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestHelperExecute is dnp3ctl as a process of its own, for TestHangupRemovesPartFile:
// it runs Execute with the arguments after "--" when DNP3CTL_TEST_EXECUTE is set.
func TestHelperExecute(t *testing.T) {
	if os.Getenv("DNP3CTL_TEST_EXECUTE") != "1" {
		t.Skip("runs only as the process of TestHangupRemovesPartFile")
	}
	for i, a := range os.Args {
		if a == "--" {
			os.Args = append([]string{"dnp3ctl"}, os.Args[i+1:]...)
			break
		}
	}
	os.Exit(Execute())
}

// TestHangupRemovesPartFile: a hangup (SIGHUP, a closed terminal) stops a command as
// Ctrl-C and SIGTERM do: `client file get` removes its temporary file.
func TestHangupRemovesPartFile(t *testing.T) {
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
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperExecute$", "--",
		"client", "file", "get", "--ip", "127.0.0.1", "--port", strconv.Itoa(l.Addr().(*net.TCPAddr).Port),
		"--timeout", "60000", "--path", "/endless", "--output", filepath.Join(dir, "out.bin"))
	cmd.Env = append(os.Environ(), "DNP3CTL_TEST_EXECUTE=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	part := func() string {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".part") {
				return e.Name()
			}
		}
		return ""
	}
	eventually(t, "the temporary file", func() bool { return part() != "" && openSize(filepath.Join(dir, part())) > 0 })
	_ = cmd.Process.Signal(syscall.SIGHUP)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Logf("dnp3ctl ended on SIGHUP: %v", err)
	case <-time.After(eventuallyLimit):
		_ = cmd.Process.Kill()
		t.Fatalf("dnp3ctl did not stop on SIGHUP (killed: %v)", <-done)
	}
	if p := part(); p != "" {
		t.Errorf("%s is left after SIGHUP", p)
	}
}
