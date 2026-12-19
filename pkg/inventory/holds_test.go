package inventory

import (
	"reflect"
	"testing"
)

// The figures here are worked by hand from the ladder 174 / 100 / 40 on a
// cabin of 174 seats: Y may hold 174 bookings, M and K together 100, and
// K 40.

func authorized(t *testing.T, inv *Inventory) []int {
	t.Helper()
	cabins, ok := inv.Departure("WN", "2554", "26NOV", "BNA")
	if !ok || len(cabins) != 1 {
		t.Fatalf("the departure's cabins: %+v %v", cabins, ok)
	}
	var out []int
	for _, c := range cabins[0].Classes {
		out = append(out, c.Authorized)
	}
	return out
}

// A hold on a class is the number the class sells to, whatever the
// optimiser says, until it is lifted.
func TestAnAnalystsHoldStandsOverTheOptimiser(t *testing.T) {
	inv := New("WN", b737())
	inv.Levels = ladder(174, 100, 40)
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 10)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{174, 100, 10}) {
		t.Fatalf("K held at 10: %v", got)
	}
	for i := 0; i < 10; i++ {
		if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "KK" {
			t.Fatalf("K sell %d under a hold of 10: %s", i, got)
		}
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "UC" {
		t.Fatalf("the 11th K under a hold of 10 should be unable: %s", got)
	}
	// M is still the optimiser's: 100 for M and K together, 10 sold.
	if got := decide(t, inv, seg("2554", "M", "HN", 90)); got != "KK" {
		t.Fatalf("M has 90 left: %s", got)
	}
	// Lifted, K is the optimiser's 40 again, but M and K hold 100.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", -1)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{174, 100, 40}) {
		t.Fatalf("the hold lifted: %v", got)
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "UC" {
		t.Fatalf("M's 100 is used, so K is unable: %s", got)
	}
}

// The ladder stays nested around a hold. A class above a held class may
// take no less than it, and a class below it no more.
func TestAHoldKeepsTheLadderNested(t *testing.T) {
	inv := New("WN", b737())
	inv.Levels = ladder(174, 100, 40)
	// K held over M's 100: M is raised to it, because a seat K may have, M
	// may have.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 120)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{174, 120, 120}) {
		t.Errorf("K held at 120: %v, want 174 120 120", got)
	}
	// M held under K's 40: K is lowered to it.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", -1)
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "M", 25)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{174, 25, 25}) {
		t.Errorf("M held at 25: %v, want 174 25 25", got)
	}
	// Two holds that disagree: the higher class's stands.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 60)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{174, 25, 25}) {
		t.Errorf("M held at 25 and K at 60: %v, want 174 25 25", got)
	}
	// No hold reaches past the cabin.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "M", 500)
	if got := authorized(t, inv); !reflect.DeepEqual(got, []int{500, 500, 60}) {
		t.Errorf("M held at 500: %v", got)
	}
	if got := decide(t, inv, seg("2554", "M", "HN", 175)); got == "KK" {
		t.Error("a held class sold past the cabin's 174 seats")
	}
}

// A hold on the cabin is the bookings it may hold: over its seats is
// overbooking by hand, under them holds seats back.
func TestAHoldOnTheCabinsCapacity(t *testing.T) {
	inv := New("WN", b737())
	inv.Authorized = func(_, _, _, _, _ string, seats int) int { return seats + 6 } // the optimiser overbooks by 6
	if got := decide(t, inv, seg("2554", "Y", "HN", 180)); got != "KK" {
		t.Fatalf("180 bookings under the optimiser's 180: %s", got)
	}
	inv.Release(nil, seg("2554", "Y", "XX", 180), "HK")
	// Held at 170, for a weight restriction: 4 seats are not sold.
	inv.SetCapacity("WN", "2554", "26NOV", "BNA", "Y", 170)
	if got := decide(t, inv, seg("2554", "Y", "HN", 171)); got == "KK" {
		t.Fatal("171 bookings confirmed in a cabin held at 170")
	}
	if got := decide(t, inv, seg("2554", "Y", "HN", 170)); got != "KK" {
		t.Fatalf("170 bookings in a cabin held at 170: %s", got)
	}
	cabins, _ := inv.Departure("WN", "2554", "26NOV", "BNA")
	if c := cabins[0]; c.Seats != 174 || c.Limit != 170 || c.Optimal != 180 || !c.LimitHeld || c.Sold != 170 {
		t.Errorf("the cabin as the analyst reads it: %+v", c)
	}
	if snap := inv.Snapshot(); len(snap) != 1 || snap[0].Authorized != 170 {
		t.Errorf("the console's count of the cabin: %+v", snap)
	}
	// Held at 190, the cabin takes 20 more.
	inv.SetCapacity("WN", "2554", "26NOV", "BNA", "Y", 190)
	if cabins, _ = inv.Departure("WN", "2554", "26NOV", "BNA"); cabins[0].Classes[0].Open != 20 {
		t.Errorf("Y may take 20 more under a hold of 190 with 170 sold: %+v", cabins[0].Classes[0])
	}
	if got := decide(t, inv, seg("2554", "Y", "HN", 20)); got != "KK" {
		t.Fatalf("20 more in a cabin held at 190: %s", got)
	}
	if got := decide(t, inv, seg("2554", "Y", "HN", 1)); got == "KK" {
		t.Fatal("the 191st booking confirmed in a cabin held at 190")
	}
	// Lifted, the cabin is the optimiser's 180 again.
	inv.SetCapacity("WN", "2554", "26NOV", "BNA", "Y", -1)
	if got := inv.CabinLimit("WN", "2554", "26NOV", "BNA", "Y", 174); got != 180 {
		t.Errorf("the hold lifted: %d, want 180", got)
	}
}

// A ladder that a Controller makes nests under a held capacity when the
// Controller is given the inventory's CabinLimit.
func TestAHeldCapacityNestsTheControllersLadder(t *testing.T) {
	inv := New("WN", b737())
	rm := &Controller{Capacity: b737(), Forecast: func(_, _, _, _, _ string, seats int) []ClassDemand {
		return []ClassDemand{{Class: "Y", Fare: 400, Mean: 20, StdDev: 5}, {Class: "K", Fare: 100, Mean: 300, StdDev: 30}}
	}}
	rm.Authorized = inv.CabinLimit
	inv.Levels = rm.Levels
	before := authorized(t, inv)
	inv.SetCapacity("WN", "2554", "26NOV", "BNA", "Y", 184)
	after := authorized(t, inv)
	if before[0] != 174 || after[0] != 184 {
		t.Errorf("the top class holds the cabin's limit: %v then %v", before, after)
	}
	// The 10 more bookings go to the class the protection does not hold.
	if after[1]-before[1] != 10 {
		t.Errorf("K's authorisation: %d then %d, want 10 more", before[1], after[1])
	}
}

// The view gives each class its sold count and what it may still sell,
// and names the holds and the forced statuses.
func TestADeparturesCabinsAsAnAnalystReadsThem(t *testing.T) {
	inv := New("WN", b737())
	inv.Levels = ladder(174, 100, 40)
	decide(t, inv, seg("2554", "K", "HN", 30))
	decide(t, inv, seg("2554", "M", "HN", 50))
	decide(t, inv, seg("2554", "Y", "HN", 4))
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 35)
	inv.SetOverride("WN", "2554", "26NOV", "BNA", "M", "UC")
	cabins, _ := inv.Departure("WN", "2554", "26NOV", "BNA")
	want := []ClassView{
		{Class: "Y", Authorized: 174, Optimal: 174, Sold: 4, Open: 90},               // 174 less the 84 sold
		{Class: "M", Authorized: 100, Optimal: 100, Sold: 50, Open: 0, Status: "UC"}, // 20 by the ladder, and forced closed
		{Class: "K", Authorized: 35, Optimal: 40, Sold: 30, Open: 5, Held: true},
	}
	if got := cabins[0].Classes; !reflect.DeepEqual(got, want) {
		t.Errorf("the classes:\n got %+v\nwant %+v", got, want)
	}
	if c := cabins[0]; c.Sold != 84 || c.Limit != 174 || c.LimitHeld {
		t.Errorf("the cabin: %+v", c)
	}
	if _, ok := inv.Departure("WN", "9999", "26NOV", "BNA"); ok {
		t.Error("a flight the carrier does not operate has cabins")
	}
	// A departure that is over gives its holds back.
	inv.Lift("WN", "2554", "26NOV", "BNA")
	cabins, _ = inv.Departure("WN", "2554", "26NOV", "BNA")
	if c := cabins[0].Classes; c[2].Authorized != 40 || c[2].Held || c[1].Status != "" || c[1].Open != 20 {
		t.Errorf("after the lift: %+v", c)
	}
	// Every departure's holds go at once when the date begins again.
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 2)
	inv.SetCapacity("WN", "2554", "26NOV", "BNA", "Y", 100)
	inv.SetOverride("WN", "1", "26NOV", "BNA", "Y", "UC")
	inv.LiftAll()
	cabins, _ = inv.Departure("WN", "2554", "26NOV", "BNA")
	if c := cabins[0]; c.Classes[2].Authorized != 40 || c.Limit != 174 || c.LimitHeld {
		t.Errorf("after every hold is lifted: %+v", c)
	}
	if other, _ := inv.Departure("WN", "1", "26NOV", "BNA"); len(other) != 3 || other[2].Classes[0].Status != "" || other[2].Classes[0].Open != 174 {
		t.Errorf("another flight's forced status outlived LiftAll: %+v", other[2])
	}
	// The lift is of one departure: another flight keeps its holds.
	inv.SetAuthorization("WN", "25540", "26NOV", "BNA", "K", 1)
	inv.Lift("WN", "2554", "26NOV", "BNA")
	if len(inv.holds) != 1 {
		t.Errorf("lifting 2554 took the hold of 25540: %v", inv.holds)
	}
}

// Under network control the inventory takes its ladder from the
// controller with the fares. A hold stands there too.
func TestAHoldStandsUnderNetworkControl(t *testing.T) {
	inv := New("WN", b737())
	rm := &Controller{Capacity: b737(), Forecast: func(_, _, _, _, _ string, seats int) []ClassDemand {
		return []ClassDemand{{Class: "Y", Fare: 400, Mean: 20, StdDev: 5}, {Class: "K", Fare: 100, Mean: 300, StdDev: 30}}
	}}
	inv.Levels, inv.Network = rm.Levels, rm
	inv.SetAuthorization("WN", "2554", "26NOV", "BNA", "K", 3)
	if got := decide(t, inv, seg("2554", "K", "HN", 3)); got != "KK" {
		t.Fatalf("3 in K under a hold of 3: %s", got)
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "UC" {
		t.Fatalf("the 4th K under a hold of 3 should be unable: %s", got)
	}
}

// The price of a cabin's next seat is the fare of the cheapest class that
// is on sale. A class that the class above it has closed is not on sale.
// With 90 sold in M and 10 in K under the ladder 174 / 100 / 40, M and K
// are closed and the next seat is Y's, at 400. Counted by its own limit
// alone, K had 30 left and priced the seat at 100.
func TestTheBidPriceIsOfAClassThatIsOnSale(t *testing.T) {
	inv := New("WN", b737())
	inv.Levels = ladder(174, 100, 40)
	decide(t, inv, seg("2554", "K", "HN", 10))
	decide(t, inv, seg("2554", "M", "HN", 90))
	lad := inv.Levels("WN", "2554", "26NOV", "BNA", "Y")
	fares := map[string]float64{"Y": 400, "M": 200, "K": 100}
	key := poolKey("WN", "2554", "26NOV", "BNA", "Y")
	if got, ok := inv.bidPrice(lad, fares, key); !ok || got != 400 {
		t.Errorf("the next seat is priced at %.0f, want Y's 400", got)
	}
	// A cancellation in M reopens M and K: the next seat is K's.
	inv.Release(nil, seg("2554", "M", "XX", 5), "HK")
	if got, _ := inv.bidPrice(lad, fares, key); got != 100 {
		t.Errorf("with 5 of M given back the next seat is priced at %.0f, want K's 100", got)
	}
}

// A carrier's lean on the optimiser is on every ladder the controller
// gives: the one the cabin sells under, and the one network control
// reads with its fares.
func TestTheControllersLadderTakesTheCarriersLean(t *testing.T) {
	rm := &Controller{Capacity: b737(), Forecast: func(_, _, _, _, _ string, seats int) []ClassDemand {
		return []ClassDemand{{Class: "Y", Fare: 400, Mean: 20, StdDev: 5}, {Class: "K", Fare: 100, Mean: 300, StdDev: 30}}
	}}
	plain := rm.Levels("WN", "2554", "26NOV", "BNA", "Y")
	if len(plain) != 2 || plain[1].Authorized <= 0 {
		t.Fatalf("the optimiser's ladder: %+v", plain)
	}
	var asked []string
	rm.Adjust = func(carrier, flight, date, board, comp string, lv []Level) []Level {
		asked = append(asked, carrier+flight+"/"+date+"/"+board+"/"+comp)
		out := append([]Level(nil), lv...)
		out[1].Authorized = 7 // sell 7 seats in K and no more
		return out
	}
	if got := rm.Levels("WN", "2554", "26NOV", "BNA", "Y"); got[1].Authorized != 7 || got[0].Authorized != plain[0].Authorized {
		t.Errorf("the ladder with the lean: %+v", got)
	}
	if got, fares := rm.LadderFares("WN", "2554", "26NOV", "BNA", "Y"); got[1].Authorized != 7 || fares["K"] != 100 {
		t.Errorf("the ladder network control reads: %+v %v", got, fares)
	}
	if len(asked) != 2 || asked[0] != "WN2554/26NOV/BNA/Y" {
		t.Errorf("the lean was asked for %v", asked)
	}
	// The inventory sells under it, with network control and without.
	for _, network := range []bool{false, true} {
		inv := New("WN", b737())
		inv.Levels = rm.Levels
		if network {
			inv.Network = rm
		}
		if got := decide(t, inv, seg("2554", "K", "HN", 7)); got != "KK" {
			t.Fatalf("7 in K under a lean of 7 (network %v): %s", network, got)
		}
		if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "UC" {
			t.Fatalf("the 8th K under a lean of 7 (network %v): %s", network, got)
		}
	}
	// A flight the carrier does not operate has no ladder to lean on.
	asked = nil
	if got := rm.Levels("WN", "9999", "26NOV", "BNA", "Y"); got != nil || len(asked) != 0 {
		t.Errorf("a flight that is not flown: %+v, asked %v", got, asked)
	}
}
