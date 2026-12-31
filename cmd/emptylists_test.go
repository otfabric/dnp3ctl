package cmd

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// An address list that is given but holds an empty entry, or nothing at all, is refused
// before anything listens or connects: it never means "any address".
func TestEmptyAddressListsAreRefused(t *testing.T) {
	port := strconv.Itoa(int(stationtest.FreePort(t)))
	for _, args := range [][]string{
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--allow", ""},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--allow", ","},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--allow", "127.0.0.1,"},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--allow", " "},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--master-ips", ""},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--master-ips", ","},
		{"server", "start", "--listen", "127.0.0.1", "--port", port, "--master-ips", ",127.0.0.1"},
		{"client", "monitor", "--ip", "127.0.0.1", "--port", port, "--dual-endpoint", "127.0.0.1:" + port, "--dual-endpoint-allow", ","},
	} {
		// Old behaviour: the command starts and runs until the deadline. Bound it.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		r := runCtx(t, ctx, append(args, "--format", "json")...)
		cancel()
		if r.code != 3 {
			t.Errorf("%q: exit code %d, want 3\n%s%s", args, r.code, r.stdout, r.stderr)
			continue
		}
		if kind, _ := r.errorCode(t); kind != "invalid_input" {
			t.Errorf("%q: kind %q, want invalid_input", args, kind)
		}
	}
	// --dial takes no --allow: one given empty is refused as well, not ignored.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if r := runCtx(t, ctx, "server", "start", "--dial", "tcp://127.0.0.1:"+port, "--allow="); r.code != 3 {
		t.Errorf("--dial with --allow=: exit code %d, want 3\n%s", r.code, r.stderr)
	}
	cancel()
	// An address-list variable that is set holds a list, also when it is set empty.
	for _, tc := range []struct{ env, cmd string }{
		{"DNP3CTL_ALLOW", "server"}, {"DNP3CTL_MASTER_IPS", "server"}, {"DNP3CTL_DUAL_ENDPOINT_ALLOW", "monitor"},
	} {
		t.Run(tc.env+" set empty", func(t *testing.T) {
			t.Setenv(tc.env, "")
			args := []string{"server", "start", "--listen", "127.0.0.1", "--port", port}
			if tc.cmd == "monitor" {
				args = []string{"client", "monitor", "--ip", "127.0.0.1", "--port", port, "--dual-endpoint", "127.0.0.1:" + port}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if r := runCtx(t, ctx, args...); r.code != 3 {
				t.Errorf("%s= : exit code %d, want 3\n%s", tc.env, r.code, r.stderr)
			}
		})
	}
	t.Setenv("DNP3CTL_ALLOW", "127.0.0.1,,10.0.0.1")
	ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if r := runCtx(t, ctx, "server", "start", "--listen", "127.0.0.1", "--port", port); r.code != 3 {
		t.Errorf("DNP3CTL_ALLOW with an empty entry: exit code %d, want 3\n%s", r.code, r.stderr)
	}
}
