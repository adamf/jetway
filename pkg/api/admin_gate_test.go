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

// With an admin token set, anything that changes the system or reads its
// records needs the bearer; status and health stay open. Without one the
// console is as open as it always was.
func TestAdminTokenGuardsRecordsAndChanges(t *testing.T) {
	s := &Server{Store: store.NewMem(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), AdminToken: "s3cret"}
	h := s.Handler()
	try := func(method, path, bearer string) int {
		req := httptest.NewRequest(method, path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	// Health stays open (status and flights too, but they need a gateway
	// this bare server does not carry; guarded() is what decides).
	if code := try(http.MethodGet, "/healthz", ""); code != http.StatusOK {
		t.Errorf("GET /healthz should stay open, got %d", code)
	}
	// Each read of the API needs the token, but for the reads that the
	// node's list names for a public board. Until v0.1.146 the status,
	// the flights, the availability, the stream, the insights, the
	// operations desk and the departure control were open with a token
	// set.
	public := &Server{AdminToken: "s3cret", OpenReads: []string{"/api/status", "/api/dcs/", "/api/admin/", "/metrics", ""}}
	for _, p := range []string{"/api/status", "/api/flights", "/api/availability", "/api/stream", "/api/insights", "/api/ops", "/api/dcs/flights", "/api/dcs/flight/BA0117/16DEC", "/api/journeys?x=1"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		if !s.guarded(req) {
			t.Errorf("GET %s needs the token on a node with no list of open reads", p)
		}
		open := p == "/api/status" || strings.HasPrefix(p, "/api/dcs/")
		if public.guarded(req) == open {
			t.Errorf("GET %s on a node whose list has /api/status and /api/dcs/: guarded %v, want %v", p, !open, !open)
		}
	}
	for _, p := range []string{"/api/admin/export", "/api/pnrs"} {
		if !public.guarded(httptest.NewRequest(http.MethodGet, p, nil)) {
			t.Errorf("GET %s is open on a node whose list names /api/admin/", p)
		}
	}
	if !public.guarded(httptest.NewRequest(http.MethodPost, "/api/status", nil)) {
		t.Error("a POST to a path of the list of open reads needs the token")
	}
	guardedReads := []string{"/api/pnrs", "/api/pnr/ABC123", "/api/messages", "/api/message/x", "/api/admin/export", "/api/queues"}
	for _, p := range guardedReads {
		if code := try(http.MethodGet, p, ""); code != http.StatusUnauthorized {
			t.Errorf("GET %s without the token: %d, want 401", p, code)
		}
		if code := try(http.MethodGet, p, "wrong"); code != http.StatusUnauthorized {
			t.Errorf("GET %s with a wrong token: %d, want 401", p, code)
		}
		if code := try(http.MethodGet, p, "s3cret"); code == http.StatusUnauthorized {
			t.Errorf("GET %s with the token was refused", p)
		}
	}
	for _, p := range []string{"/api/book", "/api/pnr/ABC123/cancel", "/api/admin/retire", "/ndc", "/api/dcs/flight/BA1/06SEP/close"} {
		if code := try(http.MethodPost, p, ""); code != http.StatusUnauthorized {
			t.Errorf("POST %s without the token: %d, want 401", p, code)
		}
	}

	openServer := &Server{Store: store.NewMem(), Log: s.Log}
	oh := openServer.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/pnrs", nil)
	rr := httptest.NewRecorder()
	oh.ServeHTTP(rr, req)
	if rr.Code == http.StatusUnauthorized {
		t.Error("with no admin token configured the console must stay open")
	}
}

// A caller's limit is a page size: it cannot size an allocation.
func TestLimitParamIsClamped(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/queue/all?limit=100000000", nil)
	if n := intParam(req, "limit", 100); n != 10000 {
		t.Fatalf("limit=1e8 became %d, want the 10000 cap", n)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/queue/all?limit=-5", nil)
	if n := intParam(req, "limit", 100); n != 100 {
		t.Fatalf("a negative limit became %d, want the default", n)
	}
}
