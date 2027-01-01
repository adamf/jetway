package egress

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/adamf/jetway/pkg/config"
)

// The HTTPS egress posts to the address of the configuration and follows
// no redirect. Until v0.1.146 a partner that answered 307 had the
// message posted again at the address that it gave, and with 302 had
// that address read: a partner pointed the node's own POST at the
// node's console on loopback, or at a service of the private network.
func TestTheHTTPSEgressFollowsNoRedirect(t *testing.T) {
	var inside atomic.Int64
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inside.Add(1)
		http.Error(w, "INTERNAL-ONLY-TEXT", http.StatusForbidden)
	}))
	defer internal.Close()
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		partner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, internal.URL+"/api/pnr/ABC123/cancel", status)
		}))
		h, err := NewHTTPSPost(config.Egress{Type: "https_post", URL: partner.URL})
		if err != nil {
			t.Fatal(err)
		}
		err = h.Send(context.Background(), []byte("QU LHRRMBA\n.FRARMLH 010000\nHELLO\n"))
		partner.Close()
		if err == nil || errors.Is(err, ErrRejected) {
			t.Errorf("a partner that answers %d: the send gave %v, want a failure of the link", status, err)
		}
		if inside.Load() != 0 {
			t.Fatalf("a partner that answers %d: the node made %d requests at the address of the redirect, want 0", status, inside.Load())
		}
	}
}
