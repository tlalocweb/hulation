package server

// Top-level reverse-proxy routing for the unified server.
//
// Wires up the `proxies:` config (config.Proxy{Target, ByDomain, ByPath}).
// Distinct from per-server `backends:`, which manage + proxy to Docker
// containers AND rewrite the request path. These proxies forward to an
// arbitrary target URL and PRESERVE the path, so they can front a sidecar HTTP
// service whose request signatures cover the path — e.g. the hula-push-relay
// running on localhost behind hulation's TLS via `by_domain: relay.example.com`.

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/tlalocweb/hulation/config"
	"github.com/tlalocweb/hulation/log"
	"github.com/tlalocweb/hulation/pkg/server/unified"
	"golang.org/x/net/http2"
)

// proxyRoute is one `proxies:` entry compiled to a matcher + reverse proxy.
type proxyRoute struct {
	byDomain string // lowercased host to match; "" matches any host
	byPath   string // path prefix to match; "" matches any path
	grpc     bool   // claims this host's HTTP/2 application/grpc traffic
	handler  http.Handler
}

// isGRPCRequest reports whether this is gRPC over HTTP/2. Both halves
// matter: HTTP/1.1 cannot carry gRPC (it needs trailers), and an HTTP/2
// request that isn't application/grpc is ordinary web traffic that must
// keep following the normal host/path rules.
func isGRPCRequest(r *http.Request) bool {
	return r.ProtoMajor == 2 &&
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")
}

// grpcRouteFor finds the route that claimed this host's gRPC namespace,
// or nil. Host-scoped only by construction — compileProxyRoutes refuses
// a grpc route without by_domain.
func grpcRouteFor(routes []*proxyRoute, r *http.Request) *proxyRoute {
	for _, rt := range routes {
		if rt.grpc && rt.matchesHost(r) {
			return rt
		}
	}
	return nil
}

func (r *proxyRoute) matchesHost(req *http.Request) bool {
	if r.byDomain == "" {
		return true
	}
	// hostOnly (unified_cors.go) lowercases and strips an optional ":port",
	// handling bracketed IPv6 ("[::1]:8443" → "::1") — a naive LastIndex(":")
	// would truncate the address.
	return hostOnly(req.Host) == r.byDomain
}

func (r *proxyRoute) matchesPath(req *http.Request) bool {
	if r.byPath == "" {
		return true
	}
	prefix := strings.TrimSuffix(r.byPath, "/")
	p := req.URL.Path
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// normaliseByDomain validates a configured by_domain and returns the bare host
// to match against (lowercased, with any port + IPv6 brackets stripped, exactly
// as hostOnly derives it from the request Host). ok is false for anything that
// isn't a clean host: a URL/path/whitespace, a URL delimiter or userinfo
// ('?', '#', '@', …), an empty host, a scheme like "https:host", a host:port
// whose port is empty or non-numeric, or an unbracketed IPv6 literal (which must
// be written "[::1]"). An empty input is valid and yields ("", true) — the caller
// treats that as a path-only route.
func normaliseByDomain(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	if strings.ContainsRune(raw, '/') || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return "", false // URL/path separator or any whitespace (space, tab, newline…)
	}
	h := strings.ToLower(raw)
	// Bracketed IPv6: "[::1]" or "[::1]:8443".
	if strings.HasPrefix(h, "[") {
		end := strings.IndexByte(h, ']')
		if end < 0 {
			return "", false // unterminated bracket
		}
		host := h[1:end]
		rest := h[end+1:]
		if rest != "" && !(rest[0] == ':' && isNumericPort(rest[1:])) {
			return "", false // trailing junk or non-numeric port
		}
		if !validHostChars(host, true) {
			return "", false
		}
		return host, true
	}
	host := h
	switch strings.Count(h, ":") {
	case 0: // bare host / IPv4
	case 1: // host:port
		i := strings.IndexByte(h, ':')
		var port string
		host, port = h[:i], h[i+1:]
		if !isNumericPort(port) {
			return "", false
		}
	default: // unbracketed IPv6 literal — require "[...]"
		return "", false
	}
	if !validHostChars(host, false) {
		return "", false
	}
	return host, true
}

// validHostChars reports whether h is non-empty and contains only characters
// valid in a host: letters/digits/'-'/'.' for a DNS name or IPv4, or hex digits/
// ':'/'.' for the inside of a bracketed IPv6 literal. This rejects URL
// delimiters and the userinfo separator ('?', '#', '@', etc.) that would compile
// into a route that never matches a real Host header.
func validHostChars(h string, ipv6 bool) bool {
	if h == "" {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		ok := (c >= '0' && c <= '9') || c == '.'
		if ipv6 {
			ok = ok || (c >= 'a' && c <= 'f') || c == ':'
		} else {
			ok = ok || (c >= 'a' && c <= 'z') || c == '-'
		}
		if !ok {
			return false
		}
	}
	return true
}

func isNumericPort(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	return true
}

// grpcAwareTransport sends gRPC over h2c and everything else over the
// default transport.
//
// One transport per proxy so both pools are reused. The split is
// necessary because Go's default transport speaks HTTP/1.1 to an
// `http://` upstream — gRPC needs end-to-end HTTP/2 with trailers, so a
// gRPC request over the default transport fails at the upstream rather
// than being downgraded.
type grpcAwareTransport struct {
	h1  http.RoundTripper
	h2c http.RoundTripper
}

func newGRPCAwareTransport() http.RoundTripper {
	return &grpcAwareTransport{
		h1: http.DefaultTransport,
		h2c: &http2.Transport{
			// h2c: speak HTTP/2 over a plaintext connection. AllowHTTP
			// permits the http:// scheme; DialTLSContext then hands back
			// an ordinary TCP conn instead of doing a TLS handshake.
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
		},
	}
}

func (t *grpcAwareTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// h2c only for plaintext upstreams. The h2c transport's DialTLSContext
	// hands back a bare TCP conn, so pointing it at an https:// upstream
	// would skip the TLS handshake entirely. The default transport already
	// negotiates HTTP/2 over TLS via ALPN (ForceAttemptHTTP2), so https
	// gRPC upstreams work through it unchanged.
	if isGRPCRequest(r) && r.URL.Scheme == "http" {
		return t.h2c.RoundTrip(r)
	}
	return t.h1.RoundTrip(r)
}

// newPlainProxy builds a path-PRESERVING reverse proxy to target. Unlike the
// backend-container proxy it does NOT strip/rewrite the path, so a signed
// downstream (the hula-push-relay signs over method+path) verifies correctly.
// It forwards the original host + scheme via X-Forwarded-* so the upstream can
// honour its own public_base.
func newPlainProxy(target *url.URL) *httputil.ReverseProxy {
	return newProxy(target, extractPeerIP, false)
}

func newProxy(target *url.URL, clientIP func(*http.Request) string, trustedOrigin bool) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		// Streaming and trailers come for free: ReverseProxy flushes
		// immediately when the response has no Content-Length (which gRPC
		// never sets), and re-adds the `Te: trailers` request header it
		// would otherwise strip as hop-by-hop.
		Transport: newGRPCAwareTransport(),
		Director: func(req *http.Request) {
			origHost := req.Host
			scheme := "http"
			if trustedOrigin || req.TLS != nil {
				scheme = "https"
			}
			// Derive the client IP BEFORE rewriting the forwarding headers,
			// honouring an upstream X-Forwarded-For / CF-Connecting-IP so the
			// real client survives when hulation sits behind a front proxy/CDN.
			peerIP := clientIP(req)
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			// Path left intact. Set the forwarding headers authoritatively, following
			// the backend proxy's convention (backend/proxy.go) so a public client
			// can't spoof host/proto: X-Forwarded-Host/Proto come from the observed
			// request. X-Real-IP is the derived client IP; X-Forwarded-For is seeded
			// with it and httputil.ReverseProxy appends the immediate hop (RemoteAddr)
			// after this Director runs, so the upstream sees "client[, hop]" (real
			// client first). This proxy additionally honours CF-Connecting-IP (via
			// extractPeerIP) and strips the RFC 7239 Forwarded header, neither of which
			// the backend proxy does — so the two are similar, not identical.
			req.Header.Set("X-Forwarded-Host", origHost)
			req.Header.Set("X-Forwarded-Proto", scheme)
			req.Header.Set("X-Forwarded-For", peerIP)
			req.Header.Set("X-Real-IP", peerIP)
			// We express forwarding via X-Forwarded-*; strip the RFC 7239
			// `Forwarded` header so a client can't smuggle a conflicting
			// for/host/proto through an upstream that prefers it.
			req.Header.Del("Forwarded")
			if trustedOrigin {
				req.Header.Del("CF-Connecting-IP")
			}
			// The relay routes by path and ignores Host; send the upstream's
			// own host so a vhosted target resolves correctly.
			req.Host = target.Host
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// r.URL.Host is the rewritten upstream target; X-Forwarded-Host is
			// the original client-facing host. Label both so the line isn't read
			// as "host → target".
			log.Warnf("proxy: upstream error: target=%q path=%q client_host=%q err=%v",
				r.URL.Host, r.URL.Path, r.Header.Get("X-Forwarded-Host"), err)
			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}
}

// registerProxies wires the reverse-proxy layer into the unified server:
//   - top-level `proxies:` entries (path-preserving reverse proxies), and
//   - per-vhost `proxy_only` servers (a whole Host forwarded to its upstream).
//
// Both are dispatched by ONE middleware (proxyDispatch) so there's a single
// coherent "host is a proxy, skip hula's handlers" path. No-op when neither is
// configured. Attached (in unified_boot.go) AFTER the backend/static layers and
// BEFORE CORS/HSTS, so a proxy host intercepts before hula's serving handlers
// while CORS + HSTS stay outermost and decorate the proxied response.
func registerProxies(srv *unified.Server, cfg *config.Config) {
	if srv == nil || cfg == nil {
		return
	}
	trustedOrigin := cfg.OriginProxySocket != ""
	routes := compileProxyRoutes(cfg.Proxies, cfg.GetCloudflareIPs(), trustedOrigin)
	proxyOnly := compileProxyOnlyHosts(cfg.Servers)
	if len(routes) == 0 && len(proxyOnly) == 0 {
		return
	}

	// blockCheck is hula's cross-cutting bad-actor gate for proxy_only hosts.
	// The unified listener scores connection-level incidents at Accept (TLS
	// errors, TCP probes) for every host, but has no HTTP-level bad-actor
	// middleware — so we invoke the store's per-request CheckAndBlock inline
	// here, before forwarding, exactly as the legacy h2handler path did. A
	// blocked/rate-limited/flagged actor is stopped short of the upstream.
	blockCheck := badactorBlockCheck

	// recordStats records a server-side pageview for a proxy_only navigation
	// (PR-3). Only wired when there are proxy_only hosts — the seam only fires
	// for them. It runs off the reverse-proxy hot path (cheap inline filter,
	// then a non-blocking enqueue to a bounded async pipeline) and has no side
	// effect on the forwarded response. nil in tests / when no proxy_only host
	// exists. See unified_proxy_stats.go.
	var recordStats func(*http.Request)
	if len(proxyOnly) > 0 {
		recordStats = newProxyStatsRecorder()
	}

	srv.AttachHTTPMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if proxyDispatch(routes, proxyOnly, blockCheck, recordStats, srv.HasRoute, w, r) {
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	log.Infof("Registered reverse-proxy layer on unified server: %d top-level route(s), %d proxy_only hostname(s) (incl. aliases)", len(routes), len(proxyOnly))
}

// compileProxyRoutes validates and compiles `proxies:` config entries into
// matchers, logging and skipping any that are malformed. Split out from
// registerProxies so the validation is unit-testable without a live server.
func compileProxyRoutes(proxies []*config.Proxy, edgeRanges *config.CloudflareIPRanges, trustedOrigin bool) []*proxyRoute {
	peerIP := func(req *http.Request) string {
		return privateProxyIP(req, edgeRanges, trustedOrigin)
	}
	var routes []*proxyRoute
	// by_domain → target of the grpc route that claimed it, for duplicate
	// detection below.
	grpcDomains := map[string]string{}
	for _, p := range proxies {
		if p == nil {
			continue
		}
		targetRaw := strings.TrimSpace(p.Target)
		if targetRaw == "" {
			continue
		}
		rawDomain := strings.TrimSpace(p.ByDomain)
		path := strings.TrimSpace(p.ByPath)
		// Validate + normalise by_domain to a bare host (lowercased, port and
		// IPv6 brackets stripped) the same way matchesHost sees the request Host.
		// Rejects URLs/paths, a scheme like "https:host", an empty or non-numeric
		// port, and unbracketed IPv6 — each of which would otherwise truncate into
		// a bogus host that silently never matches (or, when it empties out, fails
		// open into a match-any route).
		domain, ok := normaliseByDomain(rawDomain)
		if !ok {
			log.Errorf("proxy: by_domain %q is not a valid host (use a bare host, host:port, or bracketed IPv6 like [::1]:8443); skipping target %q", rawDomain, targetRaw)
			continue
		}
		if domain == "" && path == "" {
			log.Warnf("proxy: target %q has neither by_domain nor by_path; skipping", targetRaw)
			continue
		}
		// A grpc route claims every application/grpc request on its host,
		// so it must name one. Without by_domain it would swallow gRPC for
		// every host hula serves — never the intent, and silent if allowed.
		if p.GRPC && domain == "" {
			log.Errorf("proxy: grpc: true requires by_domain (it claims the whole gRPC namespace of one host); skipping target %q", targetRaw)
			continue
		}
		// by_path is ignored on a grpc route — the claim is host-wide by
		// design (gRPC paths are /<proto.package>.<Service>/<Method>). Accepting
		// it silently would read as a path-scoped claim that isn't one.
		if p.GRPC && path != "" {
			log.Errorf("proxy: grpc: true does not support by_path (the gRPC claim is host-wide); skipping target %q", targetRaw)
			continue
		}
		// Only the first grpc route for a host is reachable, so a second one
		// is dead config. Say so rather than silently ignoring it.
		if p.GRPC {
			if prev, dup := grpcDomains[domain]; dup {
				log.Errorf("proxy: duplicate grpc: true route for by_domain %q (already claimed by %q); skipping target %q", domain, prev, targetRaw)
				continue
			}
			grpcDomains[domain] = targetRaw
		}
		if path != "" && !strings.HasPrefix(path, "/") {
			log.Errorf("proxy: by_path %q must start with '/'; skipping target %q", path, targetRaw)
			continue
		}
		target, err := url.Parse(targetRaw)
		if err != nil {
			log.Errorf("proxy: invalid target %q: %v", targetRaw, err)
			continue
		}
		if target.Scheme == "unix" {
			if p.GRPC || !strings.HasPrefix(targetRaw, "unix:///") ||
				target.Host != "" || target.User != nil || target.Path == "/" ||
				!filepath.IsAbs(target.Path) || filepath.Clean(target.Path) != target.Path ||
				strings.IndexByte(target.Path, 0) >= 0 || target.RawPath != "" ||
				target.RawQuery != "" || target.ForceQuery || strings.Contains(targetRaw, "#") {
				log.Errorf("proxy: invalid HTTP Unix socket target %q; skipping", targetRaw)
				continue
			}
			socket := target.Path
			proxy := newProxy(&url.URL{Scheme: "http", Host: "localhost"}, peerIP, trustedOrigin)
			transport := http.DefaultTransport.(*http.Transport).Clone()
			transport.Proxy = nil
			transport.ForceAttemptHTTP2 = false
			dialer := &net.Dialer{Timeout: 30 * time.Second}
			transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			}
			proxy.Transport = transport
			routes = append(routes, &proxyRoute{
				byDomain: domain,
				byPath:   path,
				handler:  proxy,
			})
			log.Infof("Proxy route: by_domain=%q by_path=%q via Unix socket %q", domain, path, socket)
			continue
		}

		if target.Scheme != "http" && target.Scheme != "https" {
			log.Errorf("proxy: target %q must use http://, https://, or unix:/// (got scheme %q); skipping", targetRaw, target.Scheme)
			continue
		}
		if target.Host == "" {
			log.Errorf("proxy: target %q is missing a host (need scheme://host[:port]); skipping", targetRaw)
			continue
		}
		// httputil.ReverseProxy never turns target userinfo into an Authorization
		// header — credentials would be silently dropped, so a config with them
		// looks like it should work but won't. Reject rather than mislead.
		if target.User != nil {
			log.Errorf("proxy: target %q must not contain credentials (userinfo is silently ignored by the proxy); skipping", targetRaw)
			continue
		}
		// The request path is always preserved, so a path/query/fragment on the
		// target would be silently ignored — reject it rather than mislead.
		if (target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" {
			log.Errorf("proxy: target %q must be scheme://host[:port] with no path/query/fragment (the request path is forwarded as-is); skipping", targetRaw)
			continue
		}
		proxy := newPlainProxy(target)
		if trustedOrigin {
			proxy = newProxy(target, peerIP, true)
		}
		routes = append(routes, &proxyRoute{
			byDomain: domain,
			byPath:   path,
			grpc:     p.GRPC,
			handler:  proxy,
		})
		// Redacted() is defensive (userinfo is rejected above) — keeps any future
		// credential-bearing string from reaching the log.
		log.Infof("Proxy route: by_domain=%q by_path=%q grpc=%v → %s (path preserved)", domain, path, p.GRPC, target.Redacted())
	}
	return routes
}

func privateProxyIP(req *http.Request, edgeRanges *config.CloudflareIPRanges, trustedOrigin bool) string {
	if trustedOrigin || (edgeRanges != nil && edgeRanges.ContainsString(req.RemoteAddr)) {
		if ip := singleProxyIP(req, "CF-Connecting-IP"); ip != nil {
			return ip.String()
		}
	}
	if trustedOrigin {
		if ip := singleProxyIP(req, "X-Real-IP"); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err == nil {
		return host
	}
	return req.RemoteAddr
}

func singleProxyIP(req *http.Request, header string) net.IP {
	values := req.Header.Values(header)
	if len(values) != 1 {
		return nil
	}
	return net.ParseIP(values[0])
}

// proxyDispatch routes r to a matching proxy and reports whether it handled the
// request. Order-independent precedence:
//  0. proxy_only vhosts (config.Server.ProxyOnly) win first and unconditionally.
//     A single O(1) map lookup on the port-stripped, lowercased Host decides it,
//     done as the very first step so a proxy_only host NEVER reaches any of
//     hula's serving handlers (/api, /v/*, /analytics, /hulastatus, gRPC, static
//     roots, backends) or its own by_domain/by_path steps below. This is the
//     Servers[] equivalent of a top-level by_domain proxy — folded in here so
//     there is ONE coherent "host is a proxy, skip hula's handlers" path.
//  1. by_domain routes are checked next — a dedicated host is unambiguous, so
//     a matching by_domain proxy always wins regardless of config order. A
//     dedicated host fully owns itself, so service-path reservations don't apply.
//  2. A by_path route shares hula's host, so it must never shadow hula's own
//     routes: it defers both to a route the core dispatcher claims (hasRoute)
//     and to the reserved service prefixes (/api/*, /v/*, /scripts/*, /analytics,
//     /hulastatus, …) via staticPassthrough — covering present and future REST
//     endpoints the same way the static layer does.
//
// blockCheck is hula's cross-cutting bad-actor gate: it runs FIRST for a
// proxy_only host (before the upstream is contacted) so a blocked / rate-limited
// / flagged actor is stopped short of the upstream. It is nil in tests and when
// bad-actor detection is disabled. The unified listener has no HTTP-level
// bad-actor middleware (only connection-level incident scoring at Accept, which
// already runs for every host); invoking blockCheck inline here is what keeps
// proxy_only hosts under bad-actor enforcement — see registerProxies.
//
// recordStats records a server-side pageview for a proxy_only navigation (PR-3),
// invoked at the seam just before the upstream is contacted. It reads the
// pristine request only, never writes to w, and enqueues off the hot path
// (bounded async pipeline). nil in tests and when no proxy_only host exists.
func proxyDispatch(
	routes []*proxyRoute,
	proxyOnly map[string]http.Handler,
	blockCheck func(*http.Request) bool,
	recordStats func(*http.Request),
	hasRoute func(*http.Request) bool,
	w http.ResponseWriter,
	r *http.Request,
) bool {
	// 0. proxy_only vhosts fully own their host — O(1) lookup, checked first.
	if len(proxyOnly) > 0 {
		if h, ok := proxyOnly[hostOnly(r.Host)]; ok {
			// Bad-actor enforcement runs BEFORE the upstream is contacted.
			// Silent abort mirrors the legacy h2handler bad-actor path.
			if blockCheck != nil && blockCheck(r) {
				panic(http.ErrAbortHandler)
			}
			// PR-3: record a server-side pageview for this proxied navigation
			// HERE, just before forwarding, from the pristine request. Cheap
			// inline page-nav filter + a non-blocking enqueue to a bounded
			// async pipeline; NO side effect on the response (never touches w).
			// See unified_proxy_stats.go.
			if recordStats != nil {
				recordStats(r)
			}
			h.ServeHTTP(w, r)
			return true
		}
	}
	// 0.5 gRPC, if a route claimed this host's gRPC namespace. Ahead of
	// path matching on purpose: gRPC method paths are
	// /<proto.package>.<Service>/<Method>, so matching them by prefix
	// would need an entry per service. Non-gRPC traffic on the same host
	// falls through to the normal rules below, which is what lets one
	// host serve a web UI and a gRPC API from different upstreams.
	if isGRPCRequest(r) {
		if rt := grpcRouteFor(routes, r); rt != nil {
			if blockCheck != nil && blockCheck(r) {
				panic(http.ErrAbortHandler)
			}
			rt.handler.ServeHTTP(w, r)
			return true
		}
	}
	// 1. Host-scoped (by_domain) routes win first.
	if rt := longestMatch(routes, r, true); rt != nil {
		rt.handler.ServeHTTP(w, r)
		return true
	}
	// 2. A path-only proxy must defer to hula's own routes — those the core
	//    dispatcher claims and the reserved service prefixes — so it can't shadow
	//    a (present or future) REST/admin endpoint.
	if (hasRoute != nil && hasRoute(r)) || staticPassthrough(r.URL.Path) {
		return false
	}
	// 3. Path-only (by_path) routes.
	if rt := longestMatch(routes, r, false); rt != nil {
		rt.handler.ServeHTTP(w, r)
		return true
	}
	return false
}

// longestMatch returns the matching route with the most specific (longest) path
// prefix, so overlapping prefixes (e.g. /relay vs /relay/v1) resolve
// deterministically regardless of config order. hostScoped selects between
// by_domain routes (true) and path-only routes (false).
func longestMatch(routes []*proxyRoute, r *http.Request, hostScoped bool) *proxyRoute {
	var best *proxyRoute
	bestLen := -1
	for _, rt := range routes {
		// A grpc route serves ONLY gRPC (claimed earlier, in proxyDispatch).
		// Without this it would also win ordinary host matching and hijack
		// the host's web traffic — declaring a gRPC API would silently take
		// the UI with it.
		if rt.grpc {
			continue
		}
		if hostScoped != (rt.byDomain != "") {
			continue
		}
		if rt.byDomain != "" && !rt.matchesHost(r) {
			continue
		}
		if !rt.matchesPath(r) {
			continue
		}
		if l := len(strings.TrimSuffix(rt.byPath, "/")); l > bestLen {
			best, bestLen = rt, l
		}
	}
	return best
}
