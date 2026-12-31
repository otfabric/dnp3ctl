// SPDX-License-Identifier: MIT

package dnp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestPlaceNew: the complete temporary file becomes the output only when no file of that
// name exists at that moment, with hard links and without; the temporary file is gone
// either way, and an existing file is left as it is.
func TestPlaceNew(t *testing.T) {
	for _, links := range []bool{true, false} {
		t.Run(map[bool]string{true: "hard links", false: "no hard links"}[links], func(t *testing.T) {
			if !links {
				old := hardLink
				hardLink = func(string, string) error { return errors.ErrUnsupported }
				t.Cleanup(func() { hardLink = old })
			}
			dir := t.TempDir()
			tmp := func() string {
				f, err := os.CreateTemp(dir, ".part")
				if err != nil {
					t.Fatal(err)
				}
				_, _ = f.WriteString("new")
				_ = f.Close()
				return f.Name()
			}
			out := filepath.Join(dir, "out")
			p := tmp()
			if err := placeNew(p, out); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(out); err != nil || string(b) != "new" {
				t.Errorf("out: %q, %v", b, err)
			}
			if fi, err := os.Stat(out); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
				t.Errorf("out has mode %v (%v), want 0600", fi.Mode(), err)
			}
			if err := os.WriteFile(out, []byte("theirs"), 0o600); err != nil {
				t.Fatal(err)
			}
			p = tmp()
			if err := placeNew(p, out); !errors.Is(err, fs.ErrExist) {
				t.Errorf("onto an existing file: %v, want ErrExist", err)
			}
			if b, _ := os.ReadFile(out); string(b) != "theirs" {
				t.Errorf("the existing file became %q", b)
			}
			if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the temporary file is left: %v", err)
			}
		})
	}
}
