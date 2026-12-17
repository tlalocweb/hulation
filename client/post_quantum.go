package client

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tlalocweb/hulation/pkg/team/pki"
)

// NewPostQuantumClient pins the serving CA and requires hybrid TLS for both
// HTTP and gRPC requests to the configured HTTPS origin.
func NewPostQuantumClient(endpoint, token string, caPEM []byte) (*Client, error) {
	origin, err := url.Parse(endpoint)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		origin.ForceQuery || origin.RawQuery != "" || origin.Fragment != "" {
		return nil, fmt.Errorf("post-quantum TLS requires an HTTPS endpoint without credentials, query, or fragment")
	}
	roots, err := pki.PostQuantumRoots(caPEM)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		CurvePreferences:       []tls.CurveID{tls.X25519MLKEM768},
		ServerName:             origin.Hostname(),
		RootCAs:                roots,
		SessionTicketsDisabled: true,
		VerifyConnection:       pki.VerifyPostQuantumPeer,
	}
	result := NewClient(endpoint, token)
	result.managedTLS = config
	result.httpClient = &http.Client{Transport: &managedHTTPTransport{
		authority: origin.Host,
		Transport: &http.Transport{
			TLSClientConfig:     config.Clone(),
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
	}}
	return result, nil
}

type managedHTTPTransport struct {
	authority string
	*http.Transport
}

func (t *managedHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" || !strings.EqualFold(request.URL.Host, t.authority) {
		return nil, fmt.Errorf("post-quantum TLS request must stay on the configured HTTPS origin")
	}
	return t.Transport.RoundTrip(request)
}
