// SPDX-License-Identifier: MIT

package dnp_test

import (
	"crypto/tls"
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
