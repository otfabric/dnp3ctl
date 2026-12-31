// SPDX-License-Identifier: MIT

package station

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/server"

	"github.com/otfabric/dnp3ctl/internal/config"
)

const transferModel = "outstation: {}\npoints: [{type: binary-input, index: 0, value: true}]\n" +
	"files: [{name: /model.txt, content: abcdefghijklmnopqrst}]\n"

// TestOneTransferPerName: a name has at most one write or append in progress. A second
// open for writing or appending is refused with FILE_LOCKED until the first ends, so the
// copies an append makes of a file stay within the octets the files hold.
func TestOneTransferPerName(t *testing.T) {
	fs, check := uploadServer(t, transferModel+"uploads: {accept: true, max_files: 2, max_bytes: 200}\n")
	ctx := context.Background()
	a, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeWrite})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	if _, err := a.Write(make([]byte, 60)); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(false); err != nil {
		t.Fatal(err)
	}
	first, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeAppend})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	for i := range 16 {
		for _, mode := range []app.FileMode{app.FileModeAppend, app.FileModeWrite} {
			if f, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: mode}); st != app.FileLocked {
				if f != nil {
					_ = f.Close(true)
				}
				t.Fatalf("open %d of /a for %v while it is appended to: %v, want FILE_LOCKED", i+2, mode, st)
			}
		}
		// The same file under another spelling of its name.
		if _, st := fs.Open(ctx, server.FileRequest{Name: "/x/../a", Mode: app.FileModeAppend}); st != app.FileLocked {
			t.Fatalf("/x/../a while /a is appended to: %v, want FILE_LOCKED", st)
		}
	}
	check("/a appended to")
	// Reading is not a transfer that writes, and a delete of a file being written is refused.
	if r, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeRead}); st != app.FileSuccess {
		t.Errorf("read of /a while it is appended to: %v", st)
	} else {
		_ = r.Close(false)
	}
	if st := fs.Delete(ctx, "/a", 0); st != app.FileLocked {
		t.Errorf("delete of /a while it is appended to: %v, want FILE_LOCKED", st)
	}
	if _, err := first.Write([]byte("z")); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(false); err != nil {
		t.Fatal(err)
	}
	check("/a appended")
	// Once the transfer ended, the name may be written again; an aborted one frees it too.
	again, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeAppend})
	if st != app.FileSuccess {
		t.Fatalf("append after the first ended: %v", st)
	}
	_ = again.Close(true)
	if f, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeWrite}); st != app.FileSuccess {
		t.Fatalf("write after an aborted append: %v", st)
	} else {
		_ = f.Close(true)
	}
	check("after the transfers")
}

// TestAppendToModelFileCounts: an append to a file of the model copies its octets into
// the file a master then wrote: they count toward uploads.max_bytes from the open, and
// an open whose copy does not fit is refused.
func TestAppendToModelFileCounts(t *testing.T) {
	fs, check := uploadServer(t, transferModel+"uploads: {accept: true, max_bytes: 10}\n")
	ctx := context.Background()
	if f, st := fs.Open(ctx, server.FileRequest{Name: "/model.txt", Mode: app.FileModeAppend}); st != app.FilePermissionDenied {
		t.Errorf("append to a model file of 20 octets with max_bytes 10: %v, want PERMISSION_DENIED", st)
		if f != nil {
			if _, err := f.Write([]byte("x")); err == nil {
				_ = f.Close(false)
			}
		}
	}
	check("append refused")

	fs, check = uploadServer(t, transferModel+"uploads: {accept: true, max_bytes: 25}\n")
	f, st := fs.Open(ctx, server.FileRequest{Name: "/model.txt", Mode: app.FileModeAppend})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	fs.mu.Lock()
	sending := fs.sending
	fs.mu.Unlock()
	if sending != 20 {
		t.Errorf("an open append to a model file of 20 octets counts %d octets", sending)
	}
	if _, err := f.Write([]byte("123456")); err == nil {
		t.Error("an append past max_bytes was accepted")
	}
	if _, err := f.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(false); err != nil {
		t.Fatal(err)
	}
	check("model file appended to")
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.held != 25 || fs.sending != 0 {
		t.Errorf("held %d, sending %d: want 25 and 0", fs.held, fs.sending)
	}
}

// TestAppendToUploadCounts: an append to a file a master wrote holds a copy of that file
// while it is written; the copy counts toward uploads.max_bytes from the open, as for a
// file of the model, so that memory stays within max_bytes.
func TestAppendToUploadCounts(t *testing.T) {
	ctx := context.Background()
	upload := func(fs *fileServer, n int) {
		t.Helper()
		f, st := fs.Open(ctx, server.FileRequest{Name: "/up.txt", Mode: app.FileModeWrite})
		if st != app.FileSuccess {
			t.Fatal(st)
		}
		if _, err := f.Write(bytes.Repeat([]byte("u"), n)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(false); err != nil {
			t.Fatal(err)
		}
	}
	fs, check := uploadServer(t, transferModel+"uploads: {accept: true, max_bytes: 15}\n")
	upload(fs, 10)
	if f, st := fs.Open(ctx, server.FileRequest{Name: "/up.txt", Mode: app.FileModeAppend}); st != app.FilePermissionDenied {
		t.Errorf("append to an upload of 10 octets with max_bytes 15: %v, want PERMISSION_DENIED", st)
		if f != nil {
			_ = f.Close(true)
		}
	}
	check("append to an upload refused")

	fs, check = uploadServer(t, transferModel+"uploads: {accept: true, max_bytes: 25}\n")
	upload(fs, 10)
	f, st := fs.Open(ctx, server.FileRequest{Name: "/up.txt", Mode: app.FileModeAppend})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	fs.mu.Lock()
	sending := fs.sending
	fs.mu.Unlock()
	if sending != 10 {
		t.Errorf("an open append to an upload of 10 octets counts %d octets", sending)
	}
	if _, err := f.Write([]byte("123456")); err == nil {
		t.Error("an append past max_bytes was accepted")
	}
	if _, err := f.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(false); err != nil {
		t.Fatal(err)
	}
	check("upload appended to")
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.held != 15 || fs.sending != 0 || fs.uploads != 1 {
		t.Errorf("held %d, sending %d, uploads %d: want 15, 0 and 1", fs.held, fs.sending, fs.uploads)
	}
}

// TestMasterNamesAsTheLibraryKeysThem: go-dnp3 locks an open file under its cleaned name,
// spaces included; a name of a master that differs from its trimmed self is not a file
// of the outstation, so that it cannot reach a file the library holds open under another
// key.
func TestMasterNamesAsTheLibraryKeysThem(t *testing.T) {
	fs, _ := uploadServer(t, transferModel+"uploads: {accept: true}\n")
	ctx := context.Background()
	for _, name := range []string{" /model.txt", "/model.txt ", "\t/model.txt", "/model.txt\n"} {
		if f, st := fs.Open(ctx, server.FileRequest{Name: name, Mode: app.FileModeRead}); st != app.FileNotFound {
			t.Errorf("read %q: %v, want FILE_NOT_FOUND", name, st)
			if f != nil {
				_ = f.Close(true)
			}
		}
		if f, st := fs.Open(ctx, server.FileRequest{Name: name, Mode: app.FileModeAppend}); st != app.FileNotFound {
			t.Errorf("append %q: %v, want FILE_NOT_FOUND", name, st)
			if f != nil {
				_ = f.Close(true)
			}
		}
		if st := fs.Delete(ctx, name, 0); st != app.FileNotFound {
			t.Errorf("delete %q: %v, want FILE_NOT_FOUND", name, st)
		}
		if _, st := fs.Info(ctx, name); st != app.FileNotFound {
			t.Errorf("info %q: %v, want FILE_NOT_FOUND", name, st)
		}
	}
	// The names the library cleans to the same file are still that file.
	for _, name := range []string{"/model.txt", "model.txt", "\\model.txt", "/x/../model.txt"} {
		if _, st := fs.Info(ctx, name); st != app.FileSuccess {
			t.Errorf("info %q: %v", name, st)
		}
	}
}

// TestStoreRechecksMaxFiles: a transfer that replaced an upload, and whose name no longer
// holds one when it completes, adds a file: it is refused past uploads.max_files instead of
// being kept.
func TestStoreRechecksMaxFiles(t *testing.T) {
	fs, check := uploadServer(t, transferModel+"uploads: {accept: true, max_files: 1}\n")
	ctx := context.Background()
	put := func(name string) error {
		f, st := fs.Open(ctx, server.FileRequest{Name: name, Mode: app.FileModeWrite})
		if st != app.FileSuccess {
			return statusError(st)
		}
		if _, err := f.Write([]byte("hello")); err != nil {
			_ = f.Close(true)
			return err
		}
		return f.Close(false)
	}
	if err := put("/a"); err != nil {
		t.Fatal(err)
	}
	w, st := fs.Open(ctx, server.FileRequest{Name: "/a", Mode: app.FileModeWrite})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	// /a goes away while it is written (as a delete under a name the library keys
	// differently could make it), and /b takes the one file there may be.
	fs.mu.Lock()
	fs.uploads--
	fs.held -= int64(len(fs.files["/a"].data))
	delete(fs.files, "/a")
	fs.mu.Unlock()
	if err := put("/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("again")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(false); err == nil {
		t.Error("a second upload was kept with max_files 1")
	}
	check("after the transfer")
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.uploads != 1 || fs.adding != 0 || fs.sending != 0 {
		t.Errorf("uploads %d, adding %d, sending %d: want 1, 0 and 0", fs.uploads, fs.adding, fs.sending)
	}
}

type statusError app.FileStatus

func (e statusError) Error() string { return app.FileStatus(e).String() }

// TestUploadsDirOfItsOwn: uploads.dir may not hold the files the outstation reads, the
// model file and the files of the model given by path, which a master's upload would
// otherwise replace.
func TestUploadsDirOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "rec.bin"), []byte{1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "model.yaml")
	for _, c := range []struct {
		files, dir string
		refused    []string
	}{
		{"", ".", []string{"model.yaml"}},
		{"", dir, []string{"model.yaml"}},
		{"", "./sub/..", []string{"model.yaml"}},
		{"[{name: /rec.bin, path: data/rec.bin}]", "data", []string{"rec.bin"}},
		{"[{name: /rec.bin, path: data/rec.bin}]", "..", []string{"model.yaml", "rec.bin"}},
		{"[{name: /rec.bin, path: data/rec.bin}]", "uploads", nil},
		{"[{name: /rec.bin, path: data/rec.bin}]", "data/up", nil},
		{"", "../" + filepath.Base(dir) + "-other", nil},
		// Where the file system ignores case (macOS, Windows), DATA is data.
		{"[{name: /rec.bin, path: data/rec.bin}]", "DATA", map[bool][]string{true: {"rec.bin"}}[runtime.GOOS == "darwin" || runtime.GOOS == "windows"]},
	} {
		yaml := "outstation: {}\npoints: [{type: binary-input, index: 0, value: on}]\nuploads: {accept: true, dir: '" + c.dir + "'}\n"
		if c.files != "" {
			yaml += "files: " + c.files + "\n"
		}
		if err := os.WriteFile(model, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(model)
		if len(c.refused) == 0 {
			if err != nil {
				t.Errorf("uploads.dir %s: %v", c.dir, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("uploads.dir %s, which holds %v, was accepted", c.dir, c.refused)
			continue
		}
		for _, f := range c.refused {
			if !strings.Contains(err.Error(), f+", which a master could then overwrite") {
				t.Errorf("uploads.dir %s: the error does not name %s:\n%v", c.dir, f, err)
			}
		}
	}
}

// TestDeleteKeepsFilesNotWritten: deleting a file of the model removes no file of the same
// name from uploads.dir that the outstation did not write; deleting an upload does.
func TestDeleteKeepsFilesNotWritten(t *testing.T) {
	fs, _ := uploadServer(t, transferModel+"uploads: {accept: true}\n")
	fs.dir = t.TempDir()
	other := filepath.Join(fs.dir, "model.txt")
	if err := os.WriteFile(other, []byte("not the outstation's"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if st := fs.Delete(ctx, "/model.txt", 0); st != app.FileSuccess {
		t.Fatal(st)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file the outstation did not write was removed: %v", err)
	}
	w, st := fs.Open(ctx, server.FileRequest{Name: "/up.txt", Mode: app.FileModeWrite})
	if st != app.FileSuccess {
		t.Fatal(st)
	}
	_, _ = w.Write([]byte("x"))
	if err := w.Close(false); err != nil {
		t.Fatal(err)
	}
	if st := fs.Delete(ctx, "/up.txt", 0); st != app.FileSuccess {
		t.Fatal(st)
	}
	if _, err := os.Stat(filepath.Join(fs.dir, "up.txt")); !os.IsNotExist(err) {
		t.Errorf("the deleted upload is still on disk: %v", err)
	}
}

// TestUploadsDirHoldsNoKeys: the certificates and keys of `server start` may not be in
// uploads.dir either, where a master's file could replace them.
func TestUploadsDirHoldsNoKeys(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "conf", "model.yaml")
	if err := os.MkdirAll(filepath.Dir(model), 0o750); err != nil {
		t.Fatal(err)
	}
	yaml := "outstation: {}\npoints: [{type: binary-input, index: 0, value: on}]\nuploads: {accept: true, dir: ../up}\n"
	if err := os.WriteFile(model, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(dir, "up", "k.pem")
	for _, c := range []struct {
		flag string
		set  func(*config.ServerConfig)
	}{
		{"--tls-cert", func(c *config.ServerConfig) { c.Cert = inside }},
		{"--tls-key", func(c *config.ServerConfig) { c.Key = inside }},
		{"--tls-client-ca", func(c *config.ServerConfig) { c.ClientCA = inside }},
		{"--tls-ca", func(c *config.ServerConfig) { c.CACert = inside }},
		{"--sa-key-file", func(c *config.ServerConfig) { c.SAKeyFile = inside }},
		{"--sa-update-key-file", func(c *config.ServerConfig) { c.SAUpdateKeyFile = inside }},
	} {
		cfg := &config.ServerConfig{Config: []string{model}}
		c.set(cfg)
		_, err := check(cfg)
		if err == nil || !strings.Contains(err.Error(), c.flag) || !strings.Contains(err.Error(), "uploads.dir") {
			t.Errorf("%s in uploads.dir: %v", c.flag, err)
		}
	}
}
