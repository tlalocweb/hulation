package ddns

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCloudflareCredentialTLS(t *testing.T) {
	const token = "fixture-token"
	for _, profile := range []struct {
		name     string
		version  uint16
		group    tls.CurveID
		trusted  bool
		redirect bool
	}{
		{name: "hybrid", version: tls.VersionTLS13, group: tls.X25519MLKEM768, trusted: true},
		{name: "classical", version: tls.VersionTLS13, group: tls.X25519, trusted: true},
		{name: "TLS 1.2", version: tls.VersionTLS12, group: tls.X25519, trusted: true},
		{name: "untrusted", version: tls.VersionTLS13, group: tls.X25519MLKEM768},
		{name: "redirect", version: tls.VersionTLS13, group: tls.X25519MLKEM768, trusted: true, redirect: true},
	} {
		t.Run(profile.name, func(t *testing.T) {
			record := Record{
				Name: "app.example.com", Type: "A", Content: "203.0.113.5", Proxied: true,
				TTL: 1, APIToken: token, ZoneID: "fixture",
			}
			mock := &cfMock{t: t, records: []cfDNSRecord{{
				Content: record.Content, Proxied: record.Proxied, TTL: record.TTL,
			}}}
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS.Version != tls.VersionTLS13 || r.TLS.CurveID != tls.X25519MLKEM768 {
					t.Error("Expected TLS 1.3 with X25519MLKEM768")
				}
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("Expected the fixture credential")
				}
				if profile.redirect {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				mock.handle(w, r)
			}))
			server.TLS = &tls.Config{
				MinVersion: profile.version, MaxVersion: profile.version,
				CurvePreferences: []tls.CurveID{profile.group},
			}
			server.StartTLS()
			t.Cleanup(server.Close)

			provider := NewCloudflareProvider(WithAPIBase(server.URL))
			transport := provider.httpClient.Transport.(*http.Transport)
			transport.TLSClientConfig.RootCAs = x509.NewCertPool()
			if profile.trusted {
				transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())
			}
			t.Cleanup(transport.CloseIdleConnections)

			err := provider.EnsureRecord(context.Background(), record)
			switch profile.name {
			case "hybrid":
				if err != nil || requests.Load() != 1 {
					t.Fatalf("Hybrid request count = %d, error = %v", requests.Load(), err)
				}
			case "redirect":
				if err == nil || !strings.Contains(err.Error(), "redirect HTTP 307") || requests.Load() != 1 {
					t.Fatalf("Redirect request count = %d, error = %v", requests.Load(), err)
				}
			default:
				if err == nil || requests.Load() != 0 {
					t.Fatalf("Refused request count = %d, error = %v", requests.Load(), err)
				}
			}
		})
	}
}
