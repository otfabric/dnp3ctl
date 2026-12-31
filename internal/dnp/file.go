// SPDX-License-Identifier: MIT

package dnp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/otfabric/go-dnp3/app"
	"github.com/otfabric/go-dnp3/client"

	"github.com/otfabric/dnp3ctl/internal/config"
	"github.com/otfabric/dnp3ctl/internal/errs"
	"github.com/otfabric/dnp3ctl/internal/types"
)

// FileEntry converts a file descriptor into the entry of the results.
func FileEntry(d app.FileDescriptor) types.FileEntry {
	kind := "file"
	if d.Type == app.FileTypeDirectory {
		kind = "directory"
	}
	return types.FileEntry{Name: d.Name, Type: kind, Size: d.Size, Created: timeText(d.Created), Permissions: d.Permissions.String()}
}

// filePassword returns the password of --file-user: from --file-password-file or
// DNP3CTL_FILE_PASSWORD, never from the command line.
func filePassword(cfg config.FileAuthConfig) (string, error) {
	switch {
	case cfg.FileUser == "" && (cfg.FilePasswordFile != "" || cfg.FilePassword != ""):
		return "", fmt.Errorf("a file password needs --file-user")
	case cfg.FileUser == "":
		return "", nil
	case cfg.FilePasswordFile != "" && cfg.FilePassword != "":
		return "", fmt.Errorf("--file-password-file and DNP3CTL_FILE_PASSWORD are mutually exclusive")
	case cfg.FilePasswordFile != "":
		checkSecretFile(cfg.FilePasswordFile, "file password")
		data, err := os.ReadFile(filepath.Clean(cfg.FilePasswordFile))
		if err != nil {
			return "", fmt.Errorf("reading the file password: %w", err)
		}
		return strings.TrimRight(string(data), "\r\n"), nil
	}
	return cfg.FilePassword, nil
}

// fileOptions authenticates when --file-user is set and returns the options of a transfer.
func fileOptions(ctx context.Context, s *Session, cfg config.FileAuthConfig) (client.FileOptions, error) {
	o := client.FileOptions{MaxBlockSize: cfg.BlockSize}
	if cfg.FileUser == "" {
		return o, nil
	}
	password, err := filePassword(cfg)
	if err != nil {
		return o, errs.WrapValidation(err)
	}
	key, err := s.AuthenticateFile(ctx, cfg.FileUser, password)
	if err != nil {
		return o, err
	}
	if key == 0 {
		return o, errs.New(errs.KindRefused, errs.CodeFileRefused, fmt.Sprintf("the outstation refused the file credentials of user %q", cfg.FileUser), nil)
	}
	o.AuthKey = key
	return o, nil
}

func checkFile(cc *config.ConnConfig, fa *config.FileAuthConfig, p string) error {
	if err := Validate(cc); err != nil {
		return err
	}
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("no file given: set --path")
	}
	if len(p) > math.MaxUint16 {
		return fmt.Errorf("--path is longer than %d octets", math.MaxUint16)
	}
	if fa != nil {
		if _, err := filePassword(*fa); err != nil {
			return err
		}
	}
	return nil
}

func checksum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CheckFileList validates the configuration of `client file ls`.
func CheckFileList(cfg *config.FileListConfig) error {
	return checkFile(&cfg.ConnConfig, &cfg.FileAuthConfig, cfg.Path)
}

// FileList lists a directory of the outstation.
func FileList(ctx context.Context, cfg *config.FileListConfig, trace io.Writer) (*types.FileListResult, error) {
	s, err := Dial(ctx, &cfg.ConnConfig, trace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var entries []app.FileDescriptor
	if _, err := s.request(ctx, func(ctx context.Context) error {
		o, err := fileOptions(ctx, s, cfg.FileAuthConfig)
		if err != nil {
			return err
		}
		entries, err = s.ListDirectory(ctx, cfg.Path, o)
		return err
	}); err != nil {
		return nil, WrapError(err)
	}
	res := &types.FileListResult{Target: s.Target.String(), Outstation: s.Outstation, Path: cfg.Path, Entries: []types.FileEntry{}}
	for _, d := range entries {
		res.Entries = append(res.Entries, FileEntry(d))
	}
	res.Count = len(res.Entries)
	return res, nil
}

// CheckFileInfo validates the configuration of `client file info`.
func CheckFileInfo(cfg *config.FileInfoConfig) error {
	return checkFile(&cfg.ConnConfig, nil, cfg.Path)
}

// FileInfo returns the descriptor of a file or directory of the outstation.
func FileInfo(ctx context.Context, cfg *config.FileInfoConfig, trace io.Writer) (*types.FileInfoResult, error) {
	s, err := Dial(ctx, &cfg.ConnConfig, trace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var d app.FileDescriptor
	if _, err := s.request(ctx, func(ctx context.Context) error {
		var rerr error
		d, rerr = s.FileInfo(ctx, cfg.Path)
		return rerr
	}); err != nil {
		return nil, WrapError(err)
	}
	entry := FileEntry(d)
	if entry.Name == "" {
		entry.Name = cfg.Path
	}
	return &types.FileInfoResult{Target: s.Target.String(), Outstation: s.Outstation, Path: cfg.Path, Entry: entry}, nil
}

// GetOutput returns the local file `client file get` writes: --output, or the base name of
// --path.
func GetOutput(cfg *config.FileGetConfig) string {
	if cfg.Output != "" {
		return cfg.Output
	}
	return path.Base(strings.ReplaceAll(cfg.Path, "\\", "/"))
}

// CheckFileGet validates the configuration of `client file get`.
func CheckFileGet(cfg *config.FileGetConfig) error {
	if err := checkFile(&cfg.ConnConfig, &cfg.FileAuthConfig, cfg.Path); err != nil {
		return err
	}
	out := GetOutput(cfg)
	switch {
	case cfg.Output == "-":
		return nil
	case out == "", out == ".", out == "/", out == "-", cfg.Output == "" && !filepath.IsLocal(out):
		// The name comes from the outstation's side: it must name a file in the current
		// directory, not "..", a drive (C:x), a device of Windows (NUL, COM1) or "-",
		// which would mean stdout.
		return fmt.Errorf("cannot name the local file after --path %q: set --output", cfg.Path)
	}
	return checkOutput(out, cfg.Force)
}

// checkOutput refuses an output that exists, without force; with force, one that is
// neither a regular file nor a symbolic link (a device, a directory): the output is
// replaced by a rename, which replaces a symbolic link itself and not what it points to,
// and which a device must not be.
func checkOutput(out string, force bool) error {
	fi, err := os.Lstat(out)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return errs.Output(errs.CodeOutputFileCreateFailed, err)
	case !force:
		return errs.InvalidInput(errs.CodeOutputFileCreateFailed, fmt.Sprintf("%s exists: pass --force to replace it", out), os.ErrExist)
	case !fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0:
		return errs.InvalidInput(errs.CodeOutputFileCreateFailed, fmt.Sprintf("%s is not a regular file: --force replaces only a file or a symbolic link; use --output - to write to stdout", out), nil)
	}
	return nil
}

// FileGet reads a file of the outstation into the local file of cfg, or into content for
// --output -. The file is written as it arrives to a temporary file, in the directory of
// the local file (in the temporary directory for --output -), so that the memory it takes
// does not grow with the size of the file the outstation sends. The temporary file becomes
// the local file once the transfer completed, and is removed when it did not: a failed
// transfer leaves no local file and does not touch an existing one.
func FileGet(ctx context.Context, cfg *config.FileGetConfig, trace, content io.Writer) (*types.FileTransferResult, error) {
	out := GetOutput(cfg)
	dir := os.TempDir()
	if out != "-" {
		dir = filepath.Dir(filepath.Clean(out))
	}
	tmp, err := os.CreateTemp(dir, ".dnp3ctl-get-*.part")
	if err != nil {
		if out == "-" {
			// The file goes to stdout through a temporary file, so that memory stays bounded.
			return nil, errs.New(errs.KindOutput, errs.CodeOutputFileCreateFailed,
				fmt.Sprintf("--output - needs a writable temporary directory (%s): set TMPDIR to one: %v", dir, err), err)
		}
		return nil, errs.Output(errs.CodeOutputFileCreateFailed, err)
	}
	kept := false
	defer func() {
		if !kept {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	s, err := Dial(ctx, &cfg.ConnConfig, trace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	sum := sha256.New()
	w := &writeErr{w: io.MultiWriter(tmp, sum)}
	var n int64
	took, err := s.request(ctx, func(ctx context.Context) error {
		o, err := fileOptions(ctx, s, cfg.FileAuthConfig)
		if err != nil {
			return err
		}
		n, err = s.ReadFile(ctx, cfg.Path, w, o)
		return err
	})
	switch {
	case w.err != nil:
		return nil, errs.Output(errs.CodeOutputFileWriteFailed, w.err)
	case err != nil:
		return nil, WrapError(err)
	}
	res := &types.FileTransferResult{
		Target: s.Target.String(), Outstation: s.Outstation, Direction: "download", Path: cfg.Path,
		Length: n, SHA256: hex.EncodeToString(sum.Sum(nil)), DurationMs: ms(took),
	}
	if out == "-" {
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return nil, errs.Output(errs.CodeOutputFileWriteFailed, err)
		}
		if _, err := io.Copy(content, tmp); err != nil {
			return nil, errs.Output(errs.CodeOutputWriteFailed, err)
		}
		return res, nil
	}
	if err := tmp.Close(); err != nil {
		return nil, errs.Output(errs.CodeOutputFileWriteFailed, err)
	}
	if err := checkOutput(out, cfg.Force); err != nil {
		return nil, err
	}
	if cfg.Force {
		err = os.Rename(tmp.Name(), filepath.Clean(out))
	} else {
		err = placeNew(tmp.Name(), filepath.Clean(out))
	}
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil, errs.InvalidInput(errs.CodeOutputFileCreateFailed, fmt.Sprintf("%s exists: pass --force to replace it", out), err)
	case err != nil:
		return nil, errs.Output(errs.CodeOutputFileCreateFailed, err)
	}
	kept = true
	res.Local = out
	return res, nil
}

// hardLink makes a hard link; a variable so that tests can take the way of a file system
// without hard links.
var hardLink = os.Link

// placeNew makes the complete temporary file tmp the new file out, and fails with an
// error of [fs.ErrExist] when out exists, also when it came to exist during the transfer:
// a hard link, which never replaces a name, or where the file system has none, a copy
// into a file created exclusively. tmp is removed either way.
func placeNew(tmp, out string) (err error) {
	defer func() { _ = os.Remove(tmp) }()
	lerr := hardLink(tmp, out)
	if lerr == nil || errors.Is(lerr, fs.ErrExist) {
		return lerr
	}
	src, err := os.Open(filepath.Clean(tmp))
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(filepath.Clean(out), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(out)
		}
	}()
	_, err = io.Copy(dst, src)
	return err
}

// writeErr is a writer that keeps the error of the writer it wraps: a local file that
// cannot be written is an error of the output, not of the transfer.
type writeErr struct {
	w   io.Writer
	err error
}

func (e *writeErr) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if err != nil && e.err == nil {
		e.err = err
	}
	return n, err
}

// CheckFilePut validates the configuration of `client file put`, the input file included.
func CheckFilePut(cfg *config.FilePutConfig) error {
	if err := checkFile(&cfg.ConnConfig, &cfg.FileAuthConfig, cfg.Path); err != nil {
		return err
	}
	if _, err := ParsePermissions(cfg.Permissions); err != nil {
		return err
	}
	if _, err := parseCreated(cfg.Created); err != nil {
		return err
	}
	if cfg.Input == "" {
		return fmt.Errorf("no input given: set --input to the file to send")
	}
	info, err := os.Stat(cfg.Input)
	switch {
	case err != nil:
		return errs.InvalidInput(errs.CodeInputFileOpenFailed, fmt.Sprintf("input file: %v", err), err)
	case info.IsDir():
		return fmt.Errorf("input file %s is a directory", cfg.Input)
	case info.Size() > math.MaxUint32:
		return fmt.Errorf("input file %s has %d octets: the maximum is %d", cfg.Input, info.Size(), uint32(math.MaxUint32))
	}
	return nil
}

// parseCreated parses --created of `client file put`: an RFC 3339 time, or empty (and now)
// for the time of the request.
func parseCreated(s string) (time.Time, error) {
	t, err := ParseTime(s, func() time.Time { return time.Time{} })
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid --created %q: use now or an RFC 3339 time such as 2026-01-31T12:00:00Z", strings.TrimSpace(s))
	}
	return t, nil
}

// FilePut writes a local file to the outstation.
func FilePut(ctx context.Context, cfg *config.FilePutConfig, trace io.Writer) (*types.FileTransferResult, error) {
	perm, err := ParsePermissions(cfg.Permissions)
	if err != nil {
		return nil, err
	}
	created, err := parseCreated(cfg.Created)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Clean(cfg.Input))
	if err != nil {
		return nil, errs.InvalidInput(errs.CodeInputFileOpenFailed, fmt.Sprintf("input file: %v", err), err)
	}
	// CheckFilePut looked at the size, but the file may have grown since, or be a pipe
	// whose size Stat does not know.
	size := len(data)
	if int64(size) > math.MaxUint32 {
		return nil, errs.InvalidInput(errs.CodeInvalidInput, fmt.Sprintf("input file %s has %d octets: the maximum is %d", cfg.Input, size, uint32(math.MaxUint32)), nil)
	}
	s, err := Dial(ctx, &cfg.ConnConfig, trace)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var n int64
	took, err := s.request(ctx, func(ctx context.Context) error {
		o, err := fileOptions(ctx, s, cfg.FileAuthConfig)
		if err != nil {
			return err
		}
		o.Permissions, o.Append, o.Created = perm, cfg.Append, created
		n, err = s.WriteFile(ctx, cfg.Path, bytes.NewReader(data), uint32(min(uint64(max(size, 0)), math.MaxUint32)), o)
		return err
	})
	if err != nil {
		return nil, WrapError(err)
	}
	return &types.FileTransferResult{
		Target: s.Target.String(), Outstation: s.Outstation, Direction: "upload", Path: cfg.Path, Local: cfg.Input, Append: cfg.Append,
		Length: n, SHA256: checksum(data), DurationMs: ms(took),
	}, nil
}

// CheckFileDelete validates the configuration of `client file rm`.
func CheckFileDelete(cfg *config.FileDeleteConfig) error {
	return checkFile(&cfg.ConnConfig, &cfg.FileAuthConfig, cfg.Path)
}

// FileDelete deletes a file of the outstation.
func FileDelete(ctx context.Context, cfg *config.FileDeleteConfig, trace io.Writer) (*types.ConfirmedResult, error) {
	res := &types.ConfirmedResult{Request: "delete-file", Path: cfg.Path}
	return confirmed(ctx, &cfg.ConnConfig, trace, res, func(ctx context.Context, s *Session) error {
		o, err := fileOptions(ctx, s, cfg.FileAuthConfig)
		if err != nil {
			return err
		}
		return s.DeleteFile(ctx, cfg.Path, o)
	})
}
