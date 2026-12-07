package server

import (
	"bytes"
	"testing"

	"github.com/tlalocweb/hulation/config"
	"github.com/tlalocweb/hulation/pkg/auth/opaque"
)

func TestConfigureOpaque(t *testing.T) {
	previous := opaque.Global()
	t.Cleanup(func() { opaque.SetGlobal(previous) })
	t.Setenv(opaque.EnvOPRFSeed, "")
	t.Setenv(opaque.EnvAKESecret, "")

	akeSecret, err := opaque.GenerateAKESecretB64()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DBConfig: &config.DBConfig{},
		OPAQUE: &config.OPAQUEConfig{
			OPRFSeed:  opaque.GenerateSeedB64(),
			AKESecret: akeSecret,
		},
	}
	configureOpaque(cfg)
	first := opaque.Global()
	if first == nil {
		t.Fatal("pinned keys did not initialize OPAQUE")
	}
	configureOpaque(cfg)
	second := opaque.Global()
	if second == nil || !bytes.Equal(first.PublicKey(), second.PublicKey()) {
		t.Fatal("pinned keys did not preserve the server identity")
	}

	cfg.OPAQUE.Disabled = true
	configureOpaque(cfg)
	if opaque.Global() != nil {
		t.Fatal("disabled configuration exposed an OPAQUE server")
	}

	cfg.OPAQUE.Disabled = false
	cfg.DBConfig.Disabled = true
	configureOpaque(cfg)
	if opaque.Global() != nil {
		t.Fatal("no-database configuration initialized an OPAQUE server")
	}
}
