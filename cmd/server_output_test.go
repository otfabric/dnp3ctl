// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// brokenStdout fails every write, as a closed pipe does.
type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// `server start` whose event log cannot be written serves to the end, then
// exits 10 with output_write_failed.
func TestServerStartOutputWriteFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr strings.Builder
	port := strconv.Itoa(int(stationtest.FreePort(t)))
	code := Run(ctx, []string{"server", "start", "--duration", "1", "--listen", "127.0.0.1", "--port", port}, brokenStdout{}, &stderr)
	if code != 10 || !strings.Contains(stderr.String(), "broken pipe") {
		t.Errorf("exit code %d, stderr %q; want 10 and the write error", code, stderr.String())
	}
}
