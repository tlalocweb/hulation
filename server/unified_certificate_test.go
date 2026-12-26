package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/config"
	"github.com/tlalocweb/hulation/pkg/team/pki"
)

func TestPostQuantumVhostServingNames(t *testing.T) {
	issuer, err := pki.GeneratePostQuantumCA("origin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	fallback, err := pki.GenerateNodeCert(issuer, "origin", "primary", "primary.test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	override, err := pki.GenerateNodeCert(issuer, "origin", "site", "site.test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	static := &config.SSLConfig{
		Cert: string(fallback.CertPEM) + string(issuer.CertPEM),
		Key:  string(fallback.KeyPEM),
	}
	if err := static.LoadSSLConfig(); err != nil {
		t.Fatal(err)
	}
	overrideCert := &config.SSLConfig{
		Cert: string(override.CertPEM) + string(issuer.CertPEM),
		Key:  string(override.KeyPEM),
	}
	for _, tc := range []struct {
		name, host, alias, wantError string
		certificate                  *config.SSLConfig
	}{
		{name: "matching fallback", host: "primary.test"},
		{name: "matching override", host: "site.test", certificate: overrideCert},
		{name: "wrong fallback", host: "site.test", wantError: "site.test"},
		{name: "wrong override", host: "primary.test", certificate: overrideCert, wantError: "primary.test"},
		{name: "missing alias", host: "site.test", alias: "alias.test", certificate: overrideCert, wantError: "alias.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := &config.Server{Host: tc.host, SSL: tc.certificate}
			if tc.alias != "" {
				site.Aliases = []string{tc.alias}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg := &config.Config{
				PostQuantumTLS: true,
				HulaSSL:        static,
				DBConfig:       &config.DBConfig{Disabled: true},
				Servers:        []*config.Server{site},
				BounceTimeout:  2000,
			}
			previous := config.GetConfig()
			config.SetConfigForTesting(cfg)
			t.Cleanup(func() { config.SetConfigForTesting(previous) })
			_, err := BootUnifiedServer(ctx, cfg)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("wanted %q, got %v", tc.wantError, err)
			}
		})
	}
}
