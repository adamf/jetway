package recovery

import (
	"testing"
	"time"
)

// heDay is the example of P. He, "Time-band network model and binary tree
// algorithm for multimodal irregular flight recovery", Scientific Reports
// 14, 5242 (2024), read at
// https://pmc.ncbi.nlm.nih.gov/articles/PMC10912574/ on 26 December 2026:
// 3 aircraft and 12 flights, a delay at 20 dollars a minute, 40 minutes
// on the ground, and a cost of each cancelled flight. second says the
// second aircraft is in the day.
func heDay(second bool) Problem {
	hm := func(h, m int) int { return 60*h + m }
	p := Problem{Turn: 40, Costs: Costs{DelayMinute: 20},
		Aircraft: []Aircraft{{Tail: "1", Type: "T", At: "PEK"}, {Tail: "3", Type: "T", At: "KMG"}},
		Flights: []Flight{
			{ID: "3U11", From: "PEK", To: "CTU", Dep: hm(8, 0), Arr: hm(11, 10), Aircraft: "1", Cancel: 72053},
			{ID: "3U12", From: "CTU", To: "KMG", Dep: hm(11, 50), Arr: hm(13, 30), Aircraft: "1", Cancel: 42168},
			{ID: "3U13", From: "KMG", To: "CTU", Dep: hm(14, 10), Arr: hm(15, 40), Aircraft: "1", Cancel: 46262},
			{ID: "3U14", From: "CTU", To: "PEK", Dep: hm(16, 20), Arr: hm(19, 0), Aircraft: "1", Cancel: 61000},
			{ID: "3U21", From: "CTU", To: "PEK", Dep: hm(11, 20), Arr: hm(14, 0), Aircraft: "2", Cancel: 61000},
			{ID: "3U22", From: "PEK", To: "CTU", Dep: hm(14, 40), Arr: hm(17, 50), Aircraft: "2", Cancel: 72053},
			{ID: "3U23", From: "CTU", To: "KMG", Dep: hm(18, 30), Arr: hm(20, 10), Aircraft: "2", Cancel: 42168},
			{ID: "3U24", From: "KMG", To: "CTU", Dep: hm(20, 50), Arr: hm(22, 20), Aircraft: "2", Cancel: 46262},
			{ID: "3U31", From: "KMG", To: "KNH", Dep: hm(10, 55), Arr: hm(13, 10), Aircraft: "3", Cancel: 38430},
			{ID: "3U32", From: "KNH", To: "KMG", Dep: hm(13, 50), Arr: hm(16, 20), Aircraft: "3", Cancel: 31724},
			{ID: "3U33", From: "KMG", To: "KNH", Dep: hm(17, 0), Arr: hm(19, 15), Aircraft: "3", Cancel: 38430},
			{ID: "3U34", From: "KNH", To: "KMG", Dep: hm(19, 55), Arr: hm(22, 25), Aircraft: "3", Cancel: 31724}}}
	if second {
		p.Aircraft = append(p.Aircraft, Aircraft{Tail: "2", Type: "T", At: "CTU"})
	}
	return p
}

// The published example, scenario 1: the second aircraft does not fly
// today. The page gives a plan of 99,430 dollars: the first aircraft
// flies 3U11, then 3U21 to 3U24 each 30 minutes late, then 3U14 at 2330,
// 430 minutes late, and 3U12 and 3U13 are cancelled. 550 minutes at 20
// are 11,000, and the 2 cancelled flights are 88,430.
//
// The test holds 4 things. The day with no move costs the 221,483 of the
// page: the 4 flights of the second aircraft. The page's own plan, given
// to the simulation as decisions, costs the page's 99,430.
//
// The search has a plan of 75,700 that the page does not have, with the
// day's end at the last landing of the page's plan (0210) and with no
// end. The first aircraft flies its own 4 flights on time and then 3U22
// and 3U23, each 300 minutes late. The third aircraft, which ends its
// own flights at Kunming at 2225, flies 3U24 at 2305, 135 minutes late.
// 3U21 is cancelled: 61,000, and 735 minutes at 20. The page says its
// model has a curfew and gives no hour of it, and it gives no limit of a
// delay: the page's rules that were read do not forbid this plan.
//
// With no end of the day a plan of 38,000 exists, worked by hand: the
// first aircraft flies each flight of the 2 lines, 3U21 to 3U24 each 300
// minutes late and 3U14 at 0400, 700 minutes late. The search does not
// find it. It needs 5 flights held one after the other, and each hold
// alone makes the day worse: that is outside a look-ahead of 2 moves.
func TestThePublishedExampleOfAnAircraftThatDoesNotFly(t *testing.T) {
	p := heDay(false)
	if pl := Evaluate(p); pl.Cost.Total() != 221483 || pl.Count.Cancelled != 4 {
		t.Fatalf("the day with no move costs %d with %d cancelled: the page has 221483 and 4", pl.Cost.Total(), pl.Count.Cancelled)
	}
	// The page's plan as decisions.
	m := build(&p)
	s := newSearch(m, Options{}, time.Now())
	at := map[string]int32{}
	for f := range m.fl {
		at[p.Flights[m.fl[f].in].ID] = int32(f)
	}
	for _, id := range []string{"3U21", "3U22", "3U23", "3U24"} {
		s.d.ac[at[id]] = 0
	}
	s.d.cancel[at["3U12"]], s.d.cancel[at["3U13"]] = true, true
	s.d.hold[at["3U14"]] = 23*60 + 30
	s.commit()
	if s.total != 99430 || s.base.cnt.DelayMin != 550 || s.base.dep[at["3U21"]] != 11*60+50 || s.base.dep[at["3U24"]] != 21*60+20 || s.base.arr[at["3U14"]] != 26*60+10 {
		t.Fatalf("the page's plan costs %d with %d minutes of delay in the simulation: the page has 99430 and 550", s.total, s.base.cnt.DelayMin)
	}
	// The plan of 38,000.
	s.d.cancel[at["3U12"]], s.d.cancel[at["3U13"]] = false, false
	for id, hold := range map[string]int32{"3U21": 16*60 + 20, "3U22": 19*60 + 40, "3U23": 23*60 + 30, "3U24": 25*60 + 50, "3U14": 28 * 60} {
		s.d.hold[at[id]] = hold
	}
	s.commit()
	if s.total != 38000 || s.base.cnt.DelayMin != 1900 || s.base.cnt.Cancelled != 0 {
		t.Fatalf("the plan worked by hand costs %d with %d minutes of delay in the simulation, want 38000 and 1900", s.total, s.base.cnt.DelayMin)
	}
	for _, end := range []int{26*60 + 10, 0} {
		p.End = end
		pl := Solve(p, Options{})
		if pl.Cost.Total() != 75700 || pl.Count.Cancelled != 1 || pl.Count.DelayMin != 735 || !pl.Flights[4].Cancelled {
			t.Errorf("with the day's end at %d the search has a plan of %d, with %d cancelled and %d minutes of delay: want 75700, 3U21 alone and 735", end, pl.Cost.Total(), pl.Count.Cancelled, pl.Count.DelayMin)
		}
		if f := pl.Flights[7]; f.Aircraft != "3" || f.Dep != 23*60+5 {
			t.Errorf("3U24 in the plan: %+v, want the third aircraft at 2305", f)
		}
	}
}

// The published example, scenario 2: Chengdu is closed from 1600 to 1900.
// The page's plan has 370 minutes of delay, 7,400 dollars: 3U14 leaves at
// 1900, and 3U22 leaves Beijing at 1550 to land when the airport opens,
// with 3U23 and 3U24 each 70 minutes late behind it. That plan is the day
// with no move in the simulation.
//
// The search has a plan of 6,600 dollars. The aircraft that stands at
// Chengdu from 1540 flies 3U23 at 1900 and 3U24, each 30 minutes late,
// and the aircraft that lands at 1900 flies 3U14 at 1940, 200 minutes
// late: 70 + 30 + 30 + 200 = 330 minutes. The page says its model counts
// no cost for a change of aircraft and shows no such change in this
// scenario.
func TestThePublishedExampleOfAClosedAirport(t *testing.T) {
	p := heDay(true)
	p.Airports = map[string]Airport{"CTU": {Closed: []Window{{16 * 60, 19 * 60}}}}
	pl := Solve(p, Options{})
	if pl.Before.Total() != 7400 || pl.BeforeCount.DelayMin != 370 || pl.BeforeCount.Cancelled != 0 {
		t.Fatalf("the day with no move costs %d with %d minutes of delay: the page's plan has 7400 and 370", pl.Before.Total(), pl.BeforeCount.DelayMin)
	}
	if pl.Cost.Total() != 6600 || pl.Count.DelayMin != 330 || pl.Bound != 5200 {
		t.Fatalf("the search has a plan of %d with %d minutes of delay and a bound of %d, want 6600, 330 and 5200", pl.Cost.Total(), pl.Count.DelayMin, pl.Bound)
	}
	for _, fp := range pl.Flights {
		want := map[string][2]any{"3U14": {19*60 + 40, "2"}, "3U22": {15*60 + 50, "2"}, "3U23": {19 * 60, "1"}, "3U24": {21*60 + 20, "1"}}[fp.ID]
		if want[1] != nil && (fp.Dep != want[0] || fp.Aircraft != want[1]) {
			t.Errorf("%s leaves at %d with aircraft %s, want %v", fp.ID, fp.Dep, fp.Aircraft, want)
		}
	}
}
