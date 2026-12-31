package node

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/config"
)

// http.admin_token can name a variable of the environment. A variable
// that is not set is not an empty token: before v0.1.143 the node
// started with an API that had no guard, and logged no warning.
func TestAnAdminTokenFromAVariableThatIsNotSetStopsTheNode(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	build := func() (*Node, error) {
		cfg := config.Default()
		cfg.Identity = config.Identity{Designator: "BA", TTYAddress: "LHRKPBA", Name: "BA"}
		cfg.HTTP.Addr = "127.0.0.1:0"
		cfg.HTTP.AdminToken = "$JETWAY_TEST_ADMIN_TOKEN"
		cfg.Store = config.Store{Backend: "mem"}
		cfg.Spool.Enabled = false
		cfg.Demo.Carriers = false
		cfg.Ingress, cfg.Peers = nil, nil
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		return Build(context.Background(), cfg, log, Options{LocatorSecret: []byte("s")})
	}
	t.Setenv("JETWAY_TEST_ADMIN_TOKEN", "")
	if n, err := build(); err == nil || !strings.Contains(err.Error(), "JETWAY_TEST_ADMIN_TOKEN") {
		if n != nil {
			n.Close()
		}
		t.Fatalf("a node whose admin token names an empty variable: %v, want an error with the name", err)
	}
	t.Setenv("JETWAY_TEST_ADMIN_TOKEN", "the token")
	n, err := build()
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if n.API == nil || n.API.AdminToken != "the token" {
		t.Fatalf("the API has the token %q, want the value of the variable", n.API.AdminToken)
	}
}
