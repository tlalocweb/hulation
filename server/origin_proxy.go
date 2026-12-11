package server

import (
	"fmt"
	"net/http"
	"path/filepath"

	"github.com/tlalocweb/hulation/config"
	"github.com/tlalocweb/hulation/pkg/server/unified"
)

func bootOriginProxy(cfg *config.Config) (*unified.Server, error) {
	if !filepath.IsAbs(cfg.OriginProxySocket) {
		return nil, fmt.Errorf("origin proxy requires an absolute socket path")
	}
	routes := compileProxyRoutes(cfg.Proxies, nil, true)
	if len(routes) == 0 || len(routes) != len(cfg.Proxies) {
		return nil, fmt.Errorf("origin proxy requires valid upstream routes")
	}
	for _, route := range routes {
		if route.byDomain == "" {
			return nil, fmt.Errorf("origin proxy routes require a hostname")
		}
	}

	srv, err := unified.NewServer(&unified.Config{OriginProxySocket: cfg.OriginProxySocket})
	if err != nil {
		return nil, err
	}
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !proxyDispatch(routes, nil, nil, nil, nil, w, r) {
			http.NotFound(w, r)
		}
	})
	srv.AttachHTTPMiddleware(func(http.Handler) http.Handler {
		return hstsMiddleware(cfg)(proxy)
	})
	return srv, nil
}
