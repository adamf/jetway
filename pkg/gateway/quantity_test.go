package gateway

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/store"
)

// A quantity of an EDIFACT request is 3 digits at the most. A larger
// one is not read, and the record of the request does not have it: the
// count of seats of a segment is then used for the fare and for the
// history of the flight.
func TestAQuantityOverItsBoundIsNotRead(t *testing.T) {
	st := store.NewMem()
	g := New(Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "BA res"},
		st, NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("quantity"))
	g.AddPeer(&Peer{Name: "gds", Carrier: "1J", Format: store.FormatEDIFACT, TTYAddress: "LONRM1J"})
	g.Sender = SenderFunc(func(context.Context, string, []byte) error { return nil })
	inv := NewInventory()
	inv.Carrier = "BA"
	inv.Capacity = 5
	g.Responder = inv
	ctx := context.Background()
	seats := func(ref, quantity string) int {
		raw := []byte("UNB+UNOA:3+1J:ZZ+BA:ZZ+260601:1200+" + ref + "'UNH+1+PAOREQ:96:1:IA'MSG+:31'ORG+1J:LON'" +
			"TVL+150626:0800:150626:1100+LHR+JFK+BA+0175:Y'RPI+" + quantity + "+NN'TIF+SMITH+JOHNMR:A:1'UNT+7+1'UNZ+1+" + ref + "'")
		res, err := g.IngestWith(ctx, "gds", raw, IngestOptions{HoldReply: true})
		if err != nil || res.Err != nil {
			t.Fatalf("the request with the quantity %s: %v %v", quantity, err, res.Err)
		}
		rec, err := st.GetPNR(ctx, res.Locator)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Segments[0].Seats
	}
	if got := seats("1", "3"); got != 3 {
		t.Errorf("a quantity of 3 is read as %d seats", got)
	}
	for _, q := range []string{"1000", "9223372036854775807"} {
		if got := seats("2"+q[:1], q); got > padis.MaxSeats {
			t.Errorf("a quantity of %s is read as %d seats, want %d at the most", q, got, padis.MaxSeats)
		}
	}
}
