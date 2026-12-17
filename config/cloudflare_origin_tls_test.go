package config

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCloudflareOriginAPITLS(t *testing.T) {
	for _, profile := range []struct {
		name   string
		group  tls.CurveID
		accept bool
	}{
		{"classical", tls.X25519, false},
		{"hybrid", tls.X25519MLKEM768, true},
	} {
		t.Run(profile.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS.Version != tls.VersionTLS13 || r.TLS.CurveID != tls.X25519MLKEM768 {
					t.Error("Expected TLS 1.3 with X25519MLKEM768")
				}
				if r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("Expected the fixture credential")
				}
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			}))
			server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{profile.group}}
			server.StartTLS()
			t.Cleanup(server.Close)

			client := *cloudflareOriginHTTPClient
			transport := client.Transport.(*http.Transport).Clone()
			transport.TLSClientConfig.RootCAs = x509.NewCertPool()
			transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())
			client.Transport = transport
			t.Cleanup(transport.CloseIdleConnections)
			req, err := http.NewRequest(http.MethodPost, server.URL+"/certificates", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer fixture-token")
			resp, err := client.Do(req)
			if !profile.accept {
				if err == nil || requests.Load() != 0 {
					t.Fatal("A classical TLS peer reached the API request")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusTemporaryRedirect || requests.Load() != 1 {
				t.Fatal("The API sent the request again after a redirect")
			}
		})
	}
}
