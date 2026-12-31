// SPDX-License-Identifier: MIT

package cmd

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/link"
	"github.com/otfabric/go-dnp3/transport"
)

// peerText is text an outstation sends: control characters and a line break that would
// start a line of its own on the operator's terminal.
const peerText = "\x1b]0;TITLE\x07\x1b[31m\nFORGED-LINE"

// TestPeerTextIsEscaped: the text an outstation puts in an authentication error (g120v7)
// or a file status (g70v4) reaches stderr with its control characters escaped and on the
// line of the message, in the monitor's state lines, in fatal errors and in the --debug
// trace.
func TestPeerTextIsEscaped(t *testing.T) {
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
			wg.Go(func() { textOutstation(c) })
		}
	})
	key := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(key, []byte("000102030405060708090a0b0c0d0e0f"), 0o600); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	conn := []string{"--ip", "127.0.0.1", "--port", port, "--timeout", "3000"}
	sa := []string{"--sa-update-key-file", key}
	for _, c := range []struct {
		name string
		args []string
	}{
		{"monitor", append(append([]string{"client", "monitor", "--no-reconnect", "--count", "1"}, sa...), conn...)},
		{"monitor --debug", append(append([]string{"client", "monitor", "--no-reconnect", "--count", "1", "--debug"}, sa...), conn...)},
		{"poll", append(append([]string{"client", "poll"}, sa...), conn...)},
		{"file get", append([]string{"client", "file", "get", "--path", "/x", "--output", filepath.Join(t.TempDir(), "x")}, conn...)},
		{"file get --debug", append([]string{"client", "file", "get", "--path", "/x", "--output", filepath.Join(t.TempDir(), "x"), "--debug"}, conn...)},
	} {
		r := run(t, c.args...)
		if r.code == 0 {
			t.Errorf("%s: exit 0", c.name)
		}
		if strings.ContainsAny(r.stderr, "\x1b\x07") {
			t.Errorf("%s: stderr holds raw control characters: %q", c.name, r.stderr)
		}
		for line := range strings.SplitSeq(r.stderr, "\n") {
			if strings.HasPrefix(line, "FORGED-LINE") {
				t.Errorf("%s: the outstation's text starts a line of stderr: %q", c.name, r.stderr)
			}
		}
	}
}

// textOutstation answers an authentication request with an authentication error that
// carries peerText, the open of a file with FILE_NOT_FOUND and peerText, and every other
// request with an empty response.
func textOutstation(c net.Conn) {
	fakeOutstation(c, func(req *app.Fragment) (app.FunctionCode, []app.Header) {
		if req.Function == app.FuncAuthRequest {
			return app.FuncAuthResponse, []app.Header{app.FreeFormat(app.G120V7, app.AuthError{User: 1, Code: app.AuthErrorCode(1), Text: []byte(peerText)})}
		}
		if req.Function == app.FuncOpenFile {
			return app.FuncResponse, []app.Header{app.FreeFormat(app.G70V4, app.FileCommandStatus{Status: app.FileNotFound, Text: peerText})}
		}
		return app.FuncResponse, nil
	})
}

// fakeOutstation serves the link layer of c and answers each request with the function
// and headers of respond.
func fakeOutstation(c net.Conn, respond func(req *app.Fragment) (app.FunctionCode, []app.Header)) {
	defer func() { _ = c.Close() }()
	rd := link.NewReader(c)
	re := transport.NewReassembler(2048)
	var seg transport.Segmenter
	for {
		f, err := rd.ReadFrame()
		if err != nil {
			return
		}
		// The link answers: LINK_STATUS to a request of it, ACK to what wants one.
		answer := link.SecondaryAck
		if f.Function == link.PrimaryRequestLinkStatus {
			answer = link.SecondaryLinkStatus
		}
		if f.Function == link.PrimaryRequestLinkStatus || f.Function == link.PrimaryResetLinkStates ||
			f.Function == link.PrimaryTestLinkStates || f.Function == link.PrimaryConfirmedUserData {
			b, _ := (&link.Frame{Function: answer, Dest: f.Src, Src: f.Dest}).Encode()
			_, _ = c.Write(b)
		}
		if !f.Function.HasData() {
			continue
		}
		frag, err := re.Add(f.Data)
		if err != nil || frag == nil {
			continue
		}
		req, err := app.Decode(frag)
		if err != nil || req.Function == app.FuncConfirm {
			continue
		}
		fn, headers := respond(req)
		resp := &app.Fragment{Control: app.Control{FIR: true, FIN: true, Seq: req.Control.Seq}, Function: fn, Headers: headers}
		b, err := resp.Encode()
		if err != nil {
			return
		}
		for _, s := range seg.Segment(b) {
			out, _ := (&link.Frame{Function: link.PrimaryUnconfirmedUserData, Dest: f.Src, Src: f.Dest, Data: s}).Encode()
			if _, err := c.Write(out); err != nil {
				return
			}
		}
	}
}
