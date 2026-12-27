package inventory

import (
	"context"
	"testing"

	"github.com/adamf/jetway/pkg/cabin"
	"github.com/adamf/jetway/pkg/pnr"
)

// An aircraft with 4 seats in business, 3 in premium economy and 10 in
// the main cabin. 2 seats are booked in class W and 1 in class T.
//
// Under the standard table W is premium economy and T is of the main
// cabin: premium economy has 2 sold and the main cabin 1. Under a
// carrier's own table with T in premium economy, premium economy has 3
// sold and the main cabin none. The cabins are listed from the front.
func TestPremiumEconomyHasItsOwnSeats(t *testing.T) {
	capacity := func(carrier, flight, date, board string) (map[string]int, bool) {
		return map[string]int{"C": 4, "W": 3, "Y": 10}, true
	}
	seg := func(class string, seats int) pnr.Segment {
		return pnr.Segment{Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "117", WireDate: "16DEC", Board: "LHR", Off: "JFK", Class: class, Seats: seats, Status: "HK"}
	}
	sold := func(inv *Inventory) map[string]int {
		cabins, ok := inv.Departure("BA", "117", "16DEC", "LHR")
		if !ok || len(cabins) != 3 || cabins[0].Compartment != "C" || cabins[1].Compartment != "W" || cabins[2].Compartment != "Y" {
			t.Fatalf("the cabins of the departure: %v %+v; want C, W and Y in that order", ok, cabins)
		}
		out := map[string]int{}
		for _, c := range cabins {
			out[c.Compartment] = c.Sold
		}
		return out
	}
	inv := New("BA", capacity)
	inv.Seed(seg("W", 2))
	inv.Seed(seg("T", 1))
	if got := sold(inv); got["W"] != 2 || got["Y"] != 1 || got["C"] != 0 {
		t.Errorf("under the standard table the cabins sold %v, want W 2 and Y 1", got)
	}
	own := New("BA", capacity)
	own.Classes = cabin.Standard().With(cabin.PremiumEconomy, "T")
	own.Seed(seg("W", 2))
	own.Seed(seg("T", 1))
	if got := sold(own); got["W"] != 3 || got["Y"] != 0 {
		t.Errorf("under the carrier's own table the cabins sold %v, want W 3 and Y 0", got)
	}
	own.Release(context.Background(), seg("T", 1), "HK")
	if got := sold(own); got["W"] != 2 {
		t.Errorf("after class T gave its seat back premium economy has %d sold, want 2", got["W"])
	}
}

// A class of a cabin that the aircraft has not sells from the nearest
// cabin behind it, and then from the nearest in front.
func TestAClassSellsFromACabinThatTheAircraftHas(t *testing.T) {
	two := map[string]int{"C": 12, "Y": 150}
	for class, want := range map[string]string{"W": "Y", "F": "C", "J": "C", "Q": "Y"} {
		if got := CompartmentFor(class, two); got != want {
			t.Errorf("class %s sells from %q on an aircraft of C and Y, want %q", class, got, want)
		}
	}
	if got := CompartmentFor("W", map[string]int{"C": 30, "W": 21, "Y": 234}); got != "W" {
		t.Errorf("class W sells from %q on an aircraft with premium economy, want W", got)
	}
	if got := CompartmentFor("J", map[string]int{"Y": 180}); got != "Y" {
		t.Errorf("class J sells from %q on an aircraft of 1 cabin, want Y", got)
	}
	if got := CompartmentIn(cabin.Standard().With(cabin.PremiumEconomy, "E"), "E", map[string]int{"W": 21, "Y": 234}); got != "W" {
		t.Errorf("class E under a table that has it in premium economy sells from %q, want W", got)
	}
}
