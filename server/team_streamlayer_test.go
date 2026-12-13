package server

import (
	"testing"

	"github.com/tlalocweb/hulation/config"
)

func TestPostQuantumStreamLayerDistinguishesSoloAndPartialPKI(t *testing.T) {
	cfg := &config.Config{
		PostQuantumTLS: true,
		Team:           &config.TeamConfig{Bootstrap: "solo", PKI: &config.PKIConfig{}},
	}
	layer, err := buildTeamStreamLayer(cfg, "")
	if err != nil || layer != nil {
		t.Fatalf("empty PKI should use the solo transport: %v", err)
	}

	cfg.Team.PKI.CACert = "configured-root.pem"
	if _, err := buildTeamStreamLayer(cfg, ""); err == nil {
		t.Fatal("accepted a partial team PKI")
	}
}
