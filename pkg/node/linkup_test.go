package node

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/egress"
	"github.com/adamf/jetway/pkg/matip"
	"github.com/adamf/jetway/pkg/transport"
)

// anHour is a retry policy whose first backoff is 1 hour. A message that
// a link refused is not sent again in the time of a test, unless the
// router is told that the link is up.
var anHour = config.Retry{Initial: time.Hour, Max: time.Hour}

// held gives the router of a node a message for a peer whose link is
// down, and checks that the router keeps it.
func held(t *testing.T, n *Node, peer, text string) {
	t.Helper()
	err := n.Router.SendMessage(context.Background(), "", peer, []byte("QU MANRMYY\n.XCHDD1X 121430\n"+text+"\n"))
	if !egress.Queued(err) {
		t.Fatalf("%s for %s: %v, want a message that waits for the link", text, peer, err)
	}
}

// within waits for a condition for as long as 5 seconds.
func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// has reports whether each text is in 1 of the messages.
func has(got []string, texts ...string) bool {
	all := strings.Join(got, "\n")
	for _, text := range texts {
		if !strings.Contains(all, text) {
			return false
		}
	}
	return true
}

// A partner that dials this node drops its link and dials again. "1Y" is
// a switch that dials in, and "YY" is reached through it. While the link
// is down the router keeps 1 message for each, and the next send of each
// is 1 hour later. When the partner dials again, it has both messages at
// once.
func TestAPartnerThatDialsAgainHasItsBacklogAtOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sw := startSwitch(t, ctx, switchConfig("1X", "XCHDD1X", []config.Peer{
		{Name: "1Y", Carrier: "1Y", Format: "typeb", TTYAddress: "XCHDD1Y", Trunk: true, Egress: config.Egress{Type: "tcp_accept", Retry: anHour}},
		{Name: "YY", Carrier: "YY", Format: "typeb", TTYAddress: "MANRMYY", Egress: config.Egress{Type: "via", Via: "1Y", Retry: anHour}},
	}))
	live := func() bool { return strings.Contains(strings.Join(sw.LivePeers(), ","), "1Y") }

	first, drop := context.WithCancel(ctx)
	dialCarrier(t, first, "1Y", sw.Addr("links"))
	within(t, "the link of 1Y never came up", live)
	drop()
	within(t, "the link of 1Y never went down", func() bool { return !live() })

	held(t, sw, "1Y", "HELD FOR THE SWITCH")
	held(t, sw, "YY", "HELD FOR ITS CARRIER")
	if got := sw.Router.QueueDepth(); got != 2 {
		t.Fatalf("%d messages wait, want 2", got)
	}

	again := dialCarrier(t, ctx, "1Y", sw.Addr("links"))
	within(t, "the partner dialled again and did not have the 2 messages that waited for it",
		func() bool { return has(again.received(), "HELD FOR THE SWITCH", "HELD FOR ITS CARRIER") })
	within(t, "the 2 messages went and the router still has a backlog", func() bool { return sw.Router.QueueDepth() == 0 })
}

// A link that this node holds open (link_dial) is down: nothing listens
// at its address. The router keeps 1 message for the peer of the link and
// 1 for a peer that is reached through it, each with a next send 1 hour
// later. A listener then opens at the address. The node dials it at its
// next try, and the 2 messages follow the hello at once.
func TestALinkThatThisNodeDialsHasItsBacklogWhenItIsUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	a := startSwitch(t, ctx, switchConfig("1X", "XCHDD1X", []config.Peer{
		{Name: "1Y", Carrier: "1Y", Format: "typeb", TTYAddress: "XCHDD1Y", Egress: config.Egress{Type: "link_dial", Addr: addr, Role: "switch", Retry: anHour}},
		{Name: "YY", Carrier: "YY", Format: "typeb", TTYAddress: "MANRMYY", Egress: config.Egress{Type: "via", Via: "1Y", Retry: anHour}},
	}))
	held(t, a, "1Y", "HELD FOR THE SWITCH")
	held(t, a, "YY", "HELD FOR ITS CARRIER")

	if ln, err = net.Listen("tcp", addr); err != nil {
		t.Skipf("the address %s was taken between 2 listens: %v", addr, err)
	}
	defer ln.Close()
	frames := make(chan string, 8)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			raw, err := transport.DefaultFramer().ReadFrame(r)
			if err != nil {
				return
			}
			frames <- string(raw)
		}
	}()
	var got []string
	within(t, "the link came up and the 2 messages that waited for it did not follow the hello", func() bool {
		select {
		case f := <-frames:
			got = append(got, f)
		default:
		}
		return has(got, "HELD FOR THE SWITCH", "HELD FOR ITS CARRIER")
	})
	if !strings.Contains(got[0], `"peer":"1X"`) {
		t.Errorf("the first frame of the link is %q, want the hello of 1X", got[0])
	}
}

// A partner on a MATIP session. The router keeps 1 message for it while
// it has no session, with a next send 1 hour later. When the partner
// opens its session, it has the message at once.
func TestAPartnerOnAMATIPSessionHasItsBacklogWhenItIsUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := switchConfig("1X", "XCHDD1X", []config.Peer{
		{Name: "YY", Carrier: "YY", Format: "typeb", TTYAddress: "MANRMYY", Egress: config.Egress{Type: "tcp_accept", Retry: anHour}},
	})
	cfg.Ingress = []config.Ingress{{Name: "circuit", Type: "matip", Addr: "127.0.0.1:0", Identify: config.Identify{Peer: "YY"}}}
	sw := startSwitch(t, ctx, cfg)
	held(t, sw, "YY", "HELD FOR ITS CARRIER")

	got := make(chan string, 8)
	cl := &matip.Client{
		Addr: sw.Addr("circuit"),
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnMessage: func(_ context.Context, raw []byte) error {
			got <- string(raw)
			return nil
		},
	}
	go cl.Run(ctx) //nolint:errcheck
	select {
	case raw := <-got:
		if !strings.Contains(raw, "HELD FOR ITS CARRIER") {
			t.Errorf("the session had %q, want the message that waited", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the partner opened its session and did not have the message that waited for it")
	}
}
