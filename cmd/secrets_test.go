// SPDX-License-Identifier: MIT

package cmd

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otfabric/go-dnp3/secauth"

	"github.com/otfabric/dnp3ctl/internal/station"
	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// noSecret fails the test when the output of r holds secret in any of the forms a trace or
// an error could print it in: as is, as hex in either case, and as the octets of a %q.
func noSecret(t *testing.T, what string, r result, secret []byte) {
	t.Helper()
	out := r.stdout + r.stderr
	for _, form := range []string{
		string(secret),
		hex.EncodeToString(secret),
		strings.ToUpper(hex.EncodeToString(secret)),
		strings.TrimSpace(hexSpaced(secret)),
		strings.ToUpper(strings.TrimSpace(hexSpaced(secret))),
	} {
		if form != "" && strings.Contains(out, form) {
			t.Errorf("%s: the output holds the secret as %q:\n%s", what, form, out)
		}
	}
}

// hexSpaced is the hex of b with a space between octets, as frame dumps print it.
func hexSpaced(b []byte) string {
	var s strings.Builder
	for _, c := range b {
		s.WriteString(hex.EncodeToString([]byte{c}))
		s.WriteByte(' ')
	}
	return s.String()
}

// Keys and passwords read from a file or the environment appear nowhere in what dnp3ctl
// prints: not in the --debug trace of the frames and fragments, not in go-dnp3's log lines,
// not in results, errors or warnings, in any output format, whether the outstation accepts
// them or not.
func TestSecretsAreNeverPrinted(t *testing.T) {
	update := []byte{0x3c, 0x91, 0x5e, 0x07, 0xd2, 0x48, 0xaf, 0x16, 0x6b, 0xe3, 0x29, 0x84, 0xc7, 0x0a, 0x5f, 0xb1}
	st := stationtest.Start(t, stationtest.Model, func(o *station.Options) { o.Auth = &secauth.User{Number: 1, UpdateKey: update} })
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "update.key")
	if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(update)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := bytes.Repeat([]byte{0xa7}, 16)
	wrongFile := filepath.Join(dir, "wrong.key")
	if err := os.WriteFile(wrongFile, []byte(hex.EncodeToString(wrong)), 0o600); err != nil {
		t.Fatal(err)
	}
	password := []byte("Pa55-w0rd-of-the-operator")
	pwFile := filepath.Join(dir, "password")
	if err := os.WriteFile(pwFile, append(password, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, format := range []string{"text", "json", "table"} {
		// A session with the update key: key change and authenticated requests.
		r := run(t, append([]string{"--debug", "client", "poll"}, append(target(st), "--sa-update-key-file", keyFile, "--format", format)...)...).want(t, 0)
		if !strings.Contains(r.stderr, "debug: ") {
			t.Fatalf("%s: no --debug trace:\n%s", format, r.stderr)
		}
		noSecret(t, format+" poll with the update key from a file", r, update)

		t.Setenv("DNP3CTL_SA_UPDATE_KEY", hex.EncodeToString(update))
		r = run(t, append([]string{"--debug", "client", "poll"}, append(target(st), "--format", format)...)...).want(t, 0)
		noSecret(t, format+" poll with the update key from the environment", r, update)
		t.Setenv("DNP3CTL_SA_UPDATE_KEY", "")

		// A key the outstation does not share: the session fails, the key is not printed.
		r = run(t, append([]string{"--debug", "client", "poll"}, append(target(st), "--sa-update-key-file", wrongFile, "--timeout", "3000", "--format", format)...)...)
		if r.code == 0 {
			t.Errorf("%s: a poll with a wrong update key succeeded", format)
		}
		noSecret(t, format+" poll with a wrong update key", r, wrong)

		// The file password goes out in AUTHENTICATE_FILE; the trace does not show it.
		r = run(t, append([]string{"--debug", "client", "file", "ls"}, append(target(st), "--file-user", "operator", "--file-password-file", pwFile, "--sa-update-key-file", keyFile, "--format", format)...)...)
		if r.code != 6 {
			t.Errorf("%s: file ls with credentials the outstation refuses: exit code %d", format, r.code)
		}
		noSecret(t, format+" file ls with a password file", r, password)
		noSecret(t, format+" file ls with a password file (key)", r, update)

		t.Setenv("DNP3CTL_FILE_PASSWORD", string(password))
		r = run(t, append([]string{"--debug", "client", "file", "ls"}, append(target(st), "--file-user", "operator", "--sa-update-key-file", keyFile, "--format", format)...)...)
		noSecret(t, format+" file ls with the password in the environment", r, password)
		// Both sources at once is refused, without printing either.
		r = run(t, append([]string{"--debug", "client", "file", "ls"}, append(target(st), "--file-user", "operator", "--file-password-file", pwFile, "--format", format)...)...).want(t, 3)
		noSecret(t, format+" file ls with two passwords", r, password)
		t.Setenv("DNP3CTL_FILE_PASSWORD", "")
	}
}
