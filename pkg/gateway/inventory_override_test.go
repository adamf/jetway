package gateway

import (
	"context"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
)

// The stand-in inventory confirms no request over its capacity, whatever
// the forced status of the class.
//
// A flight has 10 seats in each class and a waitlist of 2. The class Y is
// forced open with the status KK, and the class Z, which is never
// available, also. 10 requests of 1 seat in each class are confirmed.
// Seat 11 and seat 12 of each go to the waitlist, and seat 13 is refused.
//
// Until v0.1.141 a forced status was the answer to each request, and the
// seats were counted with no look at the capacity: seat 11 of 10 was KK.
func TestTheStandInConfirmsNoSeatOverItsCapacity(t *testing.T) {
	inv := NewInventory()
	inv.Carrier, inv.Capacity = "BA", 10
	inv.SetOverride("BA/0175/15JUN/Y", "KK")
	inv.SetOverride("BA/0175/15JUN/Z", "KK")
	for _, class := range []string{"Y", "Z"} {
		for seat := 1; seat <= 13; seat++ {
			s := pnr.Segment{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0175", WireDate: "15JUN", Board: "LHR", Off: "JFK", Class: class, Status: "HN", Seats: 1}
			out, err := inv.Decide(context.Background(), &pnr.PNR{Segments: []pnr.Segment{s}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := "KK"
			switch {
			case seat > 12:
				want = "UC"
			case seat > 10:
				want = "US"
			}
			if got := out[s.Key()]; got != want {
				t.Errorf("seat %d of 10 in %s forced open answered %q; want %s", seat, class, got, want)
			}
		}
	}
	// A forced refusal is the answer, as before.
	inv.SetOverride("BA/0175/15JUN/M", "UC")
	s := pnr.Segment{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0175", WireDate: "15JUN", Board: "LHR", Off: "JFK", Class: "M", Status: "HN", Seats: 1}
	if out, _ := inv.Decide(context.Background(), &pnr.PNR{Segments: []pnr.Segment{s}}, nil); out[s.Key()] != "UC" {
		t.Errorf("a class forced closed answered %q; want UC", out[s.Key()])
	}
}
