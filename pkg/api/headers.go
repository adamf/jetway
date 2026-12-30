package api

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
)

// The headers of each answer. They are the second wall behind the pages'
// own care with data: a browser that is given markup where it expected
// data runs no script from it.

// AnswerPolicy is the Content-Security-Policy of each answer that is not
// a page: JSON, XML, text, a stream. A browser that shows such an answer
// as a document runs nothing from it, loads nothing for it, and lets no
// page frame it. With sandbox the document has no origin, and so not the
// storage of the site. A page that asks for the answer with fetch or as
// a stream of events gets it as before: the policy is for the document
// that a browser makes of an answer, and fetch makes none.
const AnswerPolicy = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; sandbox"

// PagePolicy is the Content-Security-Policy of a page whose script and
// style elements have the nonce. The browser runs a script element that
// has the nonce and no other script: no script in an attribute, no
// javascript: address, no script of another site. The page asks its own
// site only, and nothing frames it. A style attribute is allowed: it
// runs no script. An older browser that does not know style-src-elem
// reads style-src.
func PagePolicy(nonce string) string {
	return "default-src 'self'; script-src 'nonce-" + nonce + "'; style-src 'self' 'unsafe-inline'; style-src-elem 'nonce-" + nonce +
		"'; style-src-attr 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
}

// Secure gives each answer the headers that it has when its handler sets
// no other: the browser does not guess a type, the address of a page goes
// to no other site, and the policy is AnswerPolicy. The console's page
// sets its own policy over this one. Server.Handler has Secure already;
// it is here for an embedder's other servers.
func Secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", AnswerPolicy)
		next.ServeHTTP(w, r)
	})
}

// newNonce is a random value for 1 answer.
func newNonce() string {
	var b [18]byte
	rand.Read(b[:]) //nolint:errcheck
	return base64.RawStdEncoding.EncodeToString(b[:])
}

var nonceRe = regexp.MustCompile(`script-src[^;]*'nonce-([A-Za-z0-9+/_=-]+)'`)

// PageNonce gives the nonce of a page from the headers that the page was
// served with, or "". An embedder that adds a script to the console's
// page gives the script element this nonce, or the browser does not run
// it.
func PageNonce(h http.Header) string {
	if m := nonceRe.FindStringSubmatch(h.Get("Content-Security-Policy")); m != nil {
		return m[1]
	}
	return ""
}

// writePage sends a page of the server's own text with the page's
// headers and a new nonce on each script and style element.
func writePage(w http.ResponseWriter, page string) {
	nonce := newNonce()
	page = strings.ReplaceAll(page, "<script>", `<script nonce="`+nonce+`">`)
	page = strings.ReplaceAll(page, "<style>", `<style nonce="`+nonce+`">`)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", PagePolicy(nonce))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	w.Write([]byte(page)) //nolint:errcheck
}
