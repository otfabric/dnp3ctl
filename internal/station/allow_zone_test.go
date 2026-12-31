package station

import (
	"net"
	"net/netip"
	"testing"

	"github.com/otfabric/dnp3ctl/internal/types"
)

// zonedConn is a connection from a link-local peer, whose address carries its zone.
type zonedConn struct {
	net.Conn
	remote net.Addr
}

func (c zonedConn) RemoteAddr() net.Addr { return c.remote }

// oneListener hands out its connections, then fails.
type oneListener struct {
	net.Listener
	conns []net.Conn
}

func (l *oneListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, net.ErrClosed
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}

// TestAllowZonedPeer: --allow decides on the address of a link-local peer, not its zone.
func TestAllowZonedPeer(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = b.Close() }()
	in := zonedConn{Conn: a, remote: &net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "eth0", Port: 20000}}
	var refused []types.ServerEvent
	l := &allowListener{
		Listener: &oneListener{conns: []net.Conn{in}},
		allow:    []netip.Prefix{netip.MustParsePrefix("fe80::/10")},
		log:      func(e types.ServerEvent) { refused = append(refused, e) },
	}
	c, err := l.Accept()
	if err != nil || c != in {
		t.Fatalf("a zoned link-local peer in --allow: %v, %v (refused %v)", c, err, refused)
	}
	_ = c.Close()
}
