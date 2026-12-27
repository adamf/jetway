package recovery

import (
	"testing"
	"time"
)

// The edges of the costs and of the limits, each by hand.
func TestTheEdgesOfTheCostsAndTheLimits(t *testing.T) {
	// A flight that leaves 15 minutes late is inside the 15 minutes of
	// grace and costs nothing. At 16 minutes it costs 1 minute.
	one := func(earliest int) Problem {
		return Problem{Turn: 30, Costs: handCosts, Aircraft: []Aircraft{{Tail: "N1", Type: "T", Cabins: []int{50}, At: "A"}},
			Flights: []Flight{{ID: "F", From: "A", To: "H", Dep: 480, Arr: 540, Earliest: earliest, Aircraft: "N1"}},
			Parties: []Party{{ID: "p", Count: 10, Fare: 1000, Legs: []string{"F"}}}}
	}
	p := one(495)
	p.Costs.Cancel = 1 << 40
	if pl := Evaluate(p); pl.Cost.Delay != 0 || pl.Count.Late != 0 || pl.Count.DelayMin != 15 || pl.Cost.PaxDelay != 150 {
		t.Errorf("15 minutes late: delay %d, late %d, %d minutes, passengers %d: want 0, 0, 15 and 150", pl.Cost.Delay, pl.Count.Late, pl.Count.DelayMin, pl.Cost.PaxDelay)
	}
	p = one(496)
	if pl := Evaluate(p); pl.Cost.Delay != 100 || pl.Count.Late != 1 {
		t.Errorf("16 minutes late: delay %d, late %d: want 100 and 1", pl.Cost.Delay, pl.Count.Late)
	}
	// A passenger who lands 180 minutes late has the cost of the step at
	// 180 minutes, and one who lands 179 minutes late does not.
	p = one(660)
	if pl := Evaluate(p); pl.Cost.PaxLate != 10*100 || pl.Cost.PaxDelay != 10*180 {
		t.Errorf("180 minutes late: the step costs %d and the minutes %d: want 1000 and 1800", pl.Cost.PaxLate, pl.Cost.PaxDelay)
	}
	p = one(659)
	if pl := Evaluate(p); pl.Cost.PaxLate != 0 {
		t.Errorf("179 minutes late: the step costs %d, want 0", pl.Cost.PaxLate)
	}
	// A flight that lands at the last minute of the day flies, and one
	// that lands 1 minute later does not. The same for the last minute at
	// which its aircraft may be in the air.
	p = one(0)
	p.End = 540
	if pl := Evaluate(p); pl.Flights[0].Cancelled {
		t.Error("a flight that lands at the day's last minute does not fly")
	}
	p.End = 539
	if pl := Evaluate(p); !pl.Flights[0].Cancelled || pl.Flights[0].Why != "the airports do not take it today" {
		t.Errorf("a flight that lands after the day's last minute: %+v", pl.Flights[0])
	}
	p = one(0)
	p.Aircraft[0].Until = 540
	if pl := Evaluate(p); pl.Flights[0].Cancelled {
		t.Error("a flight that lands at the last minute of its aircraft does not fly")
	}
	p.Aircraft[0].Until = 539
	if pl := Evaluate(p); !pl.Flights[0].Cancelled || pl.Flights[0].Why != "its aircraft may not fly it" {
		t.Errorf("a flight that lands after the last minute of its aircraft: %+v", pl.Flights[0])
	}
	// The bound has the cancelled flight where that costs less than the
	// delay that the airports force: 2,000, and not 145 x 100.
	p = one(0)
	p.Airports = map[string]Airport{"H": {Closed: []Window{{500, 700}}}}
	if pl := Evaluate(p); pl.Bound != 2000 {
		t.Errorf("the bound is %d, want 2000", pl.Bound)
	}
	// The weights: the passengers by 2, the day's flying by 3 and the next
	// morning by 5.
	w := Costs{DelayMinute: 10, Cancel: 100, PaxMinute: 1, Late: []Step{{120, 7}}, Misconnect: 2, Moved: 3, NoSeat: 4, FareLost: 0.25, Ferry: 5, FerryMinute: 6, Spare: 7, Swap: 8,
		Reserve: 9, Position: 10, CrewSwap: 11, AircraftOut: 12, CrewOut: 13}.Weigh(2, 3, 5)
	want := Costs{DelayMinute: 30, Cancel: 300, PaxMinute: 2, Late: []Step{{120, 14}}, Misconnect: 4, Moved: 6, NoSeat: 8, FareLost: 0.5, Ferry: 15, FerryMinute: 18, Spare: 21, Swap: 24,
		Reserve: 27, Position: 30, CrewSwap: 33, AircraftOut: 60, CrewOut: 65}
	if w.Late[0] != want.Late[0] {
		t.Errorf("the step of the weighed costs is %+v, want %+v", w.Late[0], want.Late[0])
	}
	w.Late, want.Late = nil, nil
	if w.DelayMinute != want.DelayMinute || w.Cancel != want.Cancel || w.PaxMinute != want.PaxMinute || w.Misconnect != want.Misconnect || w.Moved != want.Moved || w.NoSeat != want.NoSeat ||
		w.FareLost != want.FareLost || w.Ferry != want.Ferry || w.FerryMinute != want.FerryMinute || w.Spare != want.Spare || w.Swap != want.Swap || w.Reserve != want.Reserve ||
		w.Position != want.Position || w.CrewSwap != want.CrewSwap || w.AircraftOut != want.AircraftOut || w.CrewOut != want.CrewOut {
		t.Errorf("the weighed costs are %+v, want %+v", w, want)
	}
}

// What the simulation does with decisions that the search does not make.
func TestTheSimulationHoldsTheRulesItself(t *testing.T) {
	// A crew that is free at 520 cannot ride a flight that leaves at 500.
	p := crewDay("X")
	p.Legal = firstCrew(200)
	p.Crews[2].Free = 520
	m := build(&p)
	s := newSearch(m, Options{}, time.Now())
	f2, g := int32(2), int32(1)
	if p.Flights[m.fl[f2].in].ID != "F2" || p.Flights[m.fl[g].in].ID != "G" {
		t.Fatalf("the flights of the day are not in the order that the test takes")
	}
	s.d.cr[f2], s.d.ride[f2] = 2, g
	s.commit()
	if s.base.fly[f2] || s.base.why[f2] != whyNoCrew || s.base.cnt.Rides != 0 {
		t.Errorf("F2 flies with a crew that was not on the ride: why %d, rides %d", s.base.why[f2], s.base.cnt.Rides)
	}
	// An aircraft that a defect bars from a flight does not fly it.
	q := Problem{Turn: 30, Costs: handCosts, Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "A", Free: 5000}, {Tail: "N2", Type: "T", At: "A", Bars: func(f Flight) string { return "no" }}},
		Flights: []Flight{{ID: "X", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"}}}
	m = build(&q)
	s = newSearch(m, Options{}, time.Now())
	s.d.ac[0] = 1
	s.commit()
	if s.base.fly[0] || s.base.why[0] != whyBarred {
		t.Errorf("X flies with an aircraft that is barred from it: why %d", s.base.why[0])
	}
	// An aircraft that may not be in the air after 500 has no ferry home
	// that lands at 595.
	h := Problem{Now: 400, Turn: 30, FerryNotice: 45, Costs: handCosts, Block: func(from, to string) int { return 55 },
		Aircraft: []Aircraft{{Tail: "N2", Type: "T", At: "A", Must: "A", Until: 560}},
		Flights:  []Flight{{ID: "F2", From: "A", To: "D", Dep: 480, Arr: 540, Aircraft: "N2"}}}
	if pl := Solve(h, Options{}); pl.Count.Ferries != 0 || pl.Cost.AircraftOut != 3000 {
		t.Errorf("an aircraft with a limit at 560 has %d ferries home and %d for the morning: want none and 3000", pl.Count.Ferries, pl.Cost.AircraftOut)
	}
	h.Aircraft[0].Until = 625
	if pl := Solve(h, Options{}); pl.Count.Ferries != 1 || pl.Cost.AircraftOut != 0 {
		t.Errorf("an aircraft with a limit at 625 has %d ferries home, want 1: the ferry lands at 625", pl.Count.Ferries)
	}
	// A party that a full cabin leaves at its second flight did not miss a
	// connection. The second flight has 10 seats, 8 for a party of the
	// higher fare. The party of 2 flights has no seat today: 8 x 500 and
	// half of its fare of 800, and no 150 for a missed connection.
	c := Problem{Turn: 30, Connect: 30, Costs: handCosts,
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", Cabins: []int{50}, At: "A"}, {Tail: "N2", Type: "T", Cabins: []int{10}, At: "H"}},
		Flights:  []Flight{{ID: "F1", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"}, {ID: "F2", From: "H", To: "B", Dep: 600, Arr: 660, Aircraft: "N2"}},
		Parties:  []Party{{ID: "two", Count: 8, Fare: 800, Legs: []string{"F1", "F2"}}, {ID: "one", Count: 8, Fare: 8000, Legs: []string{"F2"}}}}
	if pl := Evaluate(c); pl.Cost.Misconnect != 0 || pl.Count.Missed != 0 || pl.Cost.NoSeat != 4000 || pl.Cost.FareLost != 400 || len(pl.Parties) != 1 || pl.Parties[0].ID != "two" || pl.Parties[0].Missed {
		t.Errorf("the party that the cabin leaves: %+v, costs %+v", pl.Parties, pl.Cost)
	}
	// The look-ahead stops at the number of moves that it may try.
	day := hubDay(300, 7)
	few, more := Solve(day, Options{MaxLookAhead: 1}), Solve(day, Options{MaxLookAhead: 8})
	if few.Evaluations >= more.Evaluations || few.Cost.Total() < more.Cost.Total() {
		t.Errorf("a look-ahead of 1 move worked out %d plans for %d, and one of 8 moves %d for %d", few.Evaluations, few.Cost.Total(), more.Evaluations, more.Cost.Total())
	}
}
