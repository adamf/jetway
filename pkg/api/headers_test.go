package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/pageguard"
	"github.com/adamf/jetway/pkg/store"
)

// The console's page writes no HTML from a value of the node's data, and
// has no script in an attribute. The console shows names, remarks,
// service requests and the text of messages, which a person who books or
// a system that sends a message can write. The page puts each into the
// document as text, and it has no escape function: the guard takes none
// on trust.
func TestTheConsoleWritesNoHTMLFromData(t *testing.T) {
	b, err := os.ReadFile("console.html")
	if err != nil {
		t.Fatal(err)
	}
	if f := pageguard.CheckPage(string(b), pageguard.Options{}); len(f) > 0 {
		t.Errorf("the console can make markup from data in %d places:%s", len(f), pageguard.Describe(f))
	}
	if n := strings.Count(string(b), "textContent"); n < 20 {
		t.Errorf("the page sets textContent %d times: the check is not reading it", n)
	}
	// A value in innerHTML, as a person could write it next, is found.
	bad := strings.Replace(string(b), "</script>", "\nfunction show(p){ $(\"#detail\").innerHTML = \"<b>\" + p.passengers[0].surname + \"</b>\"; }\n</script>", 1)
	if f := pageguard.CheckPage(bad, pageguard.Options{}); len(f) != 1 || !strings.Contains(f[0].Near, "surname") {
		t.Errorf("the guard does not find a surname in innerHTML: %v", f)
	}
}

var pageTag = regexp.MustCompile(`<(script|style)\b([^>]*)>`)

// Each answer of the server has the 3 headers. An answer that is not a
// page has the policy that runs nothing. The console's page has a policy
// with a new nonce, each of its 2 elements with script or style has the
// nonce, and the policy lets no other script run.
func TestEachAnswerHasItsHeaders(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: "1J", TTYAddress: "LONRM1J", Name: "test"}, st, gateway.NewBus(16), log, []byte("api-test"))
	srv := &Server{Gateway: gw, Store: st, Bus: gw.Bus, Log: log, Console: true, Metrics: true,
		// An embedder's route has the headers too.
		Extend: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /world.json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }) //nolint:errcheck
		}}
	h := srv.Handler()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	for _, p := range []string{"/api/status", "/api/flights", "/api/pnrs", "/api/queues", "/healthz", "/metrics", "/world.json", "/api/pnr/NOSUCH", "/no/such/route"} {
		rec := do("GET", p, "")
		for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Content-Security-Policy": AnswerPolicy} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("GET %s (%d) has %s %q, want %q", p, rec.Code, k, got, want)
			}
		}
	}
	// A refusal that names what was sent has it as text: the bytes of
	// the JSON have no angle bracket.
	rec := do("POST", "/api/book", `{"passengers":[{"surname":"<img src=x onerror=a()>","given":"A"}],"segments":[{"carrier":"BA","flight_num":"1","class":"Y","date":"01JAN","board":"LHR","off":"JFK"}]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "\\"+"u003c") || strings.ContainsAny(rec.Body.String(), "<>") {
		t.Errorf("the refusal of a name with markup: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != AnswerPolicy || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("the refusal has the policy %q and the type %q", got, rec.Header().Get("Content-Type"))
	}

	// An answer that a browser shows as a document loads nothing and has
	// no origin.
	if !strings.HasPrefix(AnswerPolicy, "default-src 'none';") || !strings.HasSuffix(AnswerPolicy, "; sandbox") {
		t.Errorf("the policy of an answer that is not a page is %q", AnswerPolicy)
	}

	nonces := map[string]bool{}
	for i := 0; i < 2; i++ {
		rec := do("GET", "/", "")
		page := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(page, "<title>Jetway") {
			t.Fatalf("the console's page: %d", rec.Code)
		}
		nonce := PageNonce(rec.Header())
		if len(nonce) < 16 {
			t.Fatalf("the page's policy names no nonce: %q", rec.Header().Get("Content-Security-Policy"))
		}
		nonces[nonce] = true
		csp := rec.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'nonce-" + nonce + "';", "object-src 'none'", "base-uri 'none'", "frame-ancestors 'none'", "connect-src 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("the page's policy lacks %s: %q", want, csp)
			}
		}
		if strings.Contains(strings.SplitN(strings.SplitN(csp, "script-src", 2)[1], ";", 2)[0], "unsafe") {
			t.Errorf("the policy for scripts allows more than the nonce: %q", csp)
		}
		tags := pageTag.FindAllStringSubmatch(page, -1)
		if len(tags) != 2 {
			t.Errorf("the page has %d script and style elements, want 1 of each", len(tags))
		}
		for _, tag := range tags {
			if !strings.Contains(tag[2], `nonce="`+nonce+`"`) {
				t.Errorf("a %s element has not the nonce of the answer: %s", tag[1], tag[0])
			}
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("the page lacks nosniff or the referrer policy: %v", rec.Header())
		}
	}
	if len(nonces) != 2 {
		t.Error("2 answers of the page have the same nonce")
	}
	if got := PageNonce(http.Header{}); got != "" {
		t.Errorf("an answer with no policy has the nonce %q", got)
	}
}
