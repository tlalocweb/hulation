package unified

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOriginProxySocketLifecycle(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "origin-socket-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "proxy.sock")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	server, err := NewServer(&Config{OriginProxySocket: path})
	if err != nil {
		t.Fatal(err)
	}
	server.RegisterCustomHandler("/origin", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Host)
	})
	if err := server.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := server.StartHTTPRedirect(ctx, "127.0.0.1:0"); err == nil {
		t.Fatal("origin socket started a TCP redirect")
	}
	mode, err := os.Stat(path)
	if err != nil || mode.Mode().Perm() != 0660 {
		t.Fatalf("unexpected origin socket mode: %v, %v", mode, err)
	}
	if err := removeStoppedOriginSocket(path); err == nil {
		t.Fatal("origin startup removed an active socket")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://cloud.mitosu.io/origin", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || string(body) != "cloud.mitosu.io" {
		t.Fatalf("unexpected origin response: %d, %q, %v", res.StatusCode, body, err)
	}
	if err := server.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeStoppedOriginSocket(path); err == nil {
		t.Fatal("origin startup removed a regular file")
	}
}
