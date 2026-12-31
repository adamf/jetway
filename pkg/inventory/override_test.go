package inventory

import (
	"context"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/pnr"
)

// tenSeats is WN 2554 with a main cabin of the seats that it is given.
func tenSeats(seats *int) Capacity {
	return func(carrier, flight, date, board string) (map[string]int, bool) {
		if carrier == "WN" && flight == "2554" {
			return map[string]int{"Y": *seats}, true
		}
		return nil, false
	}
}

// A class that an analyst forces open sells to the authorised capacity of
// its cabin, and not past it.
//
// The main cabin of WN 2554 has 10 seats and no overbooking: its
// authorised capacity is 10. The ladder gives the class K no seat (Y 10,
// M 5, K 0), and the carrier never sells the class Z. An analyst forces K
// open with the status KK and Z open with the status KL. 5 requests of 1
// seat in K and 5 in Z are confirmed, each with the status of its class:
// the override stands over the ladder and over the classes that never
// sell. The cabin is then at its capacity. Seat 11 and seat 12 go to the
// waitlist, which takes 2 seats for a cabin of 10, and seat 13 is refused.
// The cabin has 10 seats sold.
//
// What the class shows follows the count: open with 10 seats when the
// cabin is empty, open with 6 after 4 sales, on the waitlist at 10, and
// closed when the waitlist is full.
//
// Until v0.1.141 each request of a class with a forced confirming status
// was confirmed and counted with no look at the cabin, and the class was
// shown as open with no count: seat 11 of the cabin of 10 was KK.
func TestAClassForcedOpenSellsToTheCapacityOfItsCabin(t *testing.T) {
	seats := 10
	inv := New("WN", tenSeats(&seats))
	inv.Levels = ladder(10, 5, 0)
	inv.ClosedClasses = map[string]bool{"Z": true}
	for _, class := range []string{"K", "Z"} {
		if got := decide(t, inv, seg("2554", class, "HN", 1)); got != "UC" {
			t.Fatalf("%s answered %q before the override; want UC", class, got)
		}
	}
	if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "K", "KK"); err != nil {
		t.Fatal(err)
	}
	if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "Z", "KL"); err != nil {
		t.Fatal(err)
	}
	key := avail.NewKey("WN", "2554", time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), "BNA", "DCA", "K")
	shown := func() avail.Entry {
		t.Helper()
		es := inv.Availability([]avail.Key{key}, time.Now().UTC())
		if len(es) != 1 {
			t.Fatalf("the availability of K has %d entries", len(es))
		}
		return es[0]
	}
	if e := shown(); e.Status != avail.Open || !e.SeatsKnown || e.Seats != 10 {
		t.Errorf("K forced open, with the cabin empty, is shown as %s with %d seats; want open with 10", e.Status, e.Seats)
	}
	for seat := 1; seat <= 13; seat++ {
		class, want := "K", "KK"
		if seat%2 == 0 {
			class, want = "Z", "KL"
		}
		switch {
		case seat > 12:
			want = "UC"
		case seat > 10:
			want = "US"
		}
		if got := decide(t, inv, seg("2554", class, "HN", 1)); got != want {
			t.Errorf("seat %d of the cabin of 10, in %s forced open, answered %q; want %s", seat, class, got, want)
		}
		switch seat {
		case 4:
			if e := shown(); e.Status != avail.Open || e.Seats != 6 {
				t.Errorf("after 4 sales K is shown as %s with %d seats; want open with 6", e.Status, e.Seats)
			}
			cabins, _ := inv.Departure("WN", "2554", "26NOV", "BNA")
			for _, c := range cabins[0].Classes {
				if c.Class == "K" && (c.Open != 6 || c.Status != "KK" || c.Sold != 2) {
					t.Errorf("after 4 sales the analyst's view of K is %+v; want 2 sold, 6 open, the status KK", c)
				}
			}
		case 10:
			if e := shown(); e.Status != avail.Waitlist || e.Seats != 0 {
				t.Errorf("with the cabin at its capacity K is shown as %s with %d seats; want the waitlist and 0", e.Status, e.Seats)
			}
		}
	}
	if e := shown(); e.Status != avail.Closed {
		t.Errorf("with the cabin and its waitlist full K is shown as %s; want closed", e.Status)
	}
	pools := inv.Snapshot()
	if len(pools) != 1 || pools[0].Sold != 10 || pools[0].Waitlisted != 2 || pools[0].Authorized != 10 {
		t.Errorf("the cabin after 13 requests: %+v; want 10 sold, 2 on the waitlist, 10 authorised", pools)
	}
}

// The law is of the sale, not of the count: no request is confirmed while
// the cabin is at its authorised capacity or over it, and a cabin can be
// over it with no sale that broke the law.
//
// The main cabin has 10 seats, and revenue management authorises 12. 6
// requests in Y and 6 in K, which is forced open, are confirmed: 12 sold
// in 10 seats, which the carrier meant. Request 13 goes to the waitlist.
// Then revenue management puts the capacity at 8, under the 12 that are
// sold: the cabin has 12 sold and 8 authorised, and no request is
// confirmed. 5 passengers give their seats back: 7 are sold, and 1 more
// request is confirmed, the 8th. Then a smaller aircraft takes the flight,
// with 6 seats and a capacity of 6: the cabin has 8 sold in 6 seats, and
// no request is confirmed.
func TestNoRequestIsConfirmedAtTheAuthorisedCapacity(t *testing.T) {
	seats, authorised := 10, 12
	inv := New("WN", tenSeats(&seats))
	inv.Authorized = func(carrier, flight, date, board, comp string, n int) int { return authorised }
	if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "K", "KK"); err != nil {
		t.Fatal(err)
	}
	count := func() (sold, limit int) {
		t.Helper()
		pools := inv.Snapshot()
		if len(pools) != 1 {
			t.Fatalf("the inventory has %d cabins with a sale", len(pools))
		}
		return pools[0].Sold, pools[0].Authorized
	}
	for i := 1; i <= 12; i++ {
		class := "Y"
		if i%2 == 0 {
			class = "K"
		}
		if got := decide(t, inv, seg("2554", class, "HN", 1)); got != "KK" {
			t.Fatalf("request %d of 12, in %s, answered %q; want KK: 12 are authorised", i, class, got)
		}
	}
	for _, class := range []string{"Y", "K"} {
		if got := decide(t, inv, seg("2554", class, "HN", 1)); got != "US" {
			t.Errorf("a request in %s with 12 sold of 12 authorised answered %q; want the waitlist", class, got)
		}
	}
	authorised = 8
	if sold, limit := count(); sold != 12 || limit != 8 {
		t.Errorf("with the capacity put at 8 the cabin has %d sold and %d authorised; want 12 and 8", sold, limit)
	}
	for _, class := range []string{"Y", "K"} {
		if got := decide(t, inv, seg("2554", class, "HN", 1)); got != "UC" {
			t.Errorf("a request in %s with 12 sold of 8 authorised, and the waitlist full, answered %q; want UC", class, got)
		}
	}
	for i := 0; i < 5; i++ {
		inv.Release(context.Background(), seg("2554", "Y", "HK", 1), "HK")
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "KK" {
		t.Errorf("with 7 sold of 8 authorised a request in K answered %q; want KK", got)
	}
	seats, authorised = 6, 6
	if sold, limit := count(); sold != 8 || limit != 6 {
		t.Errorf("with the smaller aircraft the cabin has %d sold and %d authorised; want 8 and 6", sold, limit)
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got == "KK" {
		t.Error("a request was confirmed with 8 sold in an aircraft of 6 seats")
	}
}

// A forced status is an answer to a request. A word that is not one is
// refused, and the class keeps what it had.
//
// OPEN is no code. XX is a cancellation, NN is a request, and HN and PN
// are requests that wait: none of them answers a request. Each reply and
// each holding code that does is taken. A forced status on a flight that
// the carrier does not fly makes no flight: the request is answered UN,
// and no seat is counted. A class that is forced to the waitlist is shown
// as on the waitlist, and a class that is forced closed as closed.
func TestAForcedStatusIsAnAnswerToARequest(t *testing.T) {
	seats := 10
	inv := New("WN", tenSeats(&seats))
	for _, word := range []string{"OPEN", "open", "XX", "NN", "HN", "PN", "K"} {
		if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "K", word); err == nil {
			t.Errorf("the forced status %q was taken; want an error", word)
		}
	}
	if got := decide(t, inv, seg("2554", "K", "HN", 1)); got != "KK" {
		t.Errorf("after the refused words K answered %q; want KK, the answer of the cabin", got)
	}
	for _, code := range []string{"KK", "KL", "TK", "HK", "US", "UU", "TL", "HL", "UC", "UN", "NO"} {
		if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "M", code); err != nil {
			t.Errorf("the forced status %s was refused: %v", code, err)
		}
	}
	// A class that is forced to the waitlist is shown as on the waitlist,
	// and one that is forced closed as closed.
	key := avail.NewKey("WN", "2554", time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), "BNA", "DCA", "M")
	for code, want := range map[string]avail.Status{"US": avail.Waitlist, "TL": avail.Waitlist, "UC": avail.Closed, "NO": avail.Closed} {
		if err := inv.SetOverride("WN", "2554", "26NOV", "BNA", "M", code); err != nil {
			t.Fatal(err)
		}
		if es := inv.Availability([]avail.Key{key}, time.Now().UTC()); len(es) != 1 || es[0].Status != want {
			t.Errorf("M with the forced status %s is shown as %+v; want %s", code, es, want)
		}
	}
	if err := inv.SetOverride("WN", "9999", "26NOV", "BNA", "K", "KK"); err != nil {
		t.Fatal(err)
	}
	out, err := inv.Decide(context.Background(), &pnr.PNR{Segments: []pnr.Segment{seg("9999", "K", "HN", 1)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := out[seg("9999", "K", "HN", 1).Key()]; got != "UN" {
		t.Errorf("a request for a flight that the carrier does not fly, in a class forced open, answered %q; want UN", got)
	}
	for _, p := range inv.Snapshot() {
		if p.Flight != "WN2554" && p.Flight != "2554" {
			t.Errorf("the inventory counts seats on %s, which the carrier does not fly", p.Flight)
		}
	}
}
