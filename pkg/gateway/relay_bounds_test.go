package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/typeb"
)

// The AFTN relay does not send a message back down the link that it came
// on. An addressee that no carrier claims goes to the link marked aftn.
// Until v0.1.146 it went there also when the message came from that
// link: 2 switches that each marked the trunk to the other passed 1
// message between them 200 times before a test stopped it.
func TestTheAFTNRelayDoesNotSendAMessageBackDownItsLink(t *testing.T) {
	g := New(Identity{Designator: "1S", TTYAddress: "SWIRM1S", Name: "switch"},
		store.NewMem(), NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("aftn"))
	g.Relay = true
	g.AddPeer(&Peer{Name: "FAR", Format: store.FormatAFTN, TTYAddress: "XCHDD2S", AFTN: true, Trunk: true})
	g.AddPeer(&Peer{Name: "BA", Carrier: "BA", Format: store.FormatAFTN, TTYAddress: "LHRRMBA", ICAO: "BAW"})
	sent := map[string]*atomic.Int64{"FAR": {}, "BA": {}}
	g.Sender = SenderFunc(func(_ context.Context, peer string, _ []byte) error { sent[peer].Add(1); return nil })
	ctx := context.Background()
	msg := func(n int, addressee string) []byte {
		return []byte(fmt.Sprintf("ZCZC ABC%03d\nFF %s\n010000 EGKKZPZX\nTEXT\nNNNN\n", n, addressee))
	}
	// From the far switch, to a unit that no carrier claims: not back.
	if _, err := g.IngestWith(ctx, "FAR", msg(1, "EGLLZTZX"), IngestOptions{Transport: "link"}); err != nil {
		t.Fatal(err)
	}
	if n := sent["FAR"].Load(); n != 0 {
		t.Fatalf("a message from the far switch went back to it %d times, want 0", n)
	}
	// From the far switch, to BA's operations: to BA.
	if _, err := g.IngestWith(ctx, "FAR", msg(2, "EGLLBAWX"), IngestOptions{Transport: "link"}); err != nil {
		t.Fatal(err)
	}
	if sent["BA"].Load() != 1 || sent["FAR"].Load() != 0 {
		t.Fatalf("a message for BA from the far switch: %d to BA, %d back; want 1 and 0", sent["BA"].Load(), sent["FAR"].Load())
	}
	// From BA, to a unit that no carrier claims: to the far switch.
	if _, err := g.IngestWith(ctx, "BA", msg(3, "EGLLZTZX"), IngestOptions{Transport: "link"}); err != nil {
		t.Fatal(err)
	}
	if sent["FAR"].Load() != 1 {
		t.Fatalf("a message from BA for a unit of the network: %d to the far switch, want 1", sent["FAR"].Load())
	}
}

// A link that is no trunk can have 2 units behind it. A message from 1
// of them to the other comes up the link and goes back down it: the
// rule of the trunk is not for it. A carrier's "ready" to a flow manager
// comes so, from the node that has the towers and the flow manager.
func TestTheAFTNRelaySendsAMessageToAnotherUnitOfItsLink(t *testing.T) {
	st := store.NewMem()
	g := New(Identity{Designator: "1S", TTYAddress: "SWIRM1S", Name: "switch"},
		st, NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("aftn"))
	g.Relay = true
	g.AddPeer(&Peer{Name: "ATC", Format: store.FormatAFTN, TTYAddress: "XCHDD2S", AFTN: true})
	var sent atomic.Int64
	g.Sender = SenderFunc(func(_ context.Context, peer string, _ []byte) error {
		if peer == "ATC" {
			sent.Add(1)
		}
		return nil
	})
	res, err := g.IngestWith(context.Background(), "ATC", []byte("ZCZC ABC001\nFF EUCHZMFP\n010000 EGKKZPZX\nTEXT\nNNNN\n"), IngestOptions{Transport: "link"})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Load() != 1 || res.Status != store.StatusApplied {
		t.Fatalf("a message from 1 unit of a link to another unit of it: %d sends down the link, status %s (%v); want 1 and applied", sent.Load(), res.Status, res.Err)
	}
}

// The sequence check follows a bounded count of channels, with names of
// 8 letters at the most. The name of a channel is the sender's text:
// 500 messages with 500 names of 60 KB were 500 keys and 31 MiB for the
// life of the process.
func TestTheSequenceCheckFollowsABoundedCountOfChannels(t *testing.T) {
	g := New(Identity{Designator: "1S", TTYAddress: "SWIRM1S", Name: "switch"},
		store.NewMem(), NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("seq"))
	peer := &Peer{Name: "ZZ", Format: store.FormatTypeB}
	check := func(channel string) {
		g.checkSequence(peer, &store.Message{ID: "m"}, &decoded{TypeB: &typeb.Message{Channel: channel}})
	}
	letters := func(n int) string {
		b := make([]byte, 3)
		for i := range b {
			b[i] = byte('A' + n%26)
			n /= 26
		}
		return string(b)
	}
	if _, _, ok := typeb.ParseChannel(letters(7) + "001"); !ok {
		t.Fatal("the test's channel is not a channel")
	}
	// A name of 16 letters is a channel to the parser, and the node does
	// not follow it.
	if _, _, ok := typeb.ParseChannel("ABCDEFGHIJKLMNOP001"); !ok {
		t.Fatal("the parser does not take a channel name of 16 letters: the bound of the name has no use")
	}
	check("ABCDEFGHIJKLMNOP001")
	if len(g.seq) != 0 {
		t.Fatalf("the node follows a channel with a name of 16 letters: %v", g.seq)
	}
	for i := 0; i < maxChannels+500; i++ {
		check(letters(i) + "001")
	}
	check("ABCDEFGHIJKLMNOP001")
	if len(g.seq) != maxChannels {
		t.Fatalf("the node follows %d channels after %d names, want %d", len(g.seq), maxChannels+501, maxChannels)
	}
	// A channel that is followed is still followed.
	check(letters(0) + "002")
	if g.seq["ZZ|"+letters(0)] != 2 {
		t.Errorf("the first channel is at %d, want 2", g.seq["ZZ|"+letters(0)])
	}
}
