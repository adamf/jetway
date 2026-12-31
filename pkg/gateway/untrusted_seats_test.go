package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/adamf/jetway/pkg/store"
)

// sec2 parsers 15. The number of seats of an EDIFACT sell request (RPI,
// first element) is the sender's number: padis.handleRPI takes each number
// over 0 (strconv.Atoi). The carrier's inventory then adds it to the seats
// sold and compares with the capacity: "sold + seats <= capacity"
// (gateway/inventory.go Decide, and the same line in pkg/inventory). With
// 1 seat sold, sold + 9223372036854775807 goes round to a number under 0,
// the test passes, the request is confirmed, and the count of seats sold
// of the flight is under 0. From then the flight confirms each request.
//
// The test has a carrier with 5 seats in a class. A seller books 1 seat,
// then asks for 9223372036854775807, then books 1 seat 20 times.
func TestSec2Parsers15SeatCountOverflowsTheInventory(t *testing.T) {
	st := store.NewMem()
	g := New(Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "BA res"},
		st, NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("sec2"))
	g.AddPeer(&Peer{Name: "gds", Carrier: "1J", Format: store.FormatEDIFACT, TTYAddress: "LONRM1J"})
	g.Sender = SenderFunc(func(context.Context, string, []byte) error { return nil })
	inv := NewInventory()
	inv.Carrier = "BA"
	inv.Capacity = 5
	g.Responder = inv
	ctx := context.Background()

	sell := func(ref int, seats string) string {
		raw := []byte(fmt.Sprintf("UNB+UNOA:3+1J:ZZ+BA:ZZ+260601:1200+%d'UNH+1+PAOREQ:96:1:IA'MSG+:31'ORG+1J:LON'"+
			"TVL+150626:0800:150626:1100+LHR+JFK+BA+0175:Y'RPI+%s+NN'TIF+SMITH+JOHNMR:A:1'UNT+7+1'UNZ+1+%d'", ref, seats, ref))
		res, err := g.IngestWith(ctx, "gds", raw, IngestOptions{HoldReply: true})
		if err != nil {
			t.Fatal(err)
		}
		if res.Err != nil {
			return "error: " + res.Err.Error()
		}
		rec, err := st.GetPNR(ctx, res.Locator)
		if err != nil {
			return "no record: " + err.Error()
		}
		return fmt.Sprintf("%s x%d", rec.Segments[0].Status, rec.Segments[0].Seats)
	}
	sold := func() int {
		for _, v := range inv.Snapshot() {
			return v["sold"]
		}
		return 0
	}

	first := sell(1, "1")
	t.Logf("capacity 5. A request for 1 seat: %s. Seats sold: %d", first, sold())
	huge := sell(2, "9223372036854775807")
	t.Logf("a request for 9223372036854775807 seats: %s. Seats sold: %d", huge, sold())
	confirmed := 0
	for i := 0; i < 20; i++ {
		if s := sell(3+i, "1"); s == "HK x1" {
			confirmed++
		}
	}
	t.Logf("20 more requests for 1 seat: %d confirmed. Seats sold: %d", confirmed, sold())
	if sold() < 0 || confirmed > 4 {
		t.Fatalf("a flight of 5 seats confirmed %d more seats after 1 request for 9223372036854775807 (%s); its count of seats sold is %d",
			confirmed, huge, sold())
	}
}
