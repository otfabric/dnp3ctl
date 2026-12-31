// SPDX-License-Identifier: MIT

package stationtest

import (
	"os"
	"testing"

	"github.com/otfabric/dnp3ctl/internal/leakcheck"
)

// TestMain fails the run when a test of the package leaves a goroutine or a file
// descriptor behind (TEST-006).
func TestMain(m *testing.M) { os.Exit(leakcheck.Main(m)) }
