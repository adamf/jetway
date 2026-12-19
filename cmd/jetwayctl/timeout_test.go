package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A node that takes a request and never answers used to hold a command
// for ever, and with it the script or the operator that ran it. A command
// now gives up after JETWAY_TIMEOUT, 30 seconds unless set.
func TestACommandGivesUpOnANodeThatDoesNotAnswer(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	t.Setenv("JETWAY_URL", srv.URL)
	t.Setenv("JETWAY_TIMEOUT", "300ms")
	for name, call := range map[string]func() error{
		"get":  func() error { var v any; return get("/api/stats", &v) },
		"post": func() error { var v any; return post("/api/inject", map[string]string{"raw": "x"}, &v) },
	} {
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- call() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: a node that never answered gave no error", name)
			}
			if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
				t.Errorf("%s: gave up after %s; the timeout is 300ms", name, d)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the command is still waiting after 5 seconds for a node that does not answer", name)
		}
	}
	if d := timeout(); d != 300*time.Millisecond {
		t.Errorf("JETWAY_TIMEOUT=300ms is read as %s", d)
	}
	t.Setenv("JETWAY_TIMEOUT", "")
	if d := timeout(); d != 30*time.Second {
		t.Errorf("with no JETWAY_TIMEOUT a command waits %s; it is 30 seconds", d)
	}
}
