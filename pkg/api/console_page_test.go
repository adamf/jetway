package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// An embedder keeps its own page at the root and mounts the console under
// a prefix. The console must then work from there: its page is served at
// the prefix, and the requests the page makes land on the API under the
// same prefix.
func TestTheConsoleWorksUnderAPrefix(t *testing.T) {
	h, _ := testServer(t) // Console is off: the root is the embedder's
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("the embedder's own page")) }) //nolint:errcheck
	mux.HandleFunc("GET /switch/{$}", ConsolePage)
	mux.Handle("/switch/", http.StripPrefix("/switch", h))
	mux.Handle("/", h)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := get("/"); code != 200 || body != "the embedder's own page" {
		t.Fatalf("the root is the embedder's: %d %q", code, body)
	}
	code, page := get("/switch/")
	if code != 200 || !strings.Contains(page, "<title>Jetway") {
		t.Fatalf("the console's page at the prefix: %d, %d bytes", code, len(page))
	}
	// The page asks for api/status; under the prefix that is this path.
	if code, body := get("/switch/api/status"); code != 200 || !strings.Contains(body, `"designator":"1J"`) {
		t.Fatalf("the API under the prefix: %d %s", code, body)
	}
}

// The console's page reaches its API by relative paths only. A path that
// begins at the root would leave the prefix an embedder mounted it under
// and ask the embedder's own routes.
func TestTheConsolePageAsksOnlyRelativePaths(t *testing.T) {
	b, err := os.ReadFile("console.html")
	if err != nil {
		t.Fatal(err)
	}
	rooted := regexp.MustCompile("(fetch|EventSource)\\(\\s*[\"'`]/")
	if m := rooted.FindAll(b, -1); len(m) > 0 {
		t.Errorf("%d requests begin at the root: %s", len(m), m[0])
	}
	if n := len(regexp.MustCompile("(fetch|EventSource)\\(").FindAll(b, -1)); n < 10 {
		t.Errorf("found %d requests in the page; the check is not reading them", n)
	}
}
