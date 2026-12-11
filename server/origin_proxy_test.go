package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/config"
)

func TestOriginProxyOnlyServesConfiguredRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Forwarded-Scheme-Test", r.Header.Get("X-Forwarded-Proto"))
		_, _ = io.WriteString(w, r.URL.RequestURI())
	}))
	defer upstream.Close()

	dir, err := os.MkdirTemp("", "origin-proxy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "http.sock")
	yaml := "origin_proxy_only: true\norigin_proxy_socket: " + socket + "\n" +
		"proxies:\n  - target: " + upstream.URL + "\n    by_domain: portal.example\n"
	filename := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(filename, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filename)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.OriginProxyOnly || !cfg.DBDisabled() || cfg.JWTKey != "" {
		t.Fatal("proxy-only configuration bootstrapped platform credentials")
	}

	srv, err := BootUnifiedServer(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Stop(ctx); err != nil {
			t.Error(err)
		}
	}()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}

	for _, test := range []struct {
		host   string
		path   string
		wanted int
	}{
		{"portal.example", "/api/v1/session?probe=1", http.StatusOK},
		{"unknown.example", "/api/v1/session", http.StatusNotFound},
		{"unknown.example", "/analytics", http.StatusNotFound},
	} {
		request, err := http.NewRequest(http.MethodGet, "http://"+test.host+test.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != test.wanted {
			t.Errorf("%s%s returned %d instead of %d", test.host, test.path, response.StatusCode, test.wanted)
		}
		if test.wanted == http.StatusOK && (string(body) != test.path || response.Header.Get("X-Forwarded-Scheme-Test") != "https") {
			t.Errorf("unexpected upstream request: %q, %s", body, response.Header.Get("X-Forwarded-Scheme-Test"))
		}
	}
}

func TestOriginProxyOnlyRejectsPlatformConfigurationAndWildcardRoutes(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "config.yaml")
	base := "origin_proxy_only: true\norigin_proxy_socket: /tmp/hula-test.sock\n" +
		"proxies:\n  - target: http://127.0.0.1:8080\n    by_path: /private\n"
	if err := os.WriteFile(filename, []byte(base+"jwt_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(filename); err == nil || !strings.Contains(err.Error(), "jwt_key") {
		t.Fatalf("unexpected platform configuration result: %v", err)
	}
	if err := os.WriteFile(filename, []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BootUnifiedServer(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "hostname") {
		t.Fatalf("unexpected hostless route result: %v", err)
	}
}
