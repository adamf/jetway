package recovery

import (
	"testing"
	"time"
)

// ferryDay is the day of TestTheFerries at the present minute 400, with 45
// minutes of notice and a turn of 30. N1 is at B and its flight F1 leaves A
// at 600 for C. N2 flies F2 from A to D at 480 and must end the day at A.
// A ferry takes 50 minutes from B to A and 55 from D to A. A cancelled
// flight costs 5,000.
func ferryDay() Problem {
	p := Problem{Now: 400, Turn: 30, FerryNotice: 45, Costs: handCosts,
		Block: func(from, to string) int {
			switch from + to {
			case "BA":
				return 50
			case "DA":
				return 55
			}
			return 0
		},
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "B", Must: "C"}, {Tail: "N2", Type: "T", At: "A", Must: "A"}},
		Flights: []Flight{
			{ID: "F1", From: "A", To: "C", Dep: 600, Arr: 700, Aircraft: "N1"},
			{ID: "F2", From: "A", To: "D", Dep: 480, Arr: 540, Aircraft: "N2"}}}
	p.Costs.Cancel = 5000
	return p
}

// ferryEdits is the ferries before a flight that a list of moves has.
func ferryEdits(cands [][]edit) int {
	n := 0
	for _, c := range cands {
		for _, e := range c {
			if e.kind == eFerry && e.val == 1 {
				n++
			}
		}
	}
	return n
}

// No pilots can come to N1 at B: the aircraft says so with FerryFrom under
// 0, and the plan has no ferry of it.
//
// By hand. F1 has no aircraft at A and does not fly: 5,000. N1 stays at B
// and must end at C: 3,000. N2 flies F2 to D and comes home as a ferry of
// 55 minutes: 1,000 + 55 x 20 = 2,100. The day costs 10,100. The other
// plans cost more. N2 can fly F1 after a ferry from D that leaves at 570
// and lands at 625: F1 leaves at 655, 40 minutes past the 15, 4,000, with
// 2,100 for the ferry, 500 for the change and 6,000 for 2 aircraft out of
// place, 12,600. With the field at 0 the day costs the 4,100 of
// TestTheFerries.
//
// N2 has the field under 0 too. It flies F2 first, so the field holds no
// more for it, and its ferry home flies.
func TestAnAircraftThatNoPilotsCanComeToFliesNoFerry(t *testing.T) {
	p := ferryDay()
	if pl := Solve(p, Options{}); pl.Cost.Total() != 4100 || pl.Count.Ferries != 2 || pl.Flights[0].Dep != 600 {
		t.Fatalf("with the field at 0 the plan costs %d with %d ferries and F1 leaves at %d: want 4100, 2 and 600", pl.Cost.Total(), pl.Count.Ferries, pl.Flights[0].Dep)
	}
	p.Aircraft[0].FerryFrom, p.Aircraft[1].FerryFrom = -1, -1
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 11000 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 10100 || c.Cancel != 5000 || c.AircraftOut != 3000 || c.Ferry != 2100 {
		t.Fatalf("the plan costs %d: %+v, want 10100 with 5000 for F1, 3000 for N1 at B and 2100 for the ferry home of N2", c.Total(), c)
	}
	if pl.Count.Ferries != 1 || !pl.Flights[0].Cancelled || pl.Flights[0].Why != "its aircraft is at another airport" {
		t.Fatalf("the plan has %d ferries and F1 is %+v: want 1 ferry, and F1 cancelled for its aircraft", pl.Count.Ferries, pl.Flights[0])
	}
	for _, mv := range pl.Moves {
		if mv.Kind == MoveFerry && mv.Aircraft == "N1" {
			t.Errorf("the plan has a ferry of N1, to which no pilots can come: %+v", mv)
		}
	}
	if home := moveOf(t, pl, MoveFerry, ""); home.Aircraft != "N2" || home.From != "D" || home.To != "A" || home.Cost != 2100 {
		t.Errorf("the ferry home of N2 is %+v", home)
	}
	// The search offers no ferry of N1: none before F1, none for F2 with the
	// 2 aircraft changed, and none to the airport where N1 must end. It
	// offers the ferry home of N2, which flies F2 first.
	m := build(&p)
	s := newSearch(m, Options{}, time.Now())
	for f := range m.fl {
		if n := ferryEdits(s.moves(int32(f))); n != 0 {
			t.Errorf("the search offers %d ferries for %s with N1 where no pilots come", n, p.Flights[m.fl[f].in].ID)
		}
	}
	if h := s.homes(); len(h) != 1 || h[0][0].i != 1 {
		t.Errorf("the search offers the ferries home %+v: want 1, of N2", h)
	}
	// With the field at 0 the search offers the ferry of N1 for F1, and 2
	// ferries home.
	q := ferryDay()
	m = build(&q)
	s = newSearch(m, Options{}, time.Now())
	if n, h := ferryEdits(s.moves(1)), s.homes(); n != 1 || len(h) != 2 {
		t.Errorf("with the field at 0 the search offers %d ferries for F1 and %d ferries home: want 1 and 2", n, len(h))
	}
}

// 2 aircraft change their flights, and the one that is away comes as a
// ferry for the flights that it takes. N1 is at D, and its flight F1
// leaves O at 420. N2 is at O for F21, which leaves O at 480. The present
// minute is 300, and a ferry from D to O takes 120 minutes.
//
// By hand, with the field at 0. N2 flies F1 on time. N1 leaves D at 345,
// lands at 465 and is ready at 495: F21 leaves 15 minutes late, which
// costs nothing. The ferry costs 1,000 + 120 x 20 = 3,400 and the 2
// changes 1,000: 4,400. A ferry for F1 with no change has F1 at 495, 75
// minutes late: 6,000 and 3,400.
//
// With no pilots for N1 at D, 1 of the 2 flights has no aircraft. F1
// cancelled costs 5,000. F21 cancelled, with N2 on F1, costs 5,500. The
// plan is the day with no move, and the search offers no ferry.
func TestAnAircraftWithNoPilotsTakesNoFlightsThatNeedAFerry(t *testing.T) {
	p := Problem{Now: 300, Turn: 30, FerryNotice: 45, Costs: handCosts,
		Block: func(from, to string) int {
			if from+to == "DO" {
				return 120
			}
			return 0
		},
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "D"}, {Tail: "N2", Type: "T", At: "O"}},
		Flights: []Flight{
			{ID: "F1", From: "O", To: "B", Dep: 420, Arr: 540, Aircraft: "N1"},
			{ID: "F21", From: "O", To: "D", Dep: 480, Arr: 600, Aircraft: "N2"}}}
	p.Costs.Cancel = 5000
	pl := Solve(p, Options{})
	if c := pl.Cost; c.Total() != 4400 || c.Ferry != 3400 || c.Swap != 1000 || pl.Flights[0].Aircraft != "N2" || pl.Flights[1].Aircraft != "N1" || pl.Flights[1].Dep != 495 {
		t.Fatalf("with the field at 0 the plan costs %d: %+v, flights %+v: want 4400, with N2 on F1 and N1 on F21 at 495", c.Total(), c, pl.Flights)
	}
	m := build(&p)
	if n := ferryEdits(newSearch(m, Options{}, time.Now()).moves(0)); n != 2 {
		t.Errorf("with the field at 0 the search offers %d ferries for F1: want 2, one with no change and one with the 2 aircraft changed", n)
	}
	p.Aircraft[0].FerryFrom = -1
	pl = Solve(p, Options{})
	if c := pl.Cost; c.Total() != 5000 || c.Cancel != 5000 || pl.Count.Ferries != 0 || !pl.Flights[0].Cancelled || pl.Flights[1].Cancelled || pl.Flights[1].Aircraft != "N2" {
		t.Fatalf("with no pilots for N1 the plan costs %d: %+v, flights %+v: want 5000, F1 cancelled and F21 with N2", c.Total(), c, pl.Flights)
	}
	m = build(&p)
	if n := ferryEdits(newSearch(m, Options{}, time.Now()).moves(0)); n != 0 {
		t.Errorf("with no pilots for N1 the search offers %d ferries for F1: want none", n)
	}
}

// The pilots of N1 are with it at B from the minute 560, which is later
// than the notice: the ferry leaves then.
//
// By hand. The ferry leaves B at 560 and lands at 610: 1,000 + 50 x 20 =
// 2,000. N1 is ready at 640 and F1 leaves 40 minutes late: 25 x 100 =
// 2,500. The ferry home of N2 costs 2,100. The day costs 6,600, where the
// day with F1 cancelled costs 10,100.
//
// A minute that is the notice, 445, gives the day of the field at 0. A
// minute before the present is the present: with F1 at 470 the ferry
// leaves at 400 and not at 300, N1 is ready at 480, and F1 leaves at 480.
func TestAFerryLeavesWhenItsPilotsAreWithTheAircraft(t *testing.T) {
	p := ferryDay()
	p.Aircraft[0].FerryFrom = 560
	pl := Solve(p, Options{})
	if c := pl.Cost; c.Total() != 6600 || c.Ferry != 4100 || c.Delay != 2500 {
		t.Fatalf("the plan costs %d: %+v, want 6600 with 4100 for 2 ferries and 2500 for the delay of F1", c.Total(), c)
	}
	if f1 := pl.Flights[0]; f1.Dep != 640 || f1.Delay != 40 || f1.Aircraft != "N1" {
		t.Fatalf("F1 in the plan is %+v: want N1 at 640, 40 minutes late", f1)
	}
	if in := moveOf(t, pl, MoveFerry, "F1"); in.From != "B" || in.Minutes != 50 || in.Cost != 2000 {
		t.Errorf("the ferry for F1 is %+v", in)
	}
	p.Aircraft[0].FerryFrom = 445
	if pl := Solve(p, Options{}); pl.Cost.Total() != 4100 || pl.Flights[0].Dep != 600 {
		t.Errorf("with the pilots there at the notice the plan costs %d and F1 leaves at %d: want 4100 and 600", pl.Cost.Total(), pl.Flights[0].Dep)
	}
	p.Aircraft[0].FerryFrom = 300
	p.Flights[0].Dep, p.Flights[0].Arr = 470, 570
	if pl := Solve(p, Options{}); pl.Flights[0].Cancelled || pl.Flights[0].Dep != 480 {
		t.Errorf("with the pilots there before the present F1 is %+v: want it at 480, after a ferry that leaves at the present", pl.Flights[0])
	}
}

// The ferry at the end of the day, of an aircraft that has flown nothing.
// N5 is at D and must be at A. The day ends at 1440, and the ferry takes
// 55 minutes.
//
// By hand. With the field at 0 the ferry leaves at 445: 1,000 + 55 x 20 =
// 2,100. With no pilots, N5 stays at D: 3,000. With pilots from 1385 the
// ferry lands at 1440, which is in the day: 2,100. With pilots from 1386
// it would land at 1441, and it does not fly: 3,000.
func TestTheFerryHomeWaitsForItsPilots(t *testing.T) {
	p := Problem{Now: 400, End: 1440, Turn: 30, FerryNotice: 45, Costs: handCosts, Block: func(from, to string) int { return 55 },
		Aircraft: []Aircraft{{Tail: "N5", Type: "T", At: "D", Must: "A"}, {Tail: "N6", Type: "T", At: "A"}},
		Flights:  []Flight{{ID: "G", From: "A", To: "B", Dep: 600, Arr: 660, Aircraft: "N6"}}}
	for _, c := range []struct {
		from, ferries int
		cost          int64
	}{{0, 1, 2100}, {-1, 0, 3000}, {1385, 1, 2100}, {1386, 0, 3000}} {
		p.Aircraft[0].FerryFrom = c.from
		pl := Solve(p, Options{})
		if pl.Count.Ferries != c.ferries || pl.Cost.Total() != c.cost {
			t.Errorf("with the field at %d the plan has %d ferries and costs %d: want %d and %d", c.from, pl.Count.Ferries, pl.Cost.Total(), c.ferries, c.cost)
		}
	}
}

// An aircraft at another airport that could come as a ferry and take the
// flight. N3 is at E, 40 minutes from A, and the pilots of N1 are with it
// at B only from 560.
//
// By hand. N3 comes: the ferry leaves at 445 and lands at 485, 1,000 + 40
// x 20 = 1,800, F1 is on time, and the change of aircraft costs 500:
// 2,300. With no pilots for N3 the plan is the ferry of N1 at 560: 2,000,
// and F1 leaves at 640, 2,500. The day costs 4,500, and the search does
// not offer N3.
func TestTheSearchOffersNoFerryOfAnotherAircraftWithNoPilots(t *testing.T) {
	p := Problem{Now: 400, Turn: 30, FerryNotice: 45, Costs: handCosts,
		Block: func(from, to string) int {
			switch from + to {
			case "BA":
				return 50
			case "EA":
				return 40
			}
			return 0
		},
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "B", FerryFrom: 560}, {Tail: "N3", Type: "T", At: "E"}},
		Flights:  []Flight{{ID: "F1", From: "A", To: "C", Dep: 600, Arr: 700, Aircraft: "N1"}}}
	p.Costs.Cancel = 5000
	pl := Solve(p, Options{})
	if c := pl.Cost; c.Total() != 2300 || c.Ferry != 1800 || c.Swap != 500 || pl.Flights[0].Aircraft != "N3" || pl.Flights[0].Dep != 600 {
		t.Fatalf("with pilots for N3 the plan costs %d: %+v, F1 %+v: want 2300 with N3 on time", c.Total(), c, pl.Flights[0])
	}
	m := build(&p)
	with := ferryEdits(newSearch(m, Options{}, time.Now()).moves(0))
	p.Aircraft[1].FerryFrom = -1
	pl = Solve(p, Options{})
	if c := pl.Cost; c.Total() != 4500 || c.Ferry != 2000 || c.Delay != 2500 || pl.Flights[0].Aircraft != "N1" || pl.Flights[0].Dep != 640 {
		t.Fatalf("with no pilots for N3 the plan costs %d: %+v, F1 %+v: want 4500 with N1 at 640", c.Total(), c, pl.Flights[0])
	}
	m = build(&p)
	if n := ferryEdits(newSearch(m, Options{}, time.Now()).moves(0)); n != 1 || with <= 1 {
		t.Errorf("the search offers %d ferries for F1 with no pilots for N3, and %d with them: want 1, the ferry of N1, and more", n, with)
	}
}

// The simulation holds a ferry to its pilots itself, with the decision of
// a ferry made by hand and no search. In the day of ferryDay, F1 does not
// fly with a ferry of N1 to which no pilots come. With the pilots there
// from 560 the ferry leaves B at 560 and lands at 610, and F1 leaves at
// 640. The ferry home of N5 does not fly with no pilots, and leaves at
// 1385 with pilots from then.
func TestTheSimulationHoldsAFerryToItsPilotsItself(t *testing.T) {
	p := ferryDay()
	p.Aircraft[0].FerryFrom = -1
	s := newSearch(build(&p), Options{}, time.Now())
	s.d.ferry[1] = true
	s.commit()
	if s.base.fly[1] || s.base.why[1] != whyNoAircraft || s.base.cnt.Ferries != 0 {
		t.Errorf("F1 flies after a ferry of N1 with no pilots: fly %v, why %d, %d ferries", s.base.fly[1], s.base.why[1], s.base.cnt.Ferries)
	}
	p.Aircraft[0].FerryFrom = 560
	s = newSearch(build(&p), Options{}, time.Now())
	s.d.ferry[1] = true
	s.commit()
	if fe := s.base.ferries; !s.base.fly[1] || s.base.dep[1] != 640 || len(fe) != 1 || fe[0].dep != 560 || fe[0].arr != 610 {
		t.Errorf("with pilots from 560 F1 leaves at %d after the ferries %+v: want 640, after a ferry from 560 to 610", s.base.dep[1], fe)
	}
	h := Problem{Now: 400, End: 1440, Turn: 30, FerryNotice: 45, Costs: handCosts, Block: func(from, to string) int { return 55 },
		Aircraft: []Aircraft{{Tail: "N5", Type: "T", At: "D", Must: "A", FerryFrom: -1}}}
	s = newSearch(build(&h), Options{}, time.Now())
	s.d.home[0] = true
	s.commit()
	if s.base.cnt.Ferries != 0 || s.base.bill.AircraftOut != 3000 {
		t.Errorf("N5 has %d ferries home with no pilots, and %d for the morning: want none and 3000", s.base.cnt.Ferries, s.base.bill.AircraftOut)
	}
	h.Aircraft[0].FerryFrom = 1385
	s = newSearch(build(&h), Options{}, time.Now())
	s.d.home[0] = true
	s.commit()
	if fe := s.base.ferries; len(fe) != 1 || fe[0].dep != 1385 || fe[0].arr != 1440 || s.base.bill.AircraftOut != 0 {
		t.Errorf("with pilots from 1385 the ferries home of N5 are %+v: want 1, from 1385 to 1440", fe)
	}
	// An aircraft with no pilots that flies a flight later in the day has
	// no ferry before it. N1 is at B. F1 leaves A at 600, and F3 leaves B
	// at 800 with N1: the search offers no ferry of N1 for F1.
	p = ferryDay()
	p.Aircraft[0].FerryFrom = -1
	p.Flights = append(p.Flights, Flight{ID: "F3", From: "B", To: "C", Dep: 800, Arr: 900, Aircraft: "N1"})
	s = newSearch(build(&p), Options{}, time.Now())
	if n := ferryEdits(s.moves(1)); !s.base.fly[2] || n != 0 {
		t.Errorf("F3 flies: %v, and the search offers %d ferries of N1 for F1: want true and none", s.base.fly[2], n)
	}
}

// rideDay is the day of ferryDay with a flight that brings the pilots of
// N1 to B: R leaves A at 450 with N4, of another type, and lands at B at
// 500. A crew that rides is ready 20 minutes after it lands. F1 leaves A
// at 590.
func rideDay() Problem {
	p := ferryDay()
	p.Sit = 20
	p.Aircraft[0].FerryRide = "R"
	p.Aircraft = append(p.Aircraft, Aircraft{Tail: "N4", Type: "T9", At: "A"})
	p.Flights[0].Dep, p.Flights[0].Arr = 590, 690
	p.Flights = append(p.Flights, Flight{ID: "R", From: "A", To: "B", Dep: 450, Arr: 500, Aircraft: "N4"})
	return p
}

// The pilots of a ferry ride a flight of the problem to the aircraft, and
// the ferry leaves after that flight lands in the plan.
//
// By hand. R lands at 500 and the pilots are ready at 520. The ferry
// leaves B at 520 and lands at 570: 2,000. N1 is ready at 600, and F1
// leaves 10 minutes late, which costs nothing. With the ferry home of N2,
// 2,100, the day costs 4,100.
//
// R has a slot at 470. It leaves 20 minutes late, 5 x 100 = 500, and lands
// at 520. The ferry leaves at 540 and lands at 590, N1 is ready at 620,
// and F1 leaves 30 minutes late: 15 x 100 = 1,500. The day costs 500 +
// 1,500 + 2,000 + 2,100 = 6,100.
//
// The pilots are with N1 no earlier than 560, and R is on time. The ferry
// leaves at 560 and lands at 610, and F1 leaves at 640, 50 minutes late:
// 35 x 100 = 3,500. The day costs 3,500 + 2,000 + 2,100 = 7,600.
//
// R does not fly: N4 is at Z, and no ferry flies from Z. R costs 5,000. No
// pilots come to N1, F1 does not fly, 5,000, and N1 stays at B, 3,000.
// With the ferry home of N2 the day costs 15,100.
//
// The flight that the pilots ride is F1, the flight that the ferry is for.
// F1 waits for the ferry and the ferry waits for F1: F1 does not fly, and
// the day costs 5,000 + 3,000 + 2,100 = 10,100. A name that is no flight
// of the problem gives the same day, and the search offers no ferry.
func TestThePilotsOfAFerryRideAFlightOfThePlan(t *testing.T) {
	p := rideDay()
	pl := Solve(p, Options{})
	if pl.Cost.Total() != 4100 || pl.Cost.Ferry != 4100 || pl.Flights[0].Dep != 600 {
		t.Fatalf("with the ride on time the plan costs %d and F1 leaves at %d: want 4100 and 600", pl.Cost.Total(), pl.Flights[0].Dep)
	}
	p.Flights[2].Earliest = 470
	if pl := Solve(p, Options{}); pl.Cost.Total() != 6100 || pl.Cost.Delay != 2000 || pl.Flights[0].Dep != 620 {
		t.Errorf("with the ride 20 minutes late the plan costs %d, of it %d for delay, and F1 leaves at %d: want 6100, 2000 and 620", pl.Cost.Total(), pl.Cost.Delay, pl.Flights[0].Dep)
	}
	p = rideDay()
	p.Aircraft[0].FerryFrom = 560
	if pl := Solve(p, Options{}); pl.Cost.Total() != 7600 || pl.Flights[0].Dep != 640 {
		t.Errorf("with the pilots there no earlier than 560 the plan costs %d and F1 leaves at %d: want 7600 and 640", pl.Cost.Total(), pl.Flights[0].Dep)
	}
	p = rideDay()
	p.Aircraft[2].At = "Z"
	if pl := Solve(p, Options{}); pl.Cost.Total() != 15100 || pl.Cost.Cancel != 10000 || pl.Count.Ferries != 1 || !pl.Flights[0].Cancelled {
		t.Errorf("with a ride that does not fly the plan costs %d with %d ferries: %+v, want 15100 and the 1 ferry home of N2", pl.Cost.Total(), pl.Count.Ferries, pl.Cost)
	}
	for _, ride := range []string{"F1", "X9"} {
		p = rideDay()
		p.Aircraft[0].FerryRide = ride
		if pl := Solve(p, Options{}); pl.Cost.Total() != 10100 || pl.Count.Ferries != 1 || !pl.Flights[0].Cancelled {
			t.Errorf("with the ride %s the plan costs %d with %d ferries, and F1 is %+v: want 10100, the 1 ferry home of N2, and F1 cancelled", ride, pl.Cost.Total(), pl.Count.Ferries, pl.Flights[0])
		}
		m := build(&p)
		want := map[string]int{"F1": 1, "X9": 0}[ride]
		if n := ferryEdits(newSearch(m, Options{}, time.Now()).moves(2)); n != want {
			t.Errorf("with the ride %s the search offers %d ferries for F1, want %d", ride, n, want)
		}
	}
	// The simulation alone, with the decision of the ferry made by hand. A
	// flight that leaves after F1 is no ride for the ferry of F1: it is not
	// flown when F1 is. The second pass has the times of the first, and
	// does not read them.
	p = rideDay()
	p.Flights[2].Dep, p.Flights[2].Arr = 650, 700
	s := newSearch(build(&p), Options{}, time.Now())
	s.d.ferry[1] = true
	s.commit()
	s.commit()
	if s.base.fly[1] || s.base.cnt.Ferries != 0 || !s.base.fly[2] {
		t.Errorf("F1 flies after a ferry whose pilots ride a later flight: fly %v, %d ferries, and the ride flies %v", s.base.fly[1], s.base.cnt.Ferries, s.base.fly[2])
	}
}
