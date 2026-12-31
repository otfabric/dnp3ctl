// SPDX-License-Identifier: MIT

package dnp_test

import (
	"bytes"
	"crypto/tls"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/dnp3ctl/internal/config"
	"github.com/otfabric/dnp3ctl/internal/dnp"
	"github.com/otfabric/dnp3ctl/internal/errs"
	"github.com/otfabric/dnp3ctl/internal/stationtest"
)

// TestListenTLSVerifiesTheOutstation: over TLS with --listen the master is the TLS server,
// and the outstation's certificate is always verified: without --tls-ca there is nothing to
// verify it against, and the configuration is refused before anything listens.
func TestListenTLSVerifiesTheOutstation(t *testing.T) {
	certs := stationtest.NewCerts(t)
	if _, err := dnp.ListenTLS(config.TLSConfig{Cert: certs.ServerCert, Key: certs.ServerKey}); err == nil || !strings.Contains(err.Error(), "--tls-ca") {
		t.Errorf("--listen over TLS without --tls-ca: %v", err)
	}
	cfg := &config.ConnConfig{Listen: "127.0.0.1:19999", AddressConfig: config.AddressConfig{Master: 1, Outstation: 10},
		TLSConfig: config.TLSConfig{Cert: certs.ServerCert, Key: certs.ServerKey}}
	err := dnp.Validate(cfg)
	if e, ok := errs.As(err); !ok || e.Kind != errs.KindInvalidInput || e.Code != errs.CodeInvalidFlagCombination {
		t.Errorf("Validate: %v, want invalid_flag_combination", err)
	}
	cfg.CACert = certs.CA
	if err := dnp.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	c, err := dnp.ListenTLS(cfg.TLSConfig)
	if err != nil {
		t.Fatal(err)
	}
	if c.ClientAuth != tls.RequireAndVerifyClientCert || c.ClientCAs == nil {
		t.Errorf("client auth %v, CAs %v: the outstation's certificate is not required", c.ClientAuth, c.ClientCAs)
	}
}

// TestTLSKeyFileWarning: a TLS private key that other users can read gets the warning the
// key files of secure authentication get, as the client's and as the server's key.
func TestTLSKeyFileWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	certs := stationtest.NewCerts(t)
	if err := os.Chmod(certs.ServerKey, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(certs.ClientKey, 0o604); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	defer dnp.SetWarningOutput(&out)()
	if _, err := dnp.ServerTLS(certs.ServerCert, certs.ServerKey, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := dnp.ClientTLS(config.TLSConfig{CACert: certs.CA, Cert: certs.ClientCert, Key: certs.ClientKey}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"warning: the TLS private key file " + certs.ServerKey + " is accessible to other users (mode 0640)",
		"warning: the TLS private key file " + certs.ClientKey + " is accessible to other users (mode 0604)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := os.Chmod(certs.ServerKey, 0o600); err != nil {
		t.Fatal(err)
	}
	certs2 := stationtest.NewCerts(t)
	if _, err := dnp.ServerTLS(certs2.ServerCert, certs2.ServerKey, ""); err != nil || out.Len() != 0 {
		t.Errorf("a key of mode 0600: %v, %q", err, out.String())
	}
}
