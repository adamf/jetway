package node

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/ingress"
	"github.com/adamf/jetway/pkg/pnl"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/typeb"
)

// A fault in the handling of 1 message does not end the node. Each link
// is read on a goroutine of its own, and a panic there that nothing
// recovers ends the process for each partner. Before v0.1.143 1 name
// list of 86 bytes did that. With the spool, which is on by default, the
// list was acknowledged first, and the drain met it again at each start.
//
// The test puts a fault in the place of the departure control. With no
// spool the handler gives the fault back as an error, and the link of
// the message closes. With the spool the drain sets the message aside in
// the directory poison, and handles the message that came after it.
func TestAPanicInTheHandlingOfAMessageDoesNotEndTheNode(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	build := func(spoolDir string) *Node {
		cfg := config.Default()
		cfg.Identity = config.Identity{Designator: "BA", TTYAddress: "LHRKPBA", Name: "BA"}
		cfg.HTTP.Addr = "127.0.0.1:0"
		cfg.Store = config.Store{Backend: "mem"}
		cfg.Spool.Enabled = spoolDir != ""
		cfg.Spool.Dir = spoolDir
		cfg.Demo.Carriers = false
		cfg.Ingress = []config.Ingress{{Name: "links", Type: "tcp", Addr: "127.0.0.1:0", Identify: config.Identify{Peer: "SW"}}}
		cfg.Peers = []config.Peer{{Name: "SW", Format: "typeb", TTYAddress: "SWIRM1S", Egress: config.Egress{Type: "tcp_accept"}}}
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		n, err := Build(ctx, cfg, log, Options{LocatorSecret: []byte("s"), SkipConsole: true})
		if err != nil {
			t.Fatal(err)
		}
		n.Gateway.Ground = gateway.GroundFuncs{OnNameList: func(context.Context, *pnl.Message, typeb.Address) error {
			panic("a fault in the departure control")
		}}
		return n
	}
	list := []byte("QU LHRKPBA\n.HDQRMZZ 010000\nPNL\nBA0117/16DEC LHR PART1\n-JFK001Y\n1SMITH/JOHN\nENDPNL\n")
	other := []byte("QU LHRKPBA\n.HDQRMZZ 010001\nHELLO\n")

	// With no spool.
	n := build("")
	_, err := n.Handler()(ctx, ingress.Message{Peer: "SW", Transport: "links", Raw: list})
	if !errors.Is(err, ErrPanicked) {
		t.Fatalf("the handler of a node with no spool gave %v, want ErrPanicked", err)
	}
	if _, err := n.Handler()(ctx, ingress.Message{Peer: "SW", Transport: "links", Raw: other}); err != nil {
		t.Fatalf("the message after the fault: %v", err)
	}
	n.Close()

	// With the spool.
	dir := t.TempDir()
	n = build(dir)
	defer n.Close()
	first, err := n.Handler()(ctx, ingress.Message{Peer: "SW", Transport: "links", Raw: list})
	if err != nil || first.ID == "" {
		t.Fatalf("the spool did not take the list: %v", err)
	}
	if _, err := n.Handler()(ctx, ingress.Message{Peer: "SW", Transport: "links", Raw: other}); err != nil {
		t.Fatal(err)
	}
	if d, _ := n.Spool.Depth(); d != 2 {
		t.Fatalf("the spool has %d messages, want 2", d)
	}
	dctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	n.drainSpool(dctx, 50*time.Millisecond)
	if d, _ := n.Spool.Depth(); d != 0 {
		t.Errorf("after the drain the spool has %d messages, want 0", d)
	}
	aside, _ := filepath.Glob(filepath.Join(dir, "poison", "*.json"))
	if len(aside) != 1 || filepath.Base(aside[0]) != first.ID+".json" {
		t.Errorf("the directory poison has %v, want the list %s", aside, first.ID)
	}
	if info, err := os.Stat(filepath.Join(dir, "poison")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory poison: %v, mode %v, want 0700", err, info)
	}
	msgs, err := n.Store.ListMessages(ctx, store.MessageFilter{})
	if err != nil || len(msgs) == 0 {
		t.Errorf("the message after the list is not in the log: %v, %d messages", err, len(msgs))
	}
}
