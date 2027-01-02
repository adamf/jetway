package node

import (
	"context"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/egress"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
)

// What a node sends while it handles a message of a link has the mark of
// a reader, from the listener through the gateway and the router to the
// sender of the peer. "XX" dials a switch and sends a message for "YY".
// The sender of "YY" is one of this test: it is called on the goroutine
// that reads the link of "XX", with a context that has the mark. A send
// with that context does not wait for room in the outbox of a link
// (transport.WithNoWait).
func TestWhatANodeSendsFromItsReaderHasTheMarkOfAReader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sw := startSwitch(t, ctx, switchConfig("1X", "XCHDD1X", []config.Peer{
		{Name: "XX", Carrier: "XX", Format: "typeb", TTYAddress: "LHRRMXX", Egress: config.Egress{Type: "tcp_accept"}},
		{Name: "YY", Carrier: "YY", Format: "typeb", TTYAddress: "MANRMYY", Egress: config.Egress{Type: "tcp_accept"}},
	}))
	marked := make(chan bool, 4)
	sw.Router.Register("YY", egress.SenderFunc{
		Fn: func(ctx context.Context, raw []byte) error {
			marked <- transport.IsNoWait(ctx)
			return nil
		},
		Desc: "the sender of a test",
	}, config.Retry{}, store.FormatTypeB)

	xx := dialCarrier(t, ctx, "XX", sw.Addr("links"))
	if err := xx.client.Send(ctx, "", []byte("QU MANRMYY\n.LHRRMXX 121430\nFROM A READER\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-marked:
		if !got {
			t.Errorf("the send of a relayed message has no mark of a reader: it can wait for the writer of a link")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message of XX never came to the sender of YY")
	}
}
