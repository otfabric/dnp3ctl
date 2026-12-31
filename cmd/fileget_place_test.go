// SPDX-License-Identifier: MIT

package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// TestFileGetOutputChecks: what `client file get` will not write to is refused before
// anything is sent: an existing name without --force, a dangling symbolic link included;
// with --force, an output that is no regular file or symbolic link (a device); and a
// local name derived from --path that is "-", which would mean stdout.
func TestFileGetOutputChecks(t *testing.T) {
	dir := t.TempDir()
	type tc struct {
		name string
		args []string
	}
	cases := []tc{}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err == nil {
		cases = append(cases, tc{"dangling symbolic link", []string{"--output", dangling}})
	} else {
		t.Logf("no symbolic links here: %v", err)
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, tc{"a device with --force", []string{"--output", os.DevNull, "--force"}})
	}
	t.Chdir(dir)
	cases = append(cases, tc{"a derived name of -", []string{"--path", "/-"}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := stationtest.Start(t, stationtest.Model)
			args := append([]string{"file", "get", "--path", "/readme.txt"}, c.args...)
			r := cli(t, st, append(args, "--format", "json")...)
			if r.code != 3 {
				t.Errorf("exit %d, want 3\n%s%s", r.code, r.stdout, r.stderr)
			}
			st.Sync(t)
			if got := functions(st); len(got) != 0 {
				t.Errorf("sent %v, want nothing", got)
			}
		})
	}
	if _, err := os.Lstat(dangling); err != nil && len(cases) == 3 {
		t.Errorf("the dangling link was removed: %v", err)
	}
}

// TestFileGetToStdoutNeedsTempDir: --output - goes through a temporary file, so that
// memory stays bounded; without a writable temporary directory the command says to set
// TMPDIR, and sends nothing.
func TestFileGetToStdoutNeedsTempDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the temporary directory of Windows comes from TMP and TEMP")
	}
	st := stationtest.Start(t, stationtest.Model)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	r := cli(t, st, "file", "get", "--path", "/readme.txt", "--output", "-")
	if r.code == 0 || !strings.Contains(r.stderr, "TMPDIR") {
		t.Errorf("exit %d, want an error naming TMPDIR\n%s", r.code, r.stderr)
	}
	st.Sync(t)
	if got := functions(st); len(got) != 0 {
		t.Errorf("sent %v, want nothing", got)
	}
}
