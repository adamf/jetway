package recovery

import (
	"fmt"
	"sort"
	"testing"
	"time"

	jc "github.com/adamf/jetway/pkg/crew"
)

// The costs of the hand-worked days.
var handCosts = Costs{DelayMinute: 100, Grace: 15, Cancel: 2000, PaxMinute: 1, Late: []Step{{180, 100}}, Misconnect: 150, Moved: 50, NoSeat: 500, FareLost: 0.5,
	Ferry: 1000, FerryMinute: 20, Swap: 500, Reserve: 1500, Position: 300, AircraftOut: 3000, CrewOut: 800}

func kinds(pl *Plan) map[string]int {
	out := map[string]int{}
	for _, mv := range pl.Moves {
		out[mv.Kind]++
	}
	return out
}

func moveOf(t *testing.T, pl *Plan, kind, flight string) Move {
	t.Helper()
	for _, mv := range pl.Moves {
		if mv.Kind == kind && mv.Flight == flight {
			return mv
		}
	}
	t.Fatalf("the plan has no move %s of %s: %+v", kind, flight, pl.Moves)
	return Move{}
}

// An aircraft comes 2 hours late to the hub, and its next flight waits
// for it. The plan gives that flight the aircraft that is at the hub.
//
// By hand, with 100 a minute past 15 minutes. With no move F1 leaves at
// 600, 120 minutes late: 105 x 100 = 10,500. It lands at 660, and F2
// leaves at 690, 90 minutes late: 75 x 100 = 7,500. The day costs 18,000.
// With the swap F2 has N2 and leaves on time. N1 is ready at 690 for F3,
// which leaves at 720. The day costs 10,500 and 2 changes of aircraft at
// 500: 11,500.
func TestALateAircraftAndASwap(t *testing.T) {
	p := Problem{Turn: 30, Costs: handCosts,
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "A", Free: 600}, {Tail: "N2", Type: "T", At: "H"}},
		Flights: []Flight{
			{ID: "F1", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"},
			{ID: "F2", From: "H", To: "B", Dep: 600, Arr: 660, Aircraft: "N1"},
			{ID: "F3", From: "H", To: "A", Dep: 720, Arr: 780, Aircraft: "N2"}}}
	// A cancelled flight costs more than its delay: with the 2,000 of the
	// other days the plan cancels F1 and F2, which have no passengers.
	p.Costs.Cancel = 20000
	pl := Solve(p, Options{})
	if got := pl.Before.Total(); got != 18000 || pl.Before.Delay != 18000 {
		t.Fatalf("the day with no move costs %d, of it %d for delay: want 18000", got, pl.Before.Delay)
	}
	if pl.BeforeCount.DelayMin != 210 || pl.BeforeCount.Late != 2 {
		t.Fatalf("the day with no move has %d minutes of delay on %d flights: want 210 on 2", pl.BeforeCount.DelayMin, pl.BeforeCount.Late)
	}
	if got := pl.Cost.Total(); got != 11500 || pl.Cost.Delay != 10500 || pl.Cost.Swap != 1000 {
		t.Fatalf("the plan costs %d (delay %d, swaps %d): want 11500, 10500 and 1000", got, pl.Cost.Delay, pl.Cost.Swap)
	}
	if mv := moveOf(t, pl, MoveSwap, "F2"); mv.Aircraft != "N2" || mv.Was != "N1" || mv.Saves != 6500 {
		t.Fatalf("the swap of F2 is %+v: want N2 for N1, and 6500 saved", mv)
	}
	if f2 := pl.Flights[1]; f2.Dep != 600 || f2.Delay != 0 || f2.Aircraft != "N2" {
		t.Fatalf("F2 in the plan is %+v", f2)
	}
	if pl.Bound != 0 {
		t.Fatalf("the bound is %d: no airport holds a flight, and it is 0", pl.Bound)
	}
}

// 2 flights leave A for the hub at the same time and 1 aircraft is there.
// X1 has 60 passengers for the hub. X2 has 40 who connect at the hub to 5
// flights. The day as it stands flies X1. The plan flies X2 and says what
// each flight has.
//
// By hand. With no move X2 does not fly: 2,000. Its 5 parties of 8 have
// no seat today, because X1 is full and X3 lands at 660, after the 5
// flights left at 600: 40 x 500 = 20,000, and half of 5 fares of 2,400 =
// 6,000. The day costs 28,000. With N1 on X2, X1 does not fly: 2,000. Its
// 6 parties of 10 are moved, 60 at 50 = 3,000. X2 has 20 seats free, and
// 2 of the parties go on it and arrive on time. 4 go on X3 and arrive at
// 660 for 540, 120 minutes late: 40 x 120 x 1 = 4,800. The change of
// aircraft costs 500. The day costs 10,300.
func TestThePlanCountsThePassengersWhoConnect(t *testing.T) {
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
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 28000 || b.Cancel != 2000 || b.NoSeat != 20000 || b.FareLost != 6000 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if pl.BeforeCount.NoSeat != 40 || pl.BeforeCount.Cancelled != 1 {
		t.Fatalf("the day with no move: %+v", pl.BeforeCount)
	}
	if c := pl.Cost; c.Total() != 10300 || c.Cancel != 2000 || c.PaxDelay != 4800 || c.Moved != 3000 || c.Swap != 500 || c.NoSeat != 0 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	if pl.Count.NoSeat != 0 || pl.Count.Moved != 60 || pl.Count.PaxDelayMin != 4800 || pl.Count.Missed != 0 {
		t.Fatalf("the plan in numbers: %+v", pl.Count)
	}
	gone := moveOf(t, pl, MoveCancel, "X1")
	if gone.Passengers != 60 || gone.Connecting != 0 || !gone.Forced || gone.Cost != 9800 {
		t.Fatalf("the cancelled flight is %+v: want 60 passengers, none who connect, forced, and a cost of 9800", gone)
	}
	kept := moveOf(t, pl, MoveSwap, "X2")
	if kept.Passengers != 40 || kept.Connecting != 40 || kept.Aircraft != "N1" || kept.Saves != 17700 {
		t.Fatalf("the flight that the plan keeps is %+v: want 40 passengers who all connect, N1, and 17700 saved", kept)
	}
	if kept.Why != "the day then has 40 fewer passengers with no seat today, 60 more passengers moved, 4800 more minutes of delay of the passengers" {
		t.Fatalf("the plan says of the swap: %q", kept.Why)
	}
	if len(pl.Parties) != 6 || pl.Parties[0].Arrives != 540 || pl.Parties[0].Legs[0] != "X2" || pl.Parties[2].Arrives != 660 || pl.Parties[2].Late != 120 || pl.Parties[2].Legs[0] != "X3" || pl.Parties[2].At != "X1" {
		t.Fatalf("the parties that the plan moves: %+v", pl.Parties)
	}
}

// firstCrew is a limit of the duty of the crew K1, in minutes. Each other
// crew may be on duty for 400 minutes.
func firstCrew(limit int) Legal {
	return func(c *Crew, report int, legs []Leg) bool {
		if c.ID != "K1" {
			return Limits{Duty: 400}.Legal()(c, report, legs)
		}
		return Limits{Duty: limit}.Legal()(c, report, legs)
	}
}

// crewDay is a day of 1 aircraft and 1 crew: A to the hub and back. A
// slot holds the first flight to 660, and the crew is then over its
// limit for the second. where is the airport of the reserve crew.
func crewDay(where string) Problem {
	p := Problem{Turn: 30, Sit: 30, ReportLead: 60, Costs: handCosts, Legal: firstCrew(300),
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", At: "A"}, {Tail: "N9", Type: "T9", At: "X"}},
		Crews:    []Crew{{ID: "K1", At: "A", Must: "A"}, {ID: "K9", At: "X", Types: []string{"T9"}}, {ID: "R1", At: where, Reserve: true}},
		Flights: []Flight{
			{ID: "F1", From: "A", To: "H", Dep: 480, Arr: 540, Earliest: 660, Aircraft: "N1", Crew: "K1"},
			{ID: "F2", From: "H", To: "A", Dep: 600, Arr: 660, Aircraft: "N1", Crew: "K1"},
			{ID: "G", From: "X", To: "H", Dep: 500, Arr: 560, Aircraft: "N9", Crew: "K9"}}}
	p.Costs.Cancel = 5000
	p.Costs.DelayMinute = 10
	return p
}

// A crew that is over its limit, and a reserve at the station.
//
// By hand, with 10 a minute past 15 minutes. F1 leaves at 660, 180
// minutes late: 165 x 10 = 1,650. It lands at 720. The crew began at 600,
// an hour before it left, and may be on duty for 300 minutes, to 900. F2
// leaves at 750 and lands at 810: the duty is 210 minutes, which is
// legal. So the limit is set to 200 in this test: F2 then does not fly,
// 5,000, and the crew ends the day at the hub and not at A, 800. The day
// costs 7,450. With the reserve, F2 leaves at 750, 150 minutes late: 135
// x 10 = 1,350. The reserve costs 1,500 and the first crew is still out
// of place. The day costs 1,650 + 1,350 + 1,500 + 800 = 5,300.
func TestACrewOverItsLimitAndAReserve(t *testing.T) {
	p := crewDay("H")
	p.Legal = firstCrew(200)
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 7450 || b.Delay != 1650 || b.Cancel != 5000 || b.CrewOut != 800 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 5300 || c.Delay != 3000 || c.Reserve != 1500 || c.CrewOut != 800 || c.Cancel != 0 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	if mv := moveOf(t, pl, MoveReserve, "F2"); mv.Crew != "R1" || mv.WasCrew != "K1" {
		t.Fatalf("the reserve's move is %+v", mv)
	}
	if pl.Count.Reserves != 1 || pl.Count.CrewOut != 1 || pl.Flights[1].Dep != 750 {
		t.Fatalf("the plan in numbers: %+v, and F2 leaves at %d", pl.Count, pl.Flights[1].Dep)
	}
	// A carrier whose crews keep their flights has no reserve for F2.
	p.FixedCrews = true
	if pl := Solve(p, Options{}); pl.Cost.Total() != 7450 || pl.Count.Reserves != 0 || !pl.Flights[1].Cancelled || pl.Flights[1].Why != "its crew is over its limits" {
		t.Fatalf("with the crews fixed the plan costs %d with %d reserves, and F2 is %+v: want 7450, none, and cancelled for its crew", pl.Cost.Total(), pl.Count.Reserves, pl.Flights[1])
	}
	p.FixedCrews = false
	// With a limit of 210 minutes the crew may fly F2, and the plan has no
	// move.
	p.Legal = firstCrew(210)
	if pl := Solve(p, Options{}); pl.Cost.Total() != 3000 || len(pl.Moves) != 0 {
		t.Fatalf("with the duty legal the plan costs %d and has %d moves: want 3000 and none", pl.Cost.Total(), len(pl.Moves))
	}
}

// The reserve is at X, and the flight G brings it to the hub at 560. The
// plan costs the 5,300 of the day with a reserve at the hub, and 300 for
// the ride. The reserve begins its duty at 440, an hour before G leaves,
// and ends it at 810: 370 minutes, under its limit of 400. The ride is in
// the duty.
func TestAReserveRidesAFlightToTheStation(t *testing.T) {
	p := crewDay("X")
	p.Legal = firstCrew(200)
	pl := Solve(p, Options{})
	if c := pl.Cost; c.Total() != 5600 || c.Position != 300 || c.Reserve != 1500 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	mv := moveOf(t, pl, MovePosition, "F2")
	if mv.Crew != "R1" || mv.On != "G" || mv.From != "X" || mv.To != "H" {
		t.Fatalf("the ride is %+v", mv)
	}
	// A reserve that is free at 520 cannot be on G, which leaves at 500.
	p.Crews[2].Free = 520
	if pl := Solve(p, Options{}); pl.Cost.Total() != 7450 || pl.Count.Rides != 0 {
		t.Fatalf("with the reserve free after the ride left, the plan costs %d with %d rides: want 7450 and none", pl.Cost.Total(), pl.Count.Rides)
	}
}

// An aircraft that is at another airport than its flight, and an aircraft
// that ends the day away from the airport where it must be.
//
// By hand, at the present minute 400 and with 45 minutes of notice. N1 is
// at B and F1 leaves A at 600. The ferry leaves at 445 and lands at 495,
// 50 minutes: 1,000 + 50 x 20 = 2,000, where the cancelled flight costs
// 5,000. N1 is ready at 525 and F1 is on time. N2 flies F2 to D and must
// end at A: 3,000 when it does not. The ferry home takes 55 minutes:
// 1,000 + 55 x 20 = 2,100. The day costs 8,000 with no move and 4,100
// with the 2 ferries.
func TestTheFerries(t *testing.T) {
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
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 11000 || b.Cancel != 5000 || b.AircraftOut != 6000 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 4100 || c.Ferry != 4100 || c.AircraftOut != 0 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	if pl.Count.Ferries != 2 || pl.Flights[0].Dep != 600 {
		t.Fatalf("the plan has %d ferries and F1 leaves at %d", pl.Count.Ferries, pl.Flights[0].Dep)
	}
	in := moveOf(t, pl, MoveFerry, "F1")
	if in.From != "B" || in.To != "A" || in.Minutes != 50 || in.Cost != 2000 || in.Aircraft != "N1" {
		t.Fatalf("the ferry for F1 is %+v", in)
	}
	home := moveOf(t, pl, MoveFerry, "")
	if home.From != "D" || home.To != "A" || home.Minutes != 55 || home.Cost != 2100 {
		t.Fatalf("the ferry home is %+v", home)
	}
	// An aircraft whose limit ends at 480 may not be in the air at 495.
	p.Aircraft[0].Until = 480
	if pl := Solve(p, Options{}); pl.Count.Cancelled != 1 || pl.Count.Ferries != 1 {
		t.Fatalf("with a limit at 480 the plan has %d cancelled and %d ferries: want 1 and 1", pl.Count.Cancelled, pl.Count.Ferries)
	}
}

// What the airports cannot take: a closure, a night rule and a rate.
//
// By hand. The hub is closed from 500 to 700. F1 leaves A at 480 and
// would land at 540: it waits at its gate to land at 700, and leaves at
// 640, 160 minutes late: 145 x 100 = 14,500. No plan is cheaper than the
// airports allow, so the bound is 14,500 too. With a night rule at the
// hub from 690 and the day's end at 1440, the flight cannot land today:
// it is cancelled, 2,000, and its 30 passengers have no seat, 30 x 500 +
// half of 3,000. The bound has the flight and the least that a party
// costs when it is moved, 30 x 50.
func TestWhatTheAirportsDoNotTake(t *testing.T) {
	p := Problem{Turn: 30, Costs: handCosts,
		Airports: map[string]Airport{"H": {Closed: []Window{{500, 700}}}},
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", Cabins: []int{100}, At: "A"}},
		Flights:  []Flight{{ID: "F1", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"}},
		Parties:  []Party{{ID: "p", Count: 30, Fare: 3000, Legs: []string{"F1"}}}}
	p.Costs.Cancel = 50000
	pl := Solve(p, Options{})
	if pl.Flights[0].Dep != 640 || pl.Cost.Delay != 14500 || pl.Cost.PaxDelay != 30*160 || pl.Bound != 14500 {
		t.Fatalf("F1 leaves at %d, delay %d, passengers %d, bound %d: want 640, 14500, 4800 and 14500", pl.Flights[0].Dep, pl.Cost.Delay, pl.Cost.PaxDelay, pl.Bound)
	}
	p.Costs.Cancel = 2000
	p.End = 1440
	p.Airports = map[string]Airport{"H": {Closed: []Window{{500, 700}}, NoLanding: []Window{{690, 1500}}}}
	pl = Solve(p, Options{})
	if c := pl.Cost; !pl.Flights[0].Cancelled || pl.Flights[0].Why != "the airports do not take it today" || c.Cancel != 2000 || c.NoSeat != 15000 || c.FareLost != 1500 {
		t.Fatalf("with the night rule: %+v, %+v", pl.Flights[0], c)
	}
	if pl.Bound != 2000+30*50 {
		t.Fatalf("the bound is %d: want 3500", pl.Bound)
	}
	// A rate of 2 arrivals an hour from 480 to 720: the third flight of
	// the hour has the first place of the next hour, at 600, and leaves
	// 20 minutes late.
	q := Problem{Turn: 30, Costs: handCosts, Airports: map[string]Airport{"H": {Arrivals: []Rate{{480, 720, 2}}}}}
	for i, dep := range []int{480, 490, 480} {
		tail := fmt.Sprintf("N%d", i)
		q.Aircraft = append(q.Aircraft, Aircraft{Tail: tail, Type: "T", At: "A"})
		q.Flights = append(q.Flights, Flight{ID: fmt.Sprintf("R%d", i), From: "A", To: "H", Dep: dep, Arr: dep + 60, Aircraft: tail})
	}
	pl = Evaluate(q)
	if pl.Flights[0].Delay != 0 || pl.Flights[2].Delay != 0 || pl.Flights[1].Dep != 540 || pl.Flights[1].Delay != 50 {
		t.Fatalf("under the rate the flights leave at %d, %d and %d: want 480, 540 and 480", pl.Flights[0].Dep, pl.Flights[1].Dep, pl.Flights[2].Dep)
	}
}

// A swap of 2 types: the smaller aircraft has 70 seats in its second
// cabin, where the flight has 90 passengers, and leaves the 2 parties of
// the lowest fares. The larger aircraft is not free today.
//
// By hand. With no move the flight does not fly: 2,000, and its 98
// passengers have no seat: 98 x 500 = 49,000, and half of the fares of
// 4,000 and of 9 x 10 x (100 + 10 x i) for i from 0 to 8 = 12,600, which
// is 8,300. The day costs 59,300. With the smaller aircraft the flight
// flies. The parties b0 and b1 are left, 20 passengers with fares of
// 1,000 and 1,100: 20 x 500 = 10,000 and 1,050. The change of aircraft
// costs 500. The day costs 11,550.
func TestASmallerCabinLeavesThePartiesOfTheLowestFares(t *testing.T) {
	p := Problem{Turn: 30, End: 1440, Costs: handCosts, Substitute: func(aircraft, sold string) bool { return aircraft == "A319" && sold == "A321" },
		Aircraft: []Aircraft{{Tail: "N1", Type: "A321", Cabins: []int{10, 100}, At: "A", Free: 5000}, {Tail: "N2", Type: "A319", Cabins: []int{8, 70}, At: "A"}},
		Flights:  []Flight{{ID: "X", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"}},
		Parties:  []Party{{ID: "front", Count: 8, Fare: 4000, Cabin: 0, Legs: []string{"X"}}}}
	for i := 0; i < 9; i++ {
		p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("b%d", i), Count: 10, Fare: int64(10 * (100 + 10*i)), Cabin: 1, Legs: []string{"X"}})
	}
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 59300 || b.NoSeat != 49000 || b.FareLost != 8300 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 11550 || c.NoSeat != 10000 || c.FareLost != 1050 || c.Swap != 500 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	if len(pl.Parties) != 2 || pl.Parties[0].ID != "b0" || pl.Parties[1].ID != "b1" || pl.Parties[0].Arrives != -1 {
		t.Fatalf("the parties that the cabin leaves: %+v", pl.Parties)
	}
	if mv := moveOf(t, pl, MoveSwap, "X"); mv.Aircraft != "N2" || mv.Passengers != 98 {
		t.Fatalf("the swap is %+v", mv)
	}
	// An aircraft of a type that may not stand in is not used.
	p.Substitute = nil
	if pl := Solve(p, Options{}); pl.Cost.Total() != 59300 {
		t.Fatalf("with no type that may stand in, the plan costs %d: want 59300", pl.Cost.Total())
	}
	// A defect bars the smaller aircraft from the flight.
	p.Substitute = func(aircraft, sold string) bool { return true }
	p.Aircraft[1].Bars = func(f Flight) string { return "no flight over water" }
	if pl := Solve(p, Options{}); pl.Cost.Total() != 59300 {
		t.Fatalf("with the aircraft barred, the plan costs %d: want 59300", pl.Cost.Total())
	}
}

// A flight waits for the passengers of a late flight.
//
// By hand, with 1 a minute for a passenger and 100 a minute past 15 for a
// flight. F1 lands at 600, 60 minutes late, with 50 passengers for F2,
// which leaves at 600. They need 30 minutes: F2 must leave at 630. With
// no move they miss it, 50 x 150 = 7,500, and have no seat today, 50 x
// 500 + half of 5,000: 35,000 in all, and F1's delay is 45 x 100 = 4,500.
// The day costs 39,500. With the wait F2 leaves 30 minutes late: 15 x 100
// = 1,500, its 50 passengers land 30 minutes late: 1,500, and the 20
// passengers of F1 alone land 60 minutes late: 1,200 in both days.
func TestAFlightWaitsForPassengersWhoConnect(t *testing.T) {
	p := Problem{Turn: 30, Connect: 30, MaxHold: 45, Costs: handCosts,
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", Cabins: []int{100}, At: "A", Free: 540}, {Tail: "N2", Type: "T", Cabins: []int{100}, At: "H"}},
		Flights: []Flight{
			{ID: "F1", From: "A", To: "H", Dep: 480, Arr: 540, Aircraft: "N1"},
			{ID: "F2", From: "H", To: "B", Dep: 600, Arr: 660, Aircraft: "N2"}},
		Parties: []Party{{ID: "conn", Count: 50, Fare: 5000, Legs: []string{"F1", "F2"}}, {ID: "local", Count: 20, Fare: 1000, Legs: []string{"F1"}}}}
	// A passenger whose next flight is cancelled does not miss a
	// connection: with a cancelled flight at 2,000 the plan cancels F2
	// and the 7,500 are not charged.
	p.Costs.Cancel = 50000
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 40700 || b.Misconnect != 7500 || b.NoSeat != 25000 || b.FareLost != 2500 || b.Delay != 4500 || b.PaxDelay != 1200 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 4500+1500+1500+1200 || c.Misconnect != 0 || c.PaxDelay != 2700 {
		t.Fatalf("the plan costs %d: %+v", c.Total(), c)
	}
	if mv := moveOf(t, pl, MoveDelay, "F2"); mv.Minutes != 30 || mv.Connecting != 50 {
		t.Fatalf("the wait is %+v", mv)
	}
	if pl.Flights[0].Held != 0 || pl.Flights[1].Held != 630 {
		t.Fatalf("the plan holds F1 to %d and F2 to %d: want no hold and 630", pl.Flights[0].Held, pl.Flights[1].Held)
	}
	// A wait of 30 minutes is over a limit of 20, and the plan has none.
	p.MaxHold = 20
	if pl := Solve(p, Options{}); pl.Cost.Total() != 40700 {
		t.Fatalf("with a limit of 20 minutes the plan costs %d: want 40700", pl.Cost.Total())
	}
}

// A limit of time gives the best plan that the search has.
func TestALimitOfTimeGivesThePlanSoFar(t *testing.T) {
	p := hubDay(300, 7)
	whole := Solve(p, Options{MaxLookAhead: 20})
	short := Solve(p, Options{Limit: time.Nanosecond})
	if !short.Stopped || short.Steps != 0 || short.Cost.Total() != short.Before.Total() {
		t.Fatalf("a limit of 1 nanosecond: stopped %v, %d steps, cost %d of %d", short.Stopped, short.Steps, short.Cost.Total(), short.Before.Total())
	}
	if whole.Stopped || whole.Cost.Total() >= whole.Before.Total() {
		t.Fatalf("with no limit: stopped %v, cost %d of %d", whole.Stopped, whole.Cost.Total(), whole.Before.Total())
	}
	if again := Solve(p, Options{MaxLookAhead: 20}); again.Cost != whole.Cost || len(again.Moves) != len(whole.Moves) {
		t.Fatalf("the same problem has 2 plans: %d and %d", again.Cost.Total(), whole.Cost.Total())
	}
}

// The rules of the United States as the limits of a crew. Table B of 14
// CFR Part 117 gives a duty of 1 or 2 flight segments that begins from
// 0700 to 1159 a flight duty period of 14 hours, and Table A gives 9
// hours of flight time.
//
// By hand. The duty begins at 0700, minute 420. Its second leg lands at
// minute 1261, 14 hours and 1 minute later: the duty is legal only with
// the extension of 117.19. A ride before the first leg is in the duty and
// is no segment. 2 legs of 300 and 250 minutes are 550 minutes of flight
// time, over the 540 of Table A.
func TestTheRulesOfPart117AsLimits(t *testing.T) {
	day := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	legs := []Leg{{Flight: "A", Dep: 480, Arr: 600}, {Flight: "B", Dep: 1200, Arr: 1261}}
	if Rules(jc.Part117, day, 0, false)(nil, 420, legs) {
		t.Fatal("a duty of 14 hours and 1 minute is legal with no extension")
	}
	if !Rules(jc.Part117, day, 0, true)(nil, 420, legs) {
		t.Fatal("a duty of 14 hours and 1 minute is not legal with the extension")
	}
	legs[1].Arr = 1260
	if !Rules(jc.Part117, day, 0, false)(nil, 420, legs) {
		t.Fatal("a duty of 14 hours is not legal")
	}
	if Rules(jc.Part117, day, time.Minute, false)(nil, 420, legs) {
		t.Fatal("a duty of 14 hours and a release of 1 minute is legal with no extension")
	}
	ride := append([]Leg{{Flight: "R", Dep: 430, Arr: 470, Ride: true}}, legs...)
	if !Rules(jc.Part117, day, 0, false)(nil, 420, ride) {
		t.Fatal("a ride before the first leg makes the duty of 2 segments not legal")
	}
	long := []Leg{{Flight: "A", Dep: 480, Arr: 780}, {Flight: "B", Dep: 800, Arr: 1050}}
	if Rules(jc.Part117, day, 0, true)(nil, 420, long) {
		t.Fatal("550 minutes of flight time are legal")
	}
	long[1].Arr = 1040
	if !Rules(jc.Part117, day, 0, false)(nil, 420, long) {
		t.Fatal("540 minutes of flight time are not legal")
	}
	// The limits as numbers: 360 minutes of duty, 200 of flying and 2 legs.
	l := Limits{Duty: 360, Block: 200, Legs: 2}.Legal()
	two := []Leg{{Dep: 480, Arr: 580}, {Dep: 680, Arr: 780}}
	if !l(nil, 420, two) {
		t.Fatal("a duty at each limit is not legal")
	}
	for i, over := range [][]Leg{{{Dep: 480, Arr: 580}, {Dep: 681, Arr: 781}}, {{Dep: 480, Arr: 581}, {Dep: 680, Arr: 780}}, {{Dep: 480, Arr: 530}, {Dep: 540, Arr: 590}, {Dep: 600, Arr: 650}}} {
		if l(nil, 420, over) {
			t.Fatalf("duty %d is over a limit and is legal", i)
		}
	}
	if !l(nil, 420, append([]Leg{{Dep: 430, Arr: 470, Ride: true}}, two...)) {
		t.Fatal("a ride counts as a leg flown or as flight time")
	}
}

// A flight that waits for its own aircraft, which flies 2 other flights
// first, and the same flight when the day holds it already.
//
// N2 is at O and has 3 flights: F1 to B at 420, F21 to D at 480, and F2
// from B back to O at 600, in at 720. By hand, with 100 a minute past 15
// minutes and 50,000 for a cancelled flight. With no move the flights are
// flown in the order of their times. N2 is at B when F21 is to leave, and
// F21 does not fly: 50,000. The plan holds F21 to 750, the minute at which
// N2 has been at O for its 30 minutes. F21 is then flown after F2, 270
// minutes late: 255 x 100 = 25,500.
//
// A problem whose day holds F21 to 750 already has that day with no move:
// 25,500, and F21 flies at 750. F1 has left and has no hold, whatever the
// problem says: it is flown first, and F2 has its aircraft at B.
func TestAFlightThatIsHeldFliesAtThePlaceOfItsHold(t *testing.T) {
	p := Problem{Turn: 30, Costs: handCosts,
		Aircraft: []Aircraft{{Tail: "N2", Type: "T", At: "O"}},
		Flights: []Flight{
			{ID: "F1", From: "O", To: "B", Dep: 420, Arr: 540, Aircraft: "N2"},
			{ID: "F2", From: "B", To: "O", Dep: 600, Arr: 720, Aircraft: "N2"},
			{ID: "F21", From: "O", To: "D", Dep: 480, Arr: 600, Aircraft: "N2"}}}
	p.Costs.Cancel = 50000
	pl := Solve(p, Options{})
	if pl.Before.Total() != 50000 || pl.BeforeCount.Cancelled != 1 || pl.Cost.Total() != 25500 || pl.Cost.Delay != 25500 {
		t.Fatalf("the day costs %d with no move and %d under the plan: want 50000 and 25500", pl.Before.Total(), pl.Cost.Total())
	}
	if f := pl.Flights[2]; f.Cancelled || f.Dep != 750 || f.Held != 750 || f.Delay != 270 {
		t.Fatalf("F21 in the plan is %+v: want it held to 750", f)
	}
	if mv := moveOf(t, pl, MoveDelay, "F21"); mv.Minutes != 270 {
		t.Errorf("the hold of F21 is %+v", mv)
	}
	p.Flights[2].Held = 750
	p.Flights[0].Left, p.Flights[0].Held = true, 900
	day := Evaluate(p)
	if day.Cost.Total() != 25500 || day.Count.Cancelled != 0 || day.Flights[2].Dep != 750 || day.Flights[2].Held != 750 || day.Flights[1].Cancelled {
		t.Errorf("the day that holds F21 to 750 costs %d with no move: %+v, want 25500 with each flight flown and F21 at 750", day.Cost.Total(), day.Flights)
	}
}

// earlyDay is the day of 3 aircraft at the present minute 300. N1 is at D,
// and its 2 flights U1 from O to B at 420 and U2 back at 600 have no
// aircraft. N2 is at O for U21 to D at 480 and U22 back at 660. N3 is at O
// for U31 at 360, and stays where U31 lands. Each crew keeps its flights.
// to is where U31 flies, and the 3 numbers are the passengers of U1 and
// U2, of U21 and U22, and of U31.
func earlyDay(to string, pax1, pax2, pax3 int) Problem {
	p := Problem{Now: 300, Turn: 30, Sit: 30, Connect: 40, FixedCrews: true,
		Costs: Costs{DelayMinute: 5000, Grace: 15, Cancel: 600000, PaxMinute: 10, NoSeat: 30000, Swap: 50000, AircraftOut: 300000},
		Aircraft: []Aircraft{{Tail: "N1", Type: "T", Cabins: []int{160}, At: "D", Must: "O"}, {Tail: "N2", Type: "T", Cabins: []int{160}, At: "O", Must: "O"},
			{Tail: "N3", Type: "T", Cabins: []int{160}, At: "O", Must: to}},
		Crews: []Crew{{ID: "K1", At: "O"}, {ID: "K2", At: "O"}, {ID: "K3", At: "O"}},
		Flights: []Flight{
			{ID: "U1", From: "O", To: "B", Dep: 420, Arr: 540, Aircraft: "N1", Crew: "K1"},
			{ID: "U2", From: "B", To: "O", Dep: 600, Arr: 720, Aircraft: "N1", Crew: "K1"},
			{ID: "U21", From: "O", To: "D", Dep: 480, Arr: 600, Aircraft: "N2", Crew: "K2"},
			{ID: "U22", From: "D", To: "O", Dep: 660, Arr: 780, Aircraft: "N2", Crew: "K2"},
			{ID: "U31", From: "O", To: to, Dep: 360, Arr: 480, Aircraft: "N3", Crew: "K3"}}}
	for id, n := range map[string]int{"U1": pax1, "U2": pax1, "U21": pax2, "U22": pax2, "U31": pax3} {
		if n > 0 {
			p.Parties = append(p.Parties, Party{ID: "on" + id, Count: n, Legs: []string{id}})
		}
	}
	sort.Slice(p.Parties, func(i, j int) bool { return p.Parties[i].ID < p.Parties[j].ID })
	return p
}

// An aircraft leaves its own flight, which has few passengers, for a
// flight that costs more to lose.
//
// By hand, with 600,000 for a cancelled flight, 30,000 for a passenger
// with no seat, 50,000 for a leg with another aircraft and 300,000 for an
// aircraft out of place. U1 and U2 have 70 passengers each, U21 and U22
// have 20 each, and U31 has none. With no move U1 and U2 do not fly:
// 1,200,000, 140 passengers with no seat, 4,200,000, and N1 at D, 300,000:
// 5,700,000. N2 can fly U1 and U2: 100,000, and then U21 and U22 do not
// fly, 1,200,000 and 40 passengers, 1,200,000, with N1 at D, 300,000:
// 2,800,000. The search found that plan, and no better one, because N3
// leaves O on U31 at 360, before U1. N3 gives up U31, which costs 600,000
// to lose, for U1, which costs 600,000 + 70 x 30,000 = 2,700,000. N3 flies
// U1 and U2: 100,000. U31 has N1, which is at D, and does not fly:
// 600,000. N1 and N3 are out of place: 600,000. The day costs 1,300,000.
//
// U31 flies to M with 30 passengers, and U1 and U2 have 5 each. U31 costs
// 600,000 + 900,000 = 1,500,000 to lose and U1 750,000: N3 is not given to
// U1. The plan is the day with no move: 1,200,000, 10 passengers, 300,000,
// and N1 at D, 300,000, 1,800,000. N2 on U1 and U2 costs 2,800,000, and N3
// on them would cost 100,000 + 1,500,000 + 600,000 = 2,200,000.
func TestAnAircraftLeavesAFlightThatCostsLessToLose(t *testing.T) {
	p := earlyDay("B", 70, 20, 0)
	pl := Solve(p, Options{})
	if b := pl.Before; b.Total() != 5700000 {
		t.Fatalf("the day with no move costs %d: %+v", b.Total(), b)
	}
	if c := pl.Cost; c.Total() != 1300000 || c.Cancel != 600000 || c.Swap != 100000 || c.AircraftOut != 600000 || c.NoSeat != 0 {
		t.Fatalf("the plan costs %d: %+v, want 1300000 with U31 cancelled, 2 legs with another aircraft and 2 aircraft out of place", c.Total(), c)
	}
	if u1, u2, u31 := pl.Flights[0], pl.Flights[1], pl.Flights[4]; u1.Aircraft != "N3" || u1.Dep != 420 || u2.Aircraft != "N3" || u2.Cancelled || !u31.Cancelled || pl.Flights[2].Aircraft != "N2" || pl.Flights[2].Cancelled {
		t.Fatalf("the flights of the plan: %+v, want N3 on U1 and U2, U31 cancelled, and N2 on its own flights", pl.Flights)
	}
	// The search gives N3 to U1 beside N2, and only for a flight that
	// costs more to lose. The flights are in the order of their times: U31,
	// U1, U21, U2, U22.
	tails := func(p Problem, f int32) string {
		s := newSearch(build(&p), Options{}, time.Now())
		out := ""
		vs := s.there(s.visA[s.m.fl[f].from], s.routeA, s.d.ac[f], f)
		for _, v := range append(vs, s.leaving(f, s.d.ac[f], vs)...) {
			out += p.Aircraft[v.res].Tail + " "
		}
		return out
	}
	if got := tails(p, 1); got != "N2 N3 " {
		t.Errorf("the aircraft that U1 could have are %q, want N2 and N3", got)
	}
	q := earlyDay("M", 5, 20, 30)
	if got := tails(q, 1); got != "N2 " {
		t.Errorf("with 30 passengers on U31 and 5 on U1 the aircraft that U1 could have are %q, want N2 alone", got)
	}
	pl = Solve(q, Options{})
	if c := pl.Cost; c.Total() != 1800000 || len(pl.Moves) != 2 || pl.Flights[4].Cancelled {
		t.Fatalf("with 30 passengers on U31 the plan costs %d with the moves %+v: want 1800000, the day with no move", c.Total(), pl.Moves)
	}
	// U31 has left: N3 is not given. An aircraft that comes back to O
	// before U1 is given by there, and not again.
	p = earlyDay("B", 70, 20, 0)
	p.Now, p.Flights[4].Left = 400, true
	if got := tails(p, 1); got != "N2 " {
		t.Errorf("with U31 in the air the aircraft that U1 could have are %q, want N2 alone", got)
	}
	p = earlyDay("B", 70, 20, 0)
	p.Flights[4].Dep, p.Flights[4].Arr = 300, 330
	p.Flights[4].To = "X"
	p.Flights = append(p.Flights, Flight{ID: "U32", From: "X", To: "O", Dep: 340, Arr: 380, Aircraft: "N3", Crew: "K3"}, Flight{ID: "U33", From: "O", To: "B", Dep: 700, Arr: 820, Aircraft: "N3", Crew: "K3"})
	p.Turn = 10
	if got := tails(p, 2); got != "N3 N2 " {
		t.Errorf("with N3 back at O before U1 the aircraft that U1 could have are %q, want N3 and N2, each 1 time", got)
	}
	// Many aircraft at O. 7 have a flight after U1: N2, N4 to N8, and N0,
	// whose flight at 470 is the first to leave. there gives the 6 whose
	// flights leave last, and not N0. 3 leave before U1, each on a flight
	// with 10 passengers: N3, E1 and E2. The search tries 2 of them, and
	// does not try N0 as one that leaves before U1.
	p = earlyDay("B", 70, 20, 10)
	more := func(tail string, dep int, pax int) {
		p.Aircraft = append(p.Aircraft, Aircraft{Tail: tail, Type: "T", Cabins: []int{160}, At: "O"})
		p.Crews = append(p.Crews, Crew{ID: "K" + tail, At: "O"})
		p.Flights = append(p.Flights, Flight{ID: "F" + tail, From: "O", To: "Z", Dep: dep, Arr: dep + 60, Aircraft: tail, Crew: "K" + tail})
		if pax > 0 {
			p.Parties = append(p.Parties, Party{ID: "on" + tail, Count: pax, Legs: []string{"F" + tail}})
		}
	}
	more("N0", 470, 0)
	for i, tail := range []string{"N4", "N5", "N6", "N7", "N8"} {
		more(tail, 500+10*i, 0)
	}
	more("E1", 350, 10)
	more("E2", 355, 5)
	// The flights in the order of their times: FE1, FE2, U31, U1. E2 gives
	// up least, 750,000, and is first. N3 and E1 give up 900,000 each.
	if got := tails(p, 3); got != "N8 N7 N6 N5 N4 N2 E2 N3 " {
		t.Errorf("with 10 aircraft at O the aircraft that U1 could have are %q, want the 6 that leave last, and then E2 and N3", got)
	}
	// A flight of N3 that does not fly in the day is not given up. U34
	// leaves Q at 900 with 80 passengers, and N3 is never at Q: N3 gives up
	// U31 alone, 600,000, and is given to U1.
	p = earlyDay("B", 70, 20, 0)
	p.Flights = append(p.Flights, Flight{ID: "U34", From: "Q", To: "O", Dep: 900, Arr: 960, Aircraft: "N3", Crew: "K3"})
	p.Parties = append(p.Parties, Party{ID: "onU34", Count: 80, Legs: []string{"U34"}})
	if got := tails(p, 1); got != "N2 N3 " {
		t.Errorf("with a flight of N3 that does not fly the aircraft that U1 could have are %q, want N2 and N3", got)
	}
	// With no passenger on a flight, the cost of a cancelled flight says
	// it: U1 costs 900,000 to lose and U31 600,000.
	p = earlyDay("B", 0, 0, 0)
	p.Flights[0].Cancel = 900000
	if got := tails(p, 1); got != "N2 N3 " {
		t.Errorf("with U1 at 900,000 and no passenger the aircraft that U1 could have are %q, want N2 and N3", got)
	}
	// The flight's own aircraft is not given to it. N1 is at O and leaves
	// on U0 at 320, before U1: U1 has N2 and N3, and not N1 again.
	p = earlyDay("B", 70, 20, 0)
	p.Aircraft[0].At = "O"
	p.Crews = append(p.Crews, Crew{ID: "K0", At: "O"})
	p.Flights = append(p.Flights, Flight{ID: "U0", From: "O", To: "D", Dep: 320, Arr: 400, Aircraft: "N1", Crew: "K0"})
	if got := tails(p, 2); got != "N2 N3 " {
		t.Errorf("with N1 on U0 before U1 the aircraft that U1 could have are %q, want N2 and N3", got)
	}
}
