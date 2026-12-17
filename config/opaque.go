package config

// OPAQUEConfig carries the operator-pinned key material for the
// OPAQUE PAKE subsystem (pkg/auth/opaque).
//
// Key material is base64-encoded. An enabled instance without pinned
// keys generates temporary material at startup. Provision both keys
// with hula opaque-seed-update before registering persistent accounts.
//
// IMPORTANT: changing either of these invalidates every existing
// OPAQUE record. Treat them as part of the server's identity.
type OPAQUEConfig struct {
	// Disabled skips local password authentication on this instance.
	Disabled bool `yaml:"disabled,omitempty"`

	// OPRFSeed is 64 bytes (Ristretto255-SHA512 default). Env-bound
	// to HULA_OPAQUE_OPRF_SEED, which wins over yaml.
	OPRFSeed string `yaml:"oprf_seed,omitempty" env:"HULA_OPAQUE_OPRF_SEED"`
	// AKESecret is the long-lived AKE private-scalar (encoded
	// scalar bytes for the OPRF group). Env: HULA_OPAQUE_AKE_SECRET.
	AKESecret string `yaml:"ake_secret,omitempty" env:"HULA_OPAQUE_AKE_SECRET"`
}
