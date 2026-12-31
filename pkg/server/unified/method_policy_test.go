package unified

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGatewayKeepsExplicitRequestMethod(t *testing.T) {
	s, err := NewServer(&Config{OriginProxySocket: "/unused-review.sock"})
	if err != nil {
		t.Fatal(err)
	}
	mux := s.gatewayMux
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		method := method
		if err := mux.HandlePath(method, "/method-check", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
			w.Header().Set("Observed-Method", r.Method)
			w.Header().Set("Selected-Route", method)
			w.WriteHeader(http.StatusNoContent)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run("override_"+target, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/method-check", strings.NewReader("value=test"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-HTTP-Method-Override", target)
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != http.StatusNoContent || res.Header().Get("Selected-Route") != http.MethodPost || res.Header().Get("Observed-Method") != http.MethodPost {
				t.Fatalf("POST routed as another method: status=%d, selected=%q, observed=%q", res.Code, res.Header().Get("Selected-Route"), res.Header().Get("Observed-Method"))
			}
		})
		t.Run("explicit_"+target, func(t *testing.T) {
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, httptest.NewRequest(target, "/method-check", nil))
			if res.Code != http.StatusNoContent || res.Header().Get("Selected-Route") != target {
				t.Fatalf("explicit %s failed: %d", target, res.Code)
			}
		})
	}
	t.Run("override_cannot_reach_delete_only_route", func(t *testing.T) {
		called := false
		if err := mux.HandlePath(http.MethodDelete, "/delete-only", func(w http.ResponseWriter, r *http.Request, _ map[string]string) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/delete-only", strings.NewReader("value=test"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-HTTP-Method-Override", http.MethodDelete)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if called || res.Code != http.StatusNotImplemented {
			t.Fatalf("POST reached DELETE-only route: called=%v, status=%d", called, res.Code)
		}
	})
}
