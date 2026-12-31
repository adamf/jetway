package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/adamf/jetway/pkg/aftn"
	"github.com/adamf/jetway/pkg/store"
)

// waits is the error of a sender that kept a message for a link that does
// not take it now, as the router of the egress gives it.
type waits struct{}

func (waits) Error() string { return "the message waits for its link" }
func (waits) Queued() bool  { return true }

// A switch relays a message to a peer whose link is congested. The sender
// keeps the message and sends it when the link takes it, and says so. The
// message is forwarded: the switch does not write it down as a message
// that no addressee could be routed. A sender that fails and keeps
// nothing gives that status.
func TestRelayCountsAMessageThatWaitsForItsLinkAsForwarded(t *testing.T) {
	gw, _ := switchNode(t, true)
	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return waits{} })
	res, err := gw.Ingest(context.Background(), "BA", []byte("QU FRARMLH\n.LHRRMBA 121430\nSSR VGML LH HK1\n"))
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Status != store.StatusApplied {
		t.Errorf("a relayed message that waits for its link has the status %q, want applied", res.Status)
	}

	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return errors.New("no route") })
	res, err = gw.Ingest(context.Background(), "BA", []byte("QU FRARMLH\n.LHRRMBA 121431\nSSR KSML LH HK1\n"))
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Status != store.StatusUndeliverable {
		t.Errorf("a relayed message that the sender did not keep has the status %q, want undeliverable", res.Status)
	}
}

// The same for an interchange that the switch relays by its recipient.
func TestEDIFACTRelayCountsAnInterchangeThatWaitsAsForwarded(t *testing.T) {
	gw, _ := edifactSwitch(t)
	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return waits{} })
	res, err := gw.Ingest(context.Background(), "1G", interchangeFor(t, "1G", "AA"))
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Status != store.StatusApplied || len(res.Replies) != 1 {
		t.Errorf("an interchange that waits for its link has the status %q and %d copies, want applied and 1", res.Status, len(res.Replies))
	}
}

// The same for a flight plan that the switch relays by its indicators.
func TestAFTNRelayCountsAMessageThatWaitsAsForwarded(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw := New(Identity{Designator: "1X", TTYAddress: "XCHDD1X", Name: "switch"}, store.NewMem(), NewBus(100), log, []byte("s"))
	gw.Relay = true
	gw.AddPeer(&Peer{Name: "BA", Carrier: "BA", ICAO: "BAW", Format: store.FormatTypeB, TTYAddress: "LHRRMBA"})
	gw.AddPeer(&Peer{Name: "ATC", AFTN: true, Format: store.FormatAFTN, TTYAddress: "XXXXXATC"})
	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return waits{} })
	fpl := &aftn.Message{Priority: aftn.PrioritySafety, Addressees: []string{"EGLLZPZX"},
		FilingTime: "261100", Originator: "EGLLBAWO",
		Text: "(FPL-BAW117-IS\n-B772/H-SDE3FGHIRWXY/LB1\n-EGLL1200\n-N0480F350 DCT CPT UL9 KENET UN14 STU DCT\n-KJFK0700 KBOS\n-DOF/251126 REG/GBZHA)"}
	raw, _ := fpl.Encode(aftn.EncodeOptions{})
	res, err := gw.Ingest(context.Background(), "BA", raw)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != store.StatusApplied {
		t.Errorf("a flight plan that waits for its link has the status %q, want applied", res.Status)
	}
}
