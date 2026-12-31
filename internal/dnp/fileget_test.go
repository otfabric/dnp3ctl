// SPDX-License-Identifier: MIT

package dnp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/dnp3ctl/internal/config"
)

// The local file of `client file get` is named after the outstation's --path only when that
// names a file in the current directory: a name that leaves it, names a drive or a device
// is refused, and --output is asked for.
func TestCheckFileGetLocalName(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("exists.txt", []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path, output string
		force        bool
		want         string // "" = valid; else a part of the error
		windowsOnly  bool
	}{
		{path: "/records/big.dat"},
		{path: `\records\big.dat`},
		{path: "relative/name.csv"},
		{path: "/records/", want: ""},
		{path: "/", want: "set --output"},
		{path: ".", want: "set --output"},
		{path: "..", want: "set --output"},
		{path: "/records/..", want: "set --output"},
		{path: `\..`, want: "set --output"},
		{path: "/exists.txt", want: "pass --force"},
		{path: "/exists.txt", force: true},
		{path: "/x", output: "exists.txt", want: "pass --force"},
		{path: "/x", output: "-"},
		{path: "/x", output: ".", want: "set --output"},
		{path: "/x", output: "/", want: "set --output"},
		// An explicit --output is the user's choice, outside the directory as well.
		{path: "/x", output: filepath.Join("..", "elsewhere.txt")},
		{path: "/C:evil", want: "set --output", windowsOnly: true},
		{path: "/NUL", want: "set --output", windowsOnly: true},
	}
	for _, c := range cases {
		if c.windowsOnly && runtime.GOOS != "windows" {
			continue
		}
		cfg := config.FileGetConfig{Path: c.path, Output: c.output, Force: c.force}
		cfg.IP, cfg.Master, cfg.Outstation = "127.0.0.1", 1, 10
		err := CheckFileGet(&cfg)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("path %q, output %q: %v", c.path, c.output, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("path %q, output %q: error %v, want %q", c.path, c.output, err, c.want)
		}
	}
	if data, _ := os.ReadFile("exists.txt"); string(data) != "keep" {
		t.Errorf("the existing file changed: %q", data)
	}
}

func TestGetOutputNamesTheFileAfterThePath(t *testing.T) {
	for path, want := range map[string]string{
		"/records/big.dat":  "big.dat",
		`\logs\events.csv`:  "events.csv",
		"/records/":         "records",
		"name":              "name",
		"/a/b/../../c.txt":  "c.txt",
		"/trailing/slash//": "slash",
	} {
		if got := GetOutput(&config.FileGetConfig{Path: path}); got != want {
			t.Errorf("GetOutput(%q) = %q, want %q", path, got, want)
		}
	}
	if got := GetOutput(&config.FileGetConfig{Path: "/x", Output: "y"}); got != "y" {
		t.Errorf("GetOutput with --output = %q", got)
	}
}
