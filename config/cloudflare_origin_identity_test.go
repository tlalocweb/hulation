package config

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type originTestTransport func(*http.Request) (*http.Response, error)

func (transport originTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func originTestCertificate(t *testing.T, key *ecdsa.PrivateKey, subjectKey any, hosts []string, before, after time.Time) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     hosts,
		NotBefore:    before,
		NotAfter:     after,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, subjectKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func originTestKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func TestCloudflareOriginCacheValidatesIdentity(t *testing.T) {
	key, keyPEM := originTestKey(t)
	now := time.Now()
	certPath := filepath.Join(t.TempDir(), "origin.crt")
	keyPath := filepath.Join(t.TempDir(), "origin.key")
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name          string
		keyType       string
		names         []string
		requested     []string
		before, after time.Time
		errorText     string
	}{
		{"covered aliases", "ecdsa", []string{"origin.example.com", "*.assets.example.com"}, []string{"origin.example.com", "static.assets.example.com"}, now.Add(-time.Hour), now.Add(time.Hour), ""},
		{"wrong alias", "ecdsa", []string{"origin.example.com"}, []string{"origin.example.com", "other.example.com"}, now.Add(-time.Hour), now.Add(time.Hour), "does not cover"},
		{"wrong key profile", "rsa", []string{"origin.example.com"}, []string{"origin.example.com"}, now.Add(-time.Hour), now.Add(time.Hour), "requires an RSA key"},
		{"not yet valid", "ecdsa", []string{"origin.example.com"}, []string{"origin.example.com"}, now.Add(time.Hour), now.Add(2 * time.Hour), "currently valid leaf"},
		{"expired", "ecdsa", []string{"origin.example.com"}, []string{"origin.example.com"}, now.Add(-2 * time.Hour), now.Add(-time.Hour), "currently valid leaf"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cert := originTestCertificate(t, key, &key.PublicKey, test.names, test.before, test.after)
			if err := os.WriteFile(certPath, cert, 0644); err != nil {
				t.Fatal(err)
			}
			config := CloudflareOriginCAConfig{KeyType: test.keyType}
			_, err := config.loadCachedCert(certPath, keyPath, test.requested)
			if test.errorText == "" && err != nil {
				t.Fatal(err)
			}
			if test.errorText != "" && (err == nil || !strings.Contains(err.Error(), test.errorText)) {
				t.Fatalf("Unexpected cache validation result: %v", err)
			}
		})
	}
}

func TestCloudflareOriginRejectsWrongIssuedIdentityBeforeCaching(t *testing.T) {
	key, keyPEM := originTestKey(t)
	now := time.Now()
	origin := "origin.example.com"
	previous := originTestCertificate(t, key, &key.PublicKey, []string{origin}, now.Add(-time.Hour), now.Add(time.Hour))
	directory := t.TempDir()
	certPath := filepath.Join(directory, "origin.crt")
	keyPath := filepath.Join(directory, "origin.key")
	if err := os.WriteFile(certPath, previous, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}

	client := cloudflareOriginHTTPClient
	t.Cleanup(func() { cloudflareOriginHTTPClient = client })
	cloudflareOriginHTTPClient = &http.Client{Transport: originTestTransport(func(request *http.Request) (*http.Response, error) {
		var body cfCreateCertRequest
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		block, _ := pem.Decode([]byte(body.CSR))
		if block == nil {
			t.Fatal("Missing PEM request")
		}
		csr, err := x509.ParseCertificateRequest(block.Bytes)
		if err != nil {
			return nil, err
		}
		if err := csr.CheckSignature(); err != nil {
			return nil, err
		}
		issued := originTestCertificate(t, key, csr.PublicKey, []string{"wrong.example.com"}, now.Add(-time.Hour), now.Add(24*time.Hour))
		result, err := json.Marshal(cfCertResult{ID: "test-issuer-id", Certificate: string(issued)})
		if err != nil {
			return nil, err
		}
		reply, err := json.Marshal(cfAPIResponse{Success: true, Result: result})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(reply))}, err
	})}
	config := CloudflareOriginCAConfig{APIToken: "fixture", KeyType: "ecdsa"}
	_, err := config.provisionNewCert([]string{origin}, certPath, keyPath, filepath.Join(directory, "origin.json"))
	if err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("Unexpected issuance result: %v", err)
	}
	for path, expected := range map[string][]byte{certPath: previous, keyPath: keyPEM} {
		content, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(content, expected) {
			t.Fatalf("Invalid issuance changed %s: %v", filepath.Base(path), err)
		}
	}
}
