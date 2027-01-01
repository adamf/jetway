package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/store"
)

// A request that changes the node is refused when a browser marks it as
// from another site. The default console is on loopback with no admin
// token, and a page of any site in a browser on that machine posted to
// it: a form with the type text/plain carries JSON, and 9 routes need no
// body. A program sends no Sec-Fetch-Site, and the console's own page
// is the same origin.
func TestARequestOfAnotherSiteDoesNotChangeTheNode(t *testing.T) {
	s := &Server{Store: store.NewMem(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	reached := 0
	for name, h := range map[string]http.Handler{
		// The rule alone, in front of a handler that counts.
		"the rule": crossSite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++; w.WriteHeader(http.StatusNoContent) })),
		// The rule in the server: a request from another site does not
		// reach a handler.
		"the server": s.Handler(),
	} {
		try := func(method, path, site string) int {
			req := httptest.NewRequest(method, path, strings.NewReader(`{"before":"2999-01-01T00:00:00Z"}`))
			req.Header.Set("Content-Type", "text/plain")
			if site != "" {
				req.Header.Set("Sec-Fetch-Site", site)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			return rr.Code
		}
		for _, path := range []string{"/api/admin/retire", "/api/pnr/ABC123/cancel", "/api/queue/item/1/work", "/ndc"} {
			if code := try(http.MethodPost, path, "cross-site"); code != http.StatusForbidden {
				t.Errorf("%s: POST %s from another site: %d, want 403", name, path, code)
			}
			if code := try(http.MethodDelete, path, "Cross-Site"); code != http.StatusForbidden {
				t.Errorf("%s: DELETE %s from another site: %d, want 403", name, path, code)
			}
		}
		// A read from another site is not refused: a page of another site
		// cannot read its answer.
		if code := try(http.MethodGet, "/healthz", "cross-site"); code == http.StatusForbidden {
			t.Errorf("%s: GET /healthz from another site was refused", name)
		}
	}
	if reached != 1 {
		t.Fatalf("the handler behind the rule was reached %d times by 8 requests of another site and 1 read, want 1", reached)
	}
	// A program, the console's own page and a page of the same site.
	h := crossSite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, site := range []string{"", "same-origin", "same-site", "none"} {
		req := httptest.NewRequest(http.MethodPost, "/api/book", nil)
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusNoContent {
			t.Errorf("a POST with Sec-Fetch-Site %q: %d, want the handler's 204", site, rr.Code)
		}
	}
}
