package recovery

import (
	"fmt"
	"testing"
	"time"
)

// paxIn is the passengers of the parties of a problem.
func paxIn(p Problem) int {
	n := 0
	for _, pt := range p.Parties {
		n += max(pt.Count, 0)
	}
	return n
}

// Each passenger of the problem is in the plan 1 time: kept on the
// flights of the booking, moved, with no seat today, or not in the day.
//
// By hand, on the day of TestThePlanCountsThePassengersWhoConnect. 40
// passengers connect from X2, 60 are on X1 and 80 on X3: 180. The test
// adds 3 parties. A party of 3 has a flight that is not in the problem
// and then X3: it is in the day on X3, so the day has 183 passengers. A
// party of 7 has only a flight that is not in the problem, and a party on
// X1 has no passenger: 2 parties and 7 passengers are not in the day.
//
// With no move X2 does not fly, and its 40 passengers have no seat: 143
// are kept. Under the plan X2 flies with the aircraft of X1, and the 60
// passengers of X1 are moved to X3: 123 are kept, 60 are moved and none
// has no seat. A search that its limit of time stops has the day with no
// move.
func TestEachPassengerOfTheProblemIsInThePlan(t *testing.T) {
	p := Problem{Turn: 30, Connect: 30, End: 1440, Costs: handCosts,
		Aircraft: []Aircraft{{Tail: "N1", Type: "T1", Cabins: []int{60}, At: "A"}, {Tail: "N2", Type: "T1", Cabins: []int{60}, At: "A", Free: 5000},
			{Tail: "N3", Type: "T2", Cabins: []int{160}, At: "A"}},
		Flights: []Flight{
			{ID: "X1", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"},
			{ID: "X2", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N2"},
			{ID: "X3", From: "A", To: "H", Dep: 600, Arr: 660, Aircraft: "N3"}}}
	for i := 1; i <= 5; i++ {
		tail, id := fmt.Sprintf("N1%d", i), fmt.Sprintf("C%d", i)
		p.Aircraft = append(p.Aircraft, Aircraft{Tail: tail, Type: "T1", Cabins: []int{60}, At: "H"})
		p.Flights = append(p.Flights, Flight{ID: id, From: "H", To: id, Dep: 600, Arr: 660, Aircraft: tail})
		p.Parties = append(p.Parties, Party{ID: "conn" + id, Count: 8, Fare: 2400, Legs: []string{"X2", id}})
	}
	for i := 0; i < 6; i++ {
		p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("local%d", i), Count: 10, Fare: 2000, Legs: []string{"X1"}})
	}
	for i := 0; i < 8; i++ {
		p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("later%d", i), Count: 10, Fare: 2000, Legs: []string{"X3"}})
	}
	p.Parties = append(p.Parties,
		Party{ID: "landed", Count: 3, Fare: 900, Legs: []string{"Z9", "X3"}},
		Party{ID: "gone", Count: 7, Fare: 2100, Legs: []string{"Z9"}},
		Party{ID: "nobody", Count: 0, Legs: []string{"X1"}})
	if got := paxIn(p); got != 190 {
		t.Fatalf("the problem has %d passengers, want 190", got)
	}
	whole := func(pl *Plan, name string) {
		t.Helper()
		for _, c := range []struct {
			name string
			c    Counts
		}{{"under the plan", pl.Count}, {"with no move", pl.BeforeCount}} {
			if c.c.Passengers != 183 || c.c.Kept+c.c.Moved+c.c.NoSeat != 183 {
				t.Errorf("%s, %s: %d passengers of whom %d are kept, %d moved and %d have no seat: want 183 in all", name, c.name, c.c.Passengers, c.c.Kept, c.c.Moved, c.c.NoSeat)
			}
		}
		if pl.Out != 2 || pl.OutPassengers != 7 || pl.Count.Passengers+pl.OutPassengers != paxIn(p) {
			t.Errorf("%s: %d parties with %d passengers are not in the day, want 2 with 7, and the day and they have %d passengers of the %d of the problem", name, pl.Out, pl.OutPassengers, pl.Count.Passengers+pl.OutPassengers, paxIn(p))
		}
		if b := pl.BeforeCount; b.Kept != 143 || b.NoSeat != 40 || b.Moved != 0 {
			t.Errorf("%s, with no move: %d kept, %d moved, %d with no seat: want 143, 0 and 40", name, b.Kept, b.Moved, b.NoSeat)
		}
	}
	pl := Solve(p, Options{})
	whole(pl, "the plan")
	if c := pl.Count; c.Kept != 123 || c.Moved != 60 || c.NoSeat != 0 {
		t.Errorf("under the plan: %d kept, %d moved, %d with no seat: want 123, 60 and 0", c.Kept, c.Moved, c.NoSeat)
	}
	short := Solve(p, Options{Limit: time.Nanosecond})
	whole(short, "the plan of a search that its limit stopped")
	if c := short.Count; !short.Stopped || c.Kept != 143 || c.Moved != 0 || c.NoSeat != 40 {
		t.Errorf("a limit of 1 nanosecond: stopped %v, %d kept, %d moved, %d with no seat: want the day with no move, 143, 0 and 40", short.Stopped, c.Kept, c.Moved, c.NoSeat)
	}
	if ev := Evaluate(p); ev.Count != pl.BeforeCount || ev.Out != 2 || ev.OutPassengers != 7 {
		t.Errorf("the day as it stands: %+v, %d parties and %d passengers not in it: want %+v, 2 and 7", ev.Count, ev.Out, ev.OutPassengers, pl.BeforeCount)
	}

	// A day of a hub with 300 parties, whole and stopped: the sum holds.
	hub := hubDay(300, 7)
	for name, o := range map[string]Options{"with no limit": {MaxLookAhead: 20}, "stopped": {Limit: time.Nanosecond}} {
		pl := Solve(hub, o)
		if c := pl.Count; c.Passengers+pl.OutPassengers != paxIn(hub) || c.Kept+c.Moved+c.NoSeat != c.Passengers || c.Passengers == 0 {
			t.Errorf("the day of the hub, %s: the problem has %d passengers, the day %d and %d are not in it, of whom %d are kept, %d moved and %d have no seat", name, paxIn(hub), c.Passengers, pl.OutPassengers, c.Kept, c.Moved, c.NoSeat)
		}
	}
}
