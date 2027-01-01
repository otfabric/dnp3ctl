// SPDX-License-Identifier: MIT

//go:build linux || darwin

package leakcheck

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// describeFD says what the open descriptor fd is: its kind and, for a socket, its local and
// remote addresses; on Linux also what /proc/self/fd names. It is best effort: a descriptor
// closed meanwhile is described as such.
func describeFD(fd int) string {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return "closed since (" + err.Error() + ")"
	}
	desc := fdKind(uint32(st.Mode) & syscall.S_IFMT)
	if desc == "socket" {
		desc += " " + sockaddrString(syscall.Getsockname(fd))
		desc += " -> " + sockaddrString(syscall.Getpeername(fd))
	}
	if target, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd)); err == nil {
		desc += " (" + target + ")"
	}
	return desc
}

func fdKind(format uint32) string {
	switch format {
	case syscall.S_IFSOCK:
		return "socket"
	case syscall.S_IFIFO:
		return "pipe"
	case syscall.S_IFREG:
		return "file"
	case syscall.S_IFDIR:
		return "directory"
	case syscall.S_IFCHR:
		return "character device"
	default:
		return fmt.Sprintf("mode %#o", format)
	}
}

func sockaddrString(sa syscall.Sockaddr, err error) string {
	if err != nil {
		return "(" + err.Error() + ")"
	}
	switch a := sa.(type) {
	case *syscall.SockaddrInet4:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port))
	case *syscall.SockaddrInet6:
		return net.JoinHostPort(net.IP(a.Addr[:]).String(), strconv.Itoa(a.Port))
	case *syscall.SockaddrUnix:
		return "unix:" + a.Name
	default:
		return fmt.Sprintf("%T", sa)
	}
}
