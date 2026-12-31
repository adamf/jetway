package gateway

import (
	"context"
	"math"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
)

// The inventory compares the seats that are left with the seats that
// are asked. A flight of 5 seats with 1 sold has 4 left. A request for
// the largest integer of seats is more than 4, and is not confirmed.
// Before v0.1.143 the inventory added the seats sold to the seats
// asked. That sum is below 0, which is not over 5: the request was
// confirmed, the count of seats sold went below 0, and each later
// request was confirmed after it.
func TestTheInventoryComparesTheSeatsThatAreLeft(t *testing.T) {
	inv := NewInventory()
	inv.Carrier = "BA"
	inv.Capacity = 5
	ctx := context.Background()
	ask := func(seats int) string {
		p := &pnr.PNR{Segments: []pnr.Segment{{Carrier: "BA", FlightNum: "0175", WireDate: "15JUN", Class: "Y", Board: "LHR", Off: "JFK", Status: "HN", Seats: seats}}}
		out, err := inv.Decide(ctx, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out[p.Segments[0].Key()]
	}
	sold := func() int {
		for _, v := range inv.Snapshot() {
			return v["sold"]
		}
		return 0
	}
	if got := ask(1); got != "KK" || sold() != 1 {
		t.Fatalf("1 seat of 5: %s, %d sold; want KK and 1", got, sold())
	}
	for _, seats := range []int{math.MaxInt, math.MaxInt - 1, 5} {
		if got := ask(seats); got == "KK" || sold() != 1 {
			t.Fatalf("%d seats with 4 left: %s, %d sold; want no confirmation and 1 sold", seats, got, sold())
		}
	}
	if got := ask(4); got != "KK" || sold() != 5 {
		t.Fatalf("4 seats with 4 left: %s, %d sold; want KK and 5", got, sold())
	}
	if got := ask(1); got == "KK" || sold() != 5 {
		t.Fatalf("1 seat with none left: %s, %d sold; want no confirmation", got, sold())
	}
}
