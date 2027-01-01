// SPDX-License-Identifier: MIT

//go:build linux || darwin

package leakcheck

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestFDKind(t *testing.T) {
	for _, tc := range []struct {
		format uint32
		want   string
	}{
		{syscall.S_IFSOCK, "socket"},
		{syscall.S_IFIFO, "pipe"},
		{syscall.S_IFREG, "file"},
		{syscall.S_IFDIR, "directory"},
		{syscall.S_IFCHR, "character device"},
		{syscall.S_IFBLK, "mode 060000"},
	} {
		if got := fdKind(tc.format); got != tc.want {
			t.Errorf("fdKind(%#o) = %q, want %q", tc.format, got, tc.want)
		}
	}
}

func TestSockaddrString(t *testing.T) {
	for _, tc := range []struct {
		name string
		sa   syscall.Sockaddr
		err  error
		want string
	}{
		{"IPv4", &syscall.SockaddrInet4{Port: 20000, Addr: [4]byte{127, 0, 0, 1}}, nil, "127.0.0.1:20000"},
		{"IPv6", &syscall.SockaddrInet6{Port: 20000, Addr: [16]byte{15: 1}}, nil, "[::1]:20000"},
		{"Unix", &syscall.SockaddrUnix{Name: "/tmp/s"}, nil, "unix:/tmp/s"},
		{"other", nil, nil, "<nil>"},
		{"error", nil, errors.New("not connected"), "(not connected)"},
	} {
		if got := sockaddrString(tc.sa, tc.err); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A pipe is described as such.
func TestDescribeAPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	if got := describeFD(int(r.Fd())); !strings.HasPrefix(got, "pipe") {
		t.Errorf("describeFD of a pipe: %q", got)
	}
}
