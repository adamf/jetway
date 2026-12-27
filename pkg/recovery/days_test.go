package recovery

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"
)

// smallDay is a day of 3 airports and 4 or 5 flights that is small enough
// to try every plan of. Each time of it is a whole hour, so each time
// that a plan can give a flight is one too. kind is 0 for a day of 3
// aircraft, 1 for a day with ferries and 2 for a day with crews.
func smallDay(seed int64, kind int) Problem {
	r := rand.New(rand.NewSource(seed))
	ap := []string{"H", "A", "B"}
	p := Problem{Turn: 60, Sit: 60, Connect: 60, ReportLead: 60, FerryNotice: 60, MaxHold: 120, Now: 360, End: 1500,
		Costs: Costs{DelayMinute: 40, Grace: 15, Cancel: 3000, PaxMinute: 1, Late: []Step{{180, 60}}, Misconnect: 100, Moved: 40, NoSeat: 400, FareLost: 0.5,
			Ferry: 1500, FerryMinute: 20, Swap: 200, Reserve: 1200, Position: 300, CrewSwap: 100, AircraftOut: 2500, CrewOut: 600}}
	aircraft, flights := 3, 4
	switch kind {
	case 0:
		flights = 4 + int(seed%2)
	case 1:
		aircraft = 2
		p.Block = func(from, to string) int { return 60 }
	case 2:
		aircraft = 2
		p.Legal = Limits{Duty: 360 + 60*r.Intn(3)}.Legal()
	}
	n := 0
	for a := 0; a < aircraft; a++ {
		tail := fmt.Sprintf("N%d", a)
		at := ap[r.Intn(3)]
		ac := Aircraft{Tail: tail, Type: "T", Cabins: []int{40 + 10*r.Intn(3)}, At: at}
		crew := Crew{ID: fmt.Sprintf("K%d", a), At: at, Must: at}
		t := 480 + 60*r.Intn(3)
		legs := flights / aircraft
		if a < flights%aircraft {
			legs++
		}
		for l := 0; l < legs; l++ {
			to := ap[r.Intn(3)]
			for to == at {
				to = ap[r.Intn(3)]
			}
			f := Flight{ID: fmt.Sprintf("F%d", n), From: at, To: to, Dep: t, Arr: t + 60, Aircraft: tail}
			if kind == 2 {
				f.Crew = crew.ID
			}
			p.Flights = append(p.Flights, f)
			p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("p%d", n), Count: 10 + r.Intn(25), Fare: int64(1000 * (1 + r.Intn(6))), Legs: []string{f.ID}})
			n++
			at, t = to, t+120+60*r.Intn(2)
		}
		if kind == 1 && r.Intn(2) == 0 {
			ac.Must = ap[r.Intn(3)]
		}
		p.Aircraft = append(p.Aircraft, ac)
		if kind == 2 {
			p.Crews = append(p.Crews, crew)
		}
	}
	if kind == 2 {
		p.Crews = append(p.Crews, Crew{ID: "R", At: ap[r.Intn(3)], Reserve: true})
	}
	// The parties that connect.
	for i, f := range p.Flights {
		for j, g := range p.Flights {
			if i != j && f.To == g.From && g.Dep >= f.Arr+60 && g.Dep <= f.Arr+180 && g.To != f.From && r.Intn(2) == 0 {
				p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("c%d-%d", i, j), Count: 5 + r.Intn(12), Fare: int64(1000 * (2 + r.Intn(8))), Legs: []string{f.ID, g.ID}})
			}
		}
	}
	// What breaks the day: 2 of these.
	for k := 0; k < 2; k++ {
		switch r.Intn(4) {
		case 0:
			a := r.Intn(aircraft)
			p.Aircraft[a].Free = 540 + 60*r.Intn(4)
		case 1:
			a := r.Intn(aircraft)
			was := p.Aircraft[a].At
			for p.Aircraft[a].At == was {
				p.Aircraft[a].At = ap[r.Intn(3)]
			}
		case 2:
			from := 540 + 60*r.Intn(3)
			p.Airports = map[string]Airport{ap[r.Intn(3)]: {Closed: []Window{{from, from + 120}}}}
		case 3:
			f := r.Intn(len(p.Flights))
			p.Flights[f].Earliest = p.Flights[f].Dep + 60 + 60*r.Intn(2)
		}
	}
	return p
}

// everyPlan is the least cost of a day among all its plans: each flight
// is cancelled, or has one of the aircraft, one of the crews, a time to
// leave of its own or 1 or 2 hours later, and a ferry or none. Each
// aircraft that must end the day at an airport has a ferry home or none.
func everyPlan(p Problem) (least int64, plans int) {
	m := build(&p)
	s := newSearch(m, Options{}, time.Now())
	d := s.d
	least = s.total
	crews := []int32{-1}
	if m.crews {
		crews = crews[:0]
		for c := range p.Crews {
			crews = append(crews, int32(c))
		}
	}
	ferries := []bool{false}
	if p.Block != nil {
		ferries = []bool{false, true}
	}
	var homes []int32
	for a := range p.Aircraft {
		if m.acMust[a] >= 0 && p.Block != nil {
			homes = append(homes, int32(a))
		}
	}
	var try func(f int)
	try = func(f int) {
		if f == len(m.fl) {
			for mask := 0; mask < 1<<len(homes); mask++ {
				for i, a := range homes {
					d.home[a] = mask>>i&1 == 1
				}
				s.commit()
				plans++
				least = min(least, s.total)
			}
			return
		}
		d.cancel[f] = true
		try(f + 1)
		d.cancel[f] = false
		for a := range p.Aircraft {
			for _, c := range crews {
				for h := 0; h < 3; h++ {
					for _, fe := range ferries {
						d.ac[f], d.cr[f], d.hold[f], d.ferry[f] = int32(a), c, 0, fe
						if h > 0 {
							d.hold[f] = m.fl[f].dep + int32(60*h)
						}
						try(f + 1)
					}
				}
			}
		}
	}
	try(0)
	return least, plans
}

// The search against every plan of small days. Each day has 4 or 5
// flights, 2 or 3 aircraft, parties that connect, and 2 things that break
// it. The test tries every plan of each day and holds the search's plan
// against the best one.
//
// RECOVERY_DAYS is the days of each of the 3 kinds: 12 with nothing set,
// and docs/protocols.md has the figures of 400.
func TestTheSearchAgainstEveryPlanOfSmallDays(t *testing.T) {
	days := 12
	if v, err := strconv.Atoi(os.Getenv("RECOVERY_DAYS")); err == nil && v > 0 {
		days = v
	}
	for kind, name := range []string{"3 aircraft", "ferries", "crews"} {
		best, descent, plans, broken := 0, 0, 0, 0
		var worst, sum, worstDescent float64
		for seed := int64(1); seed <= int64(days); seed++ {
			p := smallDay(seed, kind)
			least, n := everyPlan(p)
			plans += n
			pl := Solve(p, Options{})
			got := pl.Cost.Total()
			if pl.Before.Total() > least {
				broken++
			}
			if got < least {
				// The search may hold a flight to a time that is not 1 or
				// 2 hours after its own, which the list of every plan
				// does not have.
				least = got
			}
			if got > pl.Before.Total() || pl.Bound > least {
				t.Fatalf("%s, day %d: the plan costs %d, the day with no move %d, the best plan %d and the bound %d", name, seed, got, pl.Before.Total(), least, pl.Bound)
			}
			gap := float64(got-least) / float64(max(least, 1))
			if got == least {
				best++
			}
			sum += gap
			worst = max(worst, gap)
			first := Solve(p, Options{NoLookAhead: true}).Cost.Total()
			if first == least {
				descent++
			}
			worstDescent = max(worstDescent, float64(first-least)/float64(max(least, 1)))
		}
		t.Logf("%s: %d days, %d plans tried; a move lowers the cost of %d days; the search has the best plan on %d days, is %.2f%% over it as a mean and %.1f%% at the most; the descent alone has it on %d days and is %.1f%% over at the most",
			name, days, plans, broken, best, 100*sum/float64(days), 100*worst, descent, 100*worstDescent)
		if days == 12 {
			// The 12 days of each kind as they were on 26 December 2026.
			want := [][2]int{{12, 11}, {12, 9}, {11, 10}}[kind]
			if best != want[0] || descent != want[1] {
				t.Errorf("%s: the search has the best plan on %d of 12 days and the descent alone on %d: want %d and %d", name, best, descent, want[0], want[1])
			}
		}
	}
}

// hubDay is a day of a carrier with hubs: each aircraft flies from its
// hub to an airport and back, 3 or 4 times, and a crew flies 2 of the
// round trips. The first hub is closed from 840 to 1020, and 1 aircraft
// in 20 is not free before 720. About 1 passenger in 4 connects at a hub.
func hubDay(flights int, seed int64) Problem {
	r := rand.New(rand.NewSource(seed))
	hubs := max(flights/700, 1)
	spokes := max(flights/12, 6)
	p := Problem{Turn: 40, Sit: 30, Connect: 40, ReportLead: 60, FerryNotice: 45, MaxHold: 30, Now: 300, End: 1620,
		Legal: Limits{Duty: 780, Block: 540}.Legal(),
		Block: func(from, to string) int { return 90 },
		Costs: Costs{DelayMinute: 5000, Grace: 15, Cancel: 500000, PaxMinute: 60, Late: []Step{{120, 2500}, {180, 25000}}, Misconnect: 5000, Moved: 2500, NoSeat: 30000, FareLost: 0.6,
			Ferry: 300000, FerryMinute: 6000, Swap: 2000, Reserve: 250000, Position: 30000, CrewSwap: 2000, AircraftOut: 400000, CrewOut: 60000},
		Airports: map[string]Airport{"H0": {Closed: []Window{{840, 1020}}}}}
	type leg struct{ from, to, at int }
	into := map[string][]int{}
	n := 0
	for a := 0; len(p.Flights) < flights; a++ {
		hub := fmt.Sprintf("H%d", a%hubs)
		typ, cabins := "A320", []int{12, 138}
		if a%3 == 0 {
			typ, cabins = "A321", []int{16, 174}
		}
		ac := Aircraft{Tail: fmt.Sprintf("N%03d", a), Type: typ, Cabins: cabins, At: hub, Must: hub}
		if a%20 == 7 {
			ac.Free = 720
		}
		p.Aircraft = append(p.Aircraft, ac)
		t := 360 + 10*r.Intn(12)
		trips := 3 + r.Intn(2)
		for k := 0; k < trips && len(p.Flights) < flights; k++ {
			if k%2 == 0 {
				p.Crews = append(p.Crews, Crew{ID: fmt.Sprintf("K%03d-%d", a, k/2), At: hub, Must: hub})
			}
			crew := p.Crews[len(p.Crews)-1].ID
			spoke := fmt.Sprintf("S%d", r.Intn(spokes))
			block := 60 + 10*r.Intn(10)
			out := Flight{ID: fmt.Sprintf("F%d", n), From: hub, To: spoke, Dep: t, Arr: t + block, Aircraft: ac.Tail, Crew: crew}
			back := Flight{ID: fmt.Sprintf("F%d", n+1), From: spoke, To: hub, Dep: out.Arr + 50, Arr: out.Arr + 50 + block, Aircraft: ac.Tail, Crew: crew}
			p.Flights = append(p.Flights, out, back)
			into[hub] = append(into[hub], n+1)
			n += 2
			t = back.Arr + 50 + 10*r.Intn(4)
		}
	}
	for h := 0; h < hubs; h++ {
		for k := 0; k < 3; k++ {
			p.Crews = append(p.Crews, Crew{ID: fmt.Sprintf("R%d-%d", h, k), At: fmt.Sprintf("H%d", h), Reserve: true, Free: 390})
		}
		p.Aircraft = append(p.Aircraft, Aircraft{Tail: fmt.Sprintf("SP%d", h), Type: "A320", Cabins: []int{12, 138}, At: fmt.Sprintf("H%d", h), Spare: true})
	}
	// The parties: 6 passengers each, 120 on a flight, of them 30 who
	// connect at the hub from an earlier arrival.
	out := map[string][]int{}
	for i, f := range p.Flights {
		if f.From[0] == 'H' {
			out[f.From] = append(out[f.From], i)
		}
	}
	pn := 0
	for i, f := range p.Flights {
		local := 20
		if f.From[0] == 'H' {
			local = 15
			arrivals := into[f.From]
			for k := 0; k < 5; k++ {
				g := p.Flights[arrivals[r.Intn(len(arrivals))]]
				if g.Arr+45 <= f.Dep && g.Arr+240 >= f.Dep && g.From != f.To {
					p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("c%d", pn), Count: 6, Fare: int64(6 * (18000 + 1000*r.Intn(30))), Cabin: 1, Legs: []string{g.ID, f.ID}})
					pn++
				}
			}
		}
		for k := 0; k < local; k++ {
			cabin := 1
			if k == 0 {
				cabin = 0
			}
			p.Parties = append(p.Parties, Party{ID: fmt.Sprintf("p%d", pn), Count: 6, Fare: int64(6 * (9000 + 1000*r.Intn(20))), Cabin: cabin, Legs: []string{p.Flights[i].ID}})
			pn++
		}
	}
	return p
}

// The time that the solver takes by the size of the carrier. It is a
// measurement: run it with RECOVERY_SIZES=1 and -v. docs/protocols.md has
// the figures.
func TestTheTimeByTheSizeOfTheCarrier(t *testing.T) {
	if os.Getenv("RECOVERY_SIZES") == "" {
		t.Skip("RECOVERY_SIZES=1 measures the time of 300, 2,000 and 5,000 flights")
	}
	for _, n := range []int{300, 2000, 5000} {
		p := hubDay(n, 7)
		for _, limit := range []time.Duration{0, 10 * time.Second, 60 * time.Second} {
			o := Options{Limit: limit}
			what := fmt.Sprintf("a limit of %s", limit)
			if limit == 0 {
				o.NoLookAhead, what = true, "the descent alone"
			}
			pl := Solve(p, o)
			t.Logf("%d flights, %d aircraft, %d crews, %d parties, %s: %s, stopped %v, %d steps, %d plans worked out; the day costs %d with no move and %d with the plan, the bound is %d; cancelled %d to %d, no seat %d to %d, missed %d to %d",
				len(p.Flights), len(p.Aircraft), len(p.Crews), len(p.Parties), what, pl.Elapsed.Round(time.Millisecond), pl.Stopped, pl.Steps, pl.Evaluations,
				pl.Before.Total()/100, pl.Cost.Total()/100, pl.Bound/100, pl.BeforeCount.Cancelled, pl.Count.Cancelled, pl.BeforeCount.NoSeat, pl.Count.NoSeat, pl.BeforeCount.Missed, pl.Count.Missed)
		}
	}
}
