package client

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/pkg/team/pki"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func issueServingIdentity(t *testing.T, ca *pki.CA, address string, key crypto.Signer) tls.Certificate {
	t.Helper()
	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP(address)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.Cert, key.Public(), ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.Cert.Raw}, PrivateKey: key}
}

func TestPostQuantumClientChecksRESTAndGRPC(t *testing.T) {
	trusted, err := pki.GeneratePostQuantumCA("trusted", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pki.GeneratePostQuantumCA("other", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rotation, err := pki.GeneratePostQuantumCA("rotation", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caBundle := append(append([]byte(nil), trusted.CertPEM...), rotation.CertPEM...)
	classical, err := pki.GenerateCA("classical", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pqKey, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	good := issueServingIdentity(t, trusted, "127.0.0.1", pqKey)
	mixed := good
	mixed.Certificate = [][]byte{good.Certificate[0], good.Certificate[1], classical.Cert.Raw}
	goodWithoutRoot := good
	goodWithoutRoot.Certificate = good.Certificate[:1]
	sameKey := issueServingIdentity(t, trusted, "127.0.0.1", trusted.Key)
	sameKeyWithoutRoot := sameKey
	sameKeyWithoutRoot.Certificate = sameKey.Certificate[:1]
	rotationKeyAsLeaf := issueServingIdentity(t, trusted, "127.0.0.1", rotation.Key)

	for _, test := range []struct {
		name  string
		cert  tls.Certificate
		group tls.CurveID
		ok    bool
	}{
		{"trusted hybrid", good, tls.X25519MLKEM768, true},
		{"trusted hybrid without root", goodWithoutRoot, tls.X25519MLKEM768, true},
		{"rotated authority", issueServingIdentity(t, rotation, "127.0.0.1", pqKey), tls.X25519MLKEM768, true},
		{"endpoint shares the presented issuer key", sameKey, tls.X25519MLKEM768, false},
		{"endpoint shares the omitted issuer key", sameKeyWithoutRoot, tls.X25519MLKEM768, false},
		{"endpoint shares a different pinned authority key", rotationKeyAsLeaf, tls.X25519MLKEM768, false},
		{"wrong hostname", issueServingIdentity(t, trusted, "127.0.0.2", pqKey), tls.X25519MLKEM768, false},
		{"wrong authority", issueServingIdentity(t, other, "127.0.0.1", pqKey), tls.X25519MLKEM768, false},
		{"classical leaf", issueServingIdentity(t, trusted, "127.0.0.1", ecKey), tls.X25519MLKEM768, false},
		{"extra classical chain certificate", mixed, tls.X25519MLKEM768, false},
		{"classical key exchange", good, tls.X25519, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			rpc := grpc.NewServer()
			healthpb.RegisterHealthServer(rpc, health.NewServer())
			t.Cleanup(rpc.Stop)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS.Version != tls.VersionTLS13 || r.TLS.CurveID != tls.X25519MLKEM768 || r.TLS.DidResume {
					t.Errorf("unexpected request TLS profile: version %#x, group %v, resumed %t",
						r.TLS.Version, r.TLS.CurveID, r.TLS.DidResume)
				}
				if strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
					rpc.ServeHTTP(w, r)
					return
				}
				if r.URL.Path != "/api/auth/ok" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("administration request did not reach the expected route")
				}
				_, _ = w.Write([]byte(`{"id":"fixture"}`))
			}))
			server.EnableHTTP2 = true
			server.TLS = &tls.Config{
				Certificates:     []tls.Certificate{test.cert},
				MinVersion:       tls.VersionTLS13,
				CurvePreferences: []tls.CurveID{test.group},
			}
			server.StartTLS()
			t.Cleanup(server.Close)

			cl, err := NewPostQuantumClient(server.URL, "fixture-token", caBundle)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cl.GetHTTPClient().CloseIdleConnections)
			cl.SetInsecure(true)
			cl.InsecureSkipTLSVerify = true
			if _, err := cl.StatusAuthOK(); (err == nil) != test.ok {
				t.Errorf("REST request: %v", err)
			}
			if err := cl.DialGRPC(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cl.CloseGRPC() })
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			response, err := healthpb.NewHealthClient(cl.grpc.conn).Check(ctx, &healthpb.HealthCheckRequest{})
			if (err == nil) != test.ok {
				t.Errorf("gRPC request: %v", err)
			}
			if test.ok {
				if response.GetStatus() != healthpb.HealthCheckResponse_SERVING || requests.Load() != 2 {
					t.Fatalf("expected one REST and one gRPC request, got %d requests", requests.Load())
				}
			} else if requests.Load() != 0 {
				t.Fatal("a request reached the server despite the TLS refusal")
			}
		})
	}
}

func TestPostQuantumClientRejectsOutOfScopeRequestsAndTrust(t *testing.T) {
	trusted, err := pki.GeneratePostQuantumCA("trusted", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	classical, err := pki.GenerateCA("classical", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	mixed := append(append([]byte(nil), trusted.CertPEM...), classical.CertPEM...)
	malformed := append([]byte("-----BEGIN CERTIFICATE-----\nbad\n"), trusted.CertPEM...)
	for name, roots := range map[string][]byte{"empty": nil, "classical": classical.CertPEM, "mixed": mixed, "malformed": malformed} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewPostQuantumClient("https://localhost", "", roots); err == nil {
				t.Fatal("invalid trust bundle accepted")
			}
		})
	}
	if _, err := NewPostQuantumClient("http://localhost", "", trusted.CertPEM); err == nil {
		t.Fatal("plaintext endpoint accepted")
	}

	var redirected atomic.Bool
	fallback := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Store(true)
	}))
	t.Cleanup(fallback.Close)
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fallback.URL, http.StatusTemporaryRedirect)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{issueServingIdentity(t, trusted, "127.0.0.1", key)}}
	server.StartTLS()
	t.Cleanup(server.Close)
	cl, err := NewPostQuantumClient(server.URL, "fixture-token", trusted.CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.GetHTTPClient().CloseIdleConnections)
	if _, err := cl.StatusAuthOK(); err == nil || !strings.Contains(err.Error(), "configured HTTPS origin") {
		t.Fatalf("expected a managed TLS origin refusal, got %v", err)
	}
	if redirected.Load() {
		t.Fatal("the redirect received a request")
	}
}

func TestPostQuantumFormAndLanderRequestsUsePinnedTLS(t *testing.T) {
	trusted, err := pki.GeneratePostQuantumCA("serving test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	const form = `{"name":"fixture","schema":"{}"}`
	const lander = `{"name":"fixture"}`
	for _, test := range []struct {
		method, path  string
		status        int
		authenticated bool
		send          func(*Client) error
	}{
		{"POST", "/api/form/create", http.StatusOK, true, func(c *Client) error { return c.FormCreate(form) }},
		{"PATCH", "/api/form/fixture", http.StatusOK, true, func(c *Client) error { return c.FormModify("fixture", form) }},
		{"DELETE", "/api/form/fixture", http.StatusOK, true, func(c *Client) error { return c.FormDelete("fixture") }},
		{"POST", "/api/lander/create", http.StatusCreated, true, func(c *Client) error { _, err := c.LanderCreate(lander); return err }},
		{"PATCH", "/api/lander/fixture", http.StatusOK, true, func(c *Client) error { return c.LanderModify("fixture", lander) }},
		{"DELETE", "/api/lander/fixture", http.StatusOK, true, func(c *Client) error { return c.LanderDelete("fixture") }},
		{"POST", "/v/sub/fixture", http.StatusOK, false, func(c *Client) error {
			_, err := c.FormSubmit([]byte(`{}`), "fixture", "example&site")
			return err
		}},
	} {
		t.Run(test.method+test.path, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS.Version != tls.VersionTLS13 || r.TLS.CurveID != tls.X25519MLKEM768 || r.TLS.DidResume {
					t.Error("request did not use the managed TLS profile")
				}
				if r.Method != test.method || r.URL.Path != "/site"+test.path {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if test.authenticated {
					if r.Header.Get("Authorization") != "Bearer fixture-token" {
						t.Error("request did not include the expected credential")
					}
				} else if r.Header.Get("Authorization") != "" || r.URL.Query().Get("h") != "example&site" || r.URL.Query().Get("r") == "" {
					t.Error("unexpected submission credential or query")
				}
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(`{"id":"fixture"}`))
			}))
			server.TLS = &tls.Config{
				Certificates:     []tls.Certificate{issueServingIdentity(t, trusted, "127.0.0.1", key)},
				MinVersion:       tls.VersionTLS13,
				CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
			}
			server.StartTLS()
			t.Cleanup(server.Close)
			c, err := NewPostQuantumClient(server.URL+"/site", "fixture-token", trusted.CertPEM)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.GetHTTPClient().CloseIdleConnections)
			if err := test.send(c); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 1 {
				t.Errorf("got %d requests, want 1", requests.Load())
			}
		})
	}
}
