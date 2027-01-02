package recovery

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// The fields of a plan that an edit sets.
const (
	eAC = iota
	eCR
	eRide
	eHold
	eCancel
	eFerry
	eHome
)

// edit sets 1 decision of a plan. old is the value before it.
type edit struct {
	kind   uint8
	i, val int32
	old    int32
}

// visit is an aircraft or a crew at an airport: the minute at which it
// lands there or is free there, and the place in its flights of the first
// one after that.
type visit struct{ res, ready, pos int32 }

// step is 1 change that the search kept: the flights that it touched, the
// amount by which the day's cost fell, and the day in numbers before and
// after.
type step struct {
	flights       []int32
	saves         int64
	before, after Counts
}

// The most aircraft or crews at a station that the search tries for 1
// flight.
const maxSwaps = 6

// maxLeaving is the most aircraft that leave the station before a flight
// and that the search tries for it beside the others: see leaving.
const maxLeaving = 2

// The longest that a flight waits for a crew that rides to it, and that a
// flight with no aircraft waits for another aircraft, in minutes past the
// first minute at which it can leave.
const maxWait = 240

type search struct {
	m        *model
	o        Options
	deadline time.Time
	limited  bool
	stopped  bool
	d, saved *dec
	base     *outcome
	cand     *outcome
	pax      *paxState
	total    int64
	before   Bill
	was      Counts
	routeA   [][]int32
	routeC   [][]int32
	posA     []int32
	posC     []int32
	visA     [][]visit
	visC     [][]visit
	steps    []step
	changed  []int32
	check    []int32
	affected []int32
	pmark    []uint32
	apFrom   []uint32
	apTo     []uint32
	pepoch   uint32
	// focus is the flights that a descent of the look-ahead works on: 2
	// for a flight of an aircraft, a crew or a party that the move
	// touched, and 1 for a flight that leaves an airport of the move,
	// which the descent works on when it does not fly.
	focus   []uint8
	focused bool
	// kick is the move that the look-ahead made before the descent that
	// is at work: the descent does not undo it.
	kick  []edit
	tried int
}

func newSearch(m *model, o Options, started time.Time) *search {
	nf, na, nc, nap := len(m.fl), len(m.p.Aircraft), len(m.p.Crews), len(m.apName)
	s := &search{m: m, o: o, d: m.start(), base: m.newOutcome(), cand: m.newOutcome(), pax: m.newPax(),
		routeA: make([][]int32, na), routeC: make([][]int32, nc), posA: make([]int32, nf), posC: make([]int32, nf),
		visA: make([][]visit, nap), visC: make([][]visit, nap), pmark: make([]uint32, len(m.parties)),
		apFrom: make([]uint32, nap), apTo: make([]uint32, nap), focus: make([]uint8, nf)}
	if o.Limit > 0 {
		s.limited, s.deadline = true, started.Add(o.Limit)
	}
	s.saved = s.d.clone()
	s.commit()
	s.before = s.base.bill
	s.before.add(s.pax.bill)
	s.was = s.counts()
	return s
}

func (s *search) timeUp() bool {
	if s.limited && !s.stopped && time.Now().After(s.deadline) {
		s.stopped = true
	}
	return s.stopped
}

func (s *search) counts() Counts {
	c := s.base.cnt
	p := s.pax.cnt
	c.NoSeat, c.Missed, c.Moved, c.PaxDelayMin = p.NoSeat, p.Missed, p.Moved, p.PaxDelayMin
	c.Passengers, c.Kept = s.m.pax, p.Kept
	return c
}

func (s *search) set(e *edit) {
	d := s.d
	b2i := func(b bool) int32 {
		if b {
			return 1
		}
		return 0
	}
	switch e.kind {
	case eAC:
		e.old, d.ac[e.i] = d.ac[e.i], e.val
	case eCR:
		e.old, d.cr[e.i] = d.cr[e.i], e.val
	case eRide:
		e.old, d.ride[e.i] = d.ride[e.i], e.val
	case eHold:
		e.old, d.hold[e.i] = d.hold[e.i], e.val
	case eCancel:
		e.old, d.cancel[e.i] = b2i(d.cancel[e.i]), e.val != 0
	case eFerry:
		e.old, d.ferry[e.i] = b2i(d.ferry[e.i]), e.val != 0
	case eHome:
		e.old, d.home[e.i] = b2i(d.home[e.i]), e.val != 0
	}
}

func (s *search) apply(es []edit) {
	for i := range es {
		s.set(&es[i])
	}
}

func (s *search) undo(es []edit) {
	for i := len(es) - 1; i >= 0; i-- {
		e := es[i]
		e.val = e.old
		s.set(&e)
	}
}

// commit works out the whole day under the decisions as they are: the
// flights, the parties, and where each aircraft and each crew is through
// the day.
func (s *search) commit() {
	m, b := s.m, s.base
	m.simulate(s.d, b)
	m.full(b, s.pax)
	s.total = b.bill.Total() + s.pax.bill.Total()
	for a := range s.routeA {
		s.routeA[a] = s.routeA[a][:0]
	}
	for c := range s.routeC {
		s.routeC[c] = s.routeC[c][:0]
	}
	for _, f := range m.ord {
		s.posA[f], s.posC[f] = -1, -1
		if a := s.d.ac[f]; a >= 0 {
			s.posA[f] = int32(len(s.routeA[a]))
			s.routeA[a] = append(s.routeA[a], f)
		}
		if c := s.d.cr[f]; c >= 0 && m.crews {
			s.posC[f] = int32(len(s.routeC[c]))
			s.routeC[c] = append(s.routeC[c], f)
		}
	}
	for i := range s.visA {
		s.visA[i], s.visC[i] = s.visA[i][:0], s.visC[i][:0]
	}
	for a, route := range s.routeA {
		if at := m.acAt[a]; at >= 0 {
			s.visA[at] = append(s.visA[at], visit{int32(a), int32(m.p.Aircraft[a].Free), 0})
		}
		for k, f := range route {
			if b.fly[f] {
				s.visA[m.fl[f].to] = append(s.visA[m.fl[f].to], visit{int32(a), b.arr[f], int32(k + 1)})
			}
		}
	}
	for c, route := range s.routeC {
		if at := m.crAt[c]; at >= 0 {
			s.visC[at] = append(s.visC[at], visit{int32(c), int32(m.p.Crews[c].Free), 0})
		}
		for k, f := range route {
			if b.fly[f] {
				s.visC[m.fl[f].to] = append(s.visC[m.fl[f].to], visit{int32(c), b.arr[f], int32(k + 1)})
			}
		}
	}
}

// delta is the change of the day's cost that a set of edits makes. It
// flies the day again, and carries again the parties of the flights that
// changed and the parties with no flight or a new flight that the change
// can reach. The decisions are as they were when it returns.
func (s *search) delta(es []edit) int64 {
	m, b, c := s.m, s.base, s.cand
	s.apply(es)
	m.simulate(s.d, c)
	s.undo(es)
	d := c.bill.Total() - b.bill.Total()
	s.changed = s.changed[:0]
	for f := range m.fl {
		if b.fly[f] != c.fly[f] || b.dep[f] != c.dep[f] || b.arr[f] != c.arr[f] || (c.fly[f] && b.ac[f] != c.ac[f]) {
			s.changed = append(s.changed, int32(f))
		}
	}
	if len(s.changed) == 0 || len(m.parties) == 0 {
		return d
	}
	s.pepoch++
	s.affected = s.affected[:0]
	s.check = append(s.check[:0], s.changed...)
	for _, f := range s.changed {
		s.apFrom[m.fl[f].from], s.apTo[m.fl[f].to] = s.pepoch, s.pepoch
		for _, pi := range m.on[f] {
			if s.pmark[pi] != s.pepoch {
				s.pmark[pi] = s.pepoch
				s.affected = append(s.affected, pi)
			}
		}
	}
	// A party with no flight, or on other flights than its own, is carried
	// again when a flight that changed can be in its way: a flight from its
	// airport that reaches its destination or an airport with a flight to
	// it, or a flight to its destination from an airport that it can reach.
	reaches := func(at, dest int32) bool {
		if len(s.changed) > 32 {
			return true
		}
		for _, g := range s.changed {
			from, to := m.fl[g].from, m.fl[g].to
			if from == at && (to == dest || len(m.byPair[pairKey(to, dest)]) > 0) {
				return true
			}
			if to == dest && len(m.byPair[pairKey(at, from)]) > 0 {
				return true
			}
		}
		return false
	}
	for _, pi := range s.pax.disrupted {
		at, dest := s.pax.at[pi], m.parties[pi].dest
		if s.pmark[pi] != s.pepoch && (s.apFrom[at] == s.pepoch || s.apTo[dest] == s.pepoch) && reaches(at, dest) {
			s.pmark[pi] = s.pepoch
			s.affected = append(s.affected, pi)
		}
	}
	m.resetDelta()
	var was int64
	for _, pi := range s.affected {
		pm := &m.parties[pi]
		was += s.pax.cost[pi]
		for _, f := range s.pax.path[pi] {
			m.take(m.seatIdx(b, f, pm.cab), -pm.n)
		}
		if s.pax.bump[pi] {
			s.check = append(s.check, pm.legs[s.pax.brk[pi]])
		}
	}
	bill, _ := m.flow(c, s.affected, s.pax.use, s.check, nil)
	m.resetDelta()
	return d + bill.Total() - was
}

// accept makes a set of edits when the whole day then costs less.
func (s *search) accept(es []edit) bool {
	old, before := s.total, s.counts()
	s.apply(es)
	s.commit()
	if s.total >= old {
		s.undo(es)
		s.commit()
		return false
	}
	s.steps = append(s.steps, step{flights: s.touched(es), saves: old - s.total, before: before, after: s.counts()})
	return true
}

func (s *search) touched(es []edit) []int32 {
	var out []int32
	for _, e := range es {
		if e.kind != eHome {
			out = append(out, e.i)
		}
	}
	return out
}

// troubled is the flights that the search works on, the one that costs
// the day most first: a flight that does not fly, a flight that is late,
// a flight where a trip breaks or ends late, and a flight that the plan
// holds.
func (s *search) troubled() []int32 {
	m, b := s.m, s.base
	var list []int32
	for f := range m.fl {
		if m.fl[f].left || (s.focused && (s.focus[f] == 0 || (s.focus[f] == 1 && b.fly[f]))) {
			continue
		}
		if !b.fly[f] || b.fcost[f] > 0 || s.pax.blame[f] > 0 || s.d.hold[f] > 0 || s.d.ferry[f] {
			list = append(list, int32(f))
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		return b.fcost[list[i]]+s.pax.blame[list[i]] > b.fcost[list[j]]+s.pax.blame[list[j]]
	})
	return list
}

// cycle is the place in a route of the first flight at or after i that
// lands where flight i leaves: the flights from i to there are a round
// trip. It is -1 when the route has none.
func (s *search) cycle(route []int32, i int) int {
	from := s.m.fl[route[i]].from
	for j := i; j < len(route); j++ {
		if s.m.fl[route[j]].to == from {
			return j
		}
	}
	return -1
}

// give is the edits that give flights to another aircraft or crew, or nil
// when the aircraft may not fly one of them.
func (s *search) give(kind uint8, flights []int32, to int32, es []edit) ([]edit, bool) {
	for _, f := range flights {
		if s.m.fl[f].left || (kind == eAC && to >= 0 && to != s.m.fl[f].ac0 && !s.m.allowed(to, f)) {
			return nil, false
		}
		es = append(es, edit{kind: kind, i: f, val: to})
	}
	return es, true
}

// there is the aircraft or the crews that a flight could have in place of
// its own: those that are at its airport no later than the flight can
// wait for, and whose next flight from there has not left before the
// flight's time. Those with no more flights are first, and then those
// whose next flight leaves last.
func (s *search) there(visits []visit, routes [][]int32, mine int32, f int32) []visit {
	m, b := s.m, s.base
	fm := &m.fl[f]
	limit := fm.first + maxWait
	if b.fly[f] {
		limit = b.dep[f]
	}
	type cand struct {
		v    visit
		next int32
	}
	var list []cand
	for _, v := range visits {
		if v.res == mine || v.ready > limit {
			continue
		}
		c := cand{v: v, next: 1 << 30}
		if r := routes[v.res]; int(v.pos) < len(r) {
			g := r[v.pos]
			if m.fl[g].left || (b.fly[g] && b.dep[g] < fm.dep) {
				continue
			}
			c.next = m.fl[g].dep
		}
		list = append(list, c)
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].next != list[j].next {
			return list[i].next > list[j].next
		}
		return list[i].v.ready < list[j].v.ready
	})
	out := make([]visit, 0, maxSwaps)
	seen := map[int32]bool{}
	for _, c := range list {
		if len(out) == maxSwaps {
			break
		}
		if !seen[c.v.res] {
			seen[c.v.res] = true
			out = append(out, c.v)
		}
	}
	return out
}

// grounded says the problem forbids a ferry of an aircraft before the
// flight at a place of its route: no pilots can come to the aircraft where
// it stands (Aircraft.FerryFrom, or a FerryRide that is no flight of the
// problem), and it flies no flight before that place. The search offers
// no ferry of such an aircraft. A ferry whose pilots ride a flight of the
// problem is offered, and the simulation says whether the ride flies.
func (s *search) grounded(a int32, place int) bool {
	if s.m.p.Aircraft[a].FerryFrom >= 0 && s.m.acRide[a] != badRide {
		return false
	}
	for _, g := range s.routeA[a][:place] {
		if s.base.fly[g] {
			return false
		}
	}
	return true
}

// lose is what a flight costs the carrier when it does not fly and its
// passengers have no seat: its cancellation, and Costs.NoSeat for each
// passenger of its parties. It is the measure by which the search says
// that 1 flight is worth more than others, before it flies the day.
func (s *search) lose(f int32) int64 {
	m := s.m
	var pax int64
	for _, pi := range m.on[f] {
		pax += int64(m.parties[pi].n)
	}
	return m.fl[f].canc + pax*m.c.NoSeat
}

// leaving is the aircraft that a flight could have in place of its own,
// though each leaves the flight's airport before the flight: its next
// flight from there has not left, and leaves before the flight's time.
// there does not give such an aircraft, so a flight with many
// passengers did not get the aircraft of an earlier flight with few. An
// aircraft is given here only when the flights that it gives up, which
// are its flights from that visit on that fly, cost less to lose than the
// flight (lose). The aircraft that there gave are in have and are not
// given again. The aircraft that gives up least is first, and no more
// than maxLeaving are given.
func (s *search) leaving(f, mine int32, have []visit) []visit {
	m, b := s.m, s.base
	fm := &m.fl[f]
	type cand struct {
		v    visit
		lost int64
	}
	seen := map[int32]bool{mine: true}
	for _, v := range have {
		seen[v.res] = true
	}
	worth := s.lose(f)
	var list []cand
	for _, v := range s.visA[fm.from] {
		r := s.routeA[v.res]
		if seen[v.res] || int(v.pos) >= len(r) {
			continue
		}
		if g := r[v.pos]; m.fl[g].left || b.dep[g] >= fm.dep {
			continue
		}
		var lost int64
		for _, g := range r[v.pos:] {
			if b.fly[g] {
				lost += s.lose(g)
			}
		}
		if lost < worth {
			list = append(list, cand{v, lost})
		}
	}
	// The visit of each aircraft that gives up least: its last one before
	// the flight.
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].lost != list[j].lost {
			return list[i].lost < list[j].lost
		}
		return list[i].v.res < list[j].v.res
	})
	var out []visit
	for _, c := range list {
		if len(out) == maxLeaving {
			break
		}
		if !seen[c.v.res] {
			seen[c.v.res] = true
			out = append(out, c.v)
		}
	}
	return out
}

// moves is the moves of an operations desk for 1 flight, each as a set
// of edits.
func (s *search) moves(f int32) [][]edit {
	m, d, b := s.m, s.d, s.base
	fm := &m.fl[f]
	var out [][]edit
	add := func(es ...edit) { out = append(out, es) }
	switch {
	case d.cancel[f]:
		add(edit{kind: eCancel, i: f, val: 0})
	case b.fly[f]:
		add(edit{kind: eCancel, i: f, val: 1})
	}
	if d.hold[f] > 0 {
		add(edit{kind: eHold, i: f, val: 0})
	}
	if d.ferry[f] {
		add(edit{kind: eFerry, i: f, val: 0})
	}
	if n := s.pax.need[f]; n > 0 && b.fly[f] {
		add(edit{kind: eHold, i: f, val: b.dep[f] + n})
		if n1 := s.pax.need1[f]; n1 != n {
			add(edit{kind: eHold, i: f, val: b.dep[f] + n1})
		}
	}
	away := !b.fly[f] && b.why[f] == whyNoAircraft
	late := b.fly[f] && b.fcost[f] > 0
	// stuck says the flight does not fly and another aircraft could fly
	// it: its own is at another airport, is barred, or is ready too late
	// for the airports.
	stuck := !b.fly[f] && (b.why[f] == whyNoAircraft || b.why[f] == whyBarred || b.why[f] == whyAirport)
	if a := d.ac[f]; a >= 0 {
		route, i := s.routeA[a], int(s.posA[f])
		// An earlier leg of the aircraft that is cancelled leaves the
		// aircraft where that leg begins.
		for j, n := i-1, 0; j >= 0 && n < 2; j-- {
			g := route[j]
			if m.fl[g].left {
				break
			}
			if b.fly[g] {
				add(edit{kind: eCancel, i: g, val: 1})
				n++
			}
		}
		if away && m.p.Block != nil && !d.ferry[f] && !s.grounded(a, i) {
			add(edit{kind: eFerry, i: f, val: 1})
		}
		if stuck || late {
			// The flight waits for its own aircraft, which comes back to
			// the airport later in the day.
			n := 0
			for _, v := range s.visA[fm.from] {
				if v.res == a && int(v.pos) > i && n < 2 && v.ready+fm.turn > fm.first {
					add(edit{kind: eHold, i: f, val: v.ready + fm.turn})
					n++
				}
			}
			// An aircraft at another airport comes as a ferry, and the 2
			// aircraft change their flights: the 2 with the shortest
			// ferry among those that have not left today.
			if stuck && m.p.Block != nil {
				var near [2]int32
				var block [2]int32
				for x := range m.p.Aircraft {
					rx := s.routeA[x]
					if int32(x) == a || m.acAt[x] == fm.from || (len(rx) > 0 && m.fl[rx[0]].left) || s.grounded(int32(x), 0) {
						continue
					}
					blk := m.blockOf(m.acAt[x], fm.from)
					if blk <= 0 {
						continue
					}
					for k := range near {
						if block[k] == 0 || blk < block[k] {
							copy(near[k+1:], near[k:])
							copy(block[k+1:], block[k:])
							near[k], block[k] = int32(x), blk
							break
						}
					}
				}
				for k := range near {
					if block[k] == 0 {
						continue
					}
					if es, ok := s.give(eAC, route[i:], near[k], nil); ok {
						if es, ok = s.give(eAC, s.routeA[near[k]], a, es); ok {
							add(append(es, edit{kind: eFerry, i: f, val: 1})...)
						}
					}
					if j := s.cycle(route, i); j >= 0 && j < len(route)-1 {
						if es, ok := s.give(eAC, route[i:j+1], near[k], nil); ok {
							add(append(es, edit{kind: eFerry, i: f, val: 1})...)
						}
					}
				}
			}
			vs := s.there(s.visA[fm.from], s.routeA, a, f)
			for _, v := range append(vs, s.leaving(f, a, vs)...) {
				other := s.routeA[v.res][v.pos:]
				if es, ok := s.give(eAC, route[i:], v.res, nil); ok {
					if es, ok = s.give(eAC, other, a, es); ok {
						add(es...)
						if away && len(other) > 0 && m.p.Block != nil && !s.grounded(a, i) {
							add(append(append([]edit(nil), es...), edit{kind: eFerry, i: other[0], val: 1})...)
						}
					}
				}
				if j := s.cycle(route, i); j >= 0 && (j < len(route)-1 || len(other) > 0) {
					if es, ok := s.give(eAC, route[i:j+1], v.res, nil); ok {
						add(es...)
					}
				}
				// The other aircraft flies this flight alone, when the
				// flight lands where its own next flight begins.
				if len(other) > 0 && m.fl[other[0]].from == fm.to {
					if es, ok := s.give(eAC, route[i:i+1], v.res, nil); ok {
						add(es...)
					}
				}
				// The 2 aircraft change the first of their flights that
				// end at 1 airport, and each has its own flights after it.
			same:
				for x := i; x < len(route) && x < i+3; x++ {
					for y := 0; y < len(other) && y < 3; y++ {
						if m.fl[route[x]].to != m.fl[other[y]].to || (x == len(route)-1 && y == len(other)-1) {
							continue
						}
						if es, ok := s.give(eAC, route[i:x+1], v.res, nil); ok {
							if es, ok = s.give(eAC, other[:y+1], a, es); ok {
								add(es...)
							}
						}
						break same
					}
				}
			}
		}
	}
	if d.ac[f] < 0 && stuck {
		// A flight that has no aircraft in the day: an aircraft that is
		// at its airport flies it.
		for _, v := range s.there(s.visA[fm.from], s.routeA, -1, f) {
			if es, ok := s.give(eAC, []int32{f}, v.res, nil); ok {
				add(es...)
			}
		}
	}
	if !m.crews || m.p.FixedCrews {
		return out
	}
	c := d.cr[f]
	crewTrouble := late || (!b.fly[f] && (b.why[f] == whyNoCrew || b.why[f] == whyCrewLimit || b.why[f] == whyCrewType))
	if !crewTrouble {
		return out
	}
	mine := []int32{f}
	if c >= 0 {
		mine = s.routeC[c][s.posC[f]:]
	}
	for _, v := range s.there(s.visC[fm.from], s.routeC, c, f) {
		other := s.routeC[v.res][v.pos:]
		if es, ok := s.give(eCR, mine, v.res, nil); ok {
			if c < 0 {
				add(es...)
			} else if es, ok = s.give(eCR, other, c, es); ok {
				add(es...)
			}
		}
		if c >= 0 {
			if j := s.cycle(s.routeC[c], int(s.posC[f])); j >= 0 {
				if es, ok := s.give(eCR, s.routeC[c][s.posC[f]:j+1], v.res, nil); ok {
					add(es...)
				}
			}
		}
	}
	// A reserve crew at another airport rides the carrier's flight that
	// lands here first.
	rides := 0
	for r := range m.p.Crews {
		at := m.crAt[r]
		if !m.p.Crews[r].Reserve || b.crUsed[r] || at < 0 || at == fm.from || rides >= 2 {
			continue
		}
		on := int32(-1)
		for _, g := range m.byPair[pairKey(at, fm.from)] {
			if b.fly[g] && !m.fl[g].left && int(b.dep[g]) >= m.p.Crews[r].Free && b.arr[g]+int32(m.p.Sit) <= fm.first+maxWait && (on < 0 || b.arr[g] < b.arr[on]) {
				on = g
			}
		}
		if on < 0 {
			continue
		}
		if es, ok := s.give(eCR, mine, int32(r), nil); ok {
			add(append(es, edit{kind: eRide, i: f, val: on})...)
			rides++
		}
	}
	return out
}

// kicked says a move undoes the move that the look-ahead made: it sets a
// decision of that move again, or cancels a flight of it.
func (s *search) kicked(es []edit) bool {
	for _, e := range es {
		for _, k := range s.kick {
			if e.i == k.i && (e.kind == k.kind || (e.kind == eCancel && k.kind != eHome)) {
				return true
			}
		}
	}
	return false
}

// best makes the move for a flight that lowers the day's cost most, when
// one does.
func (s *search) best(cands [][]edit) bool {
	least, at := int64(0), -1
	for i, c := range cands {
		if s.focused && s.kicked(c) {
			continue
		}
		if dl := s.delta(c); dl < least {
			least, at = dl, i
		}
	}
	return at >= 0 && s.accept(cands[at])
}

// homes is the ferries that take an aircraft to the airport where it must
// end the day.
func (s *search) homes() [][]edit {
	var out [][]edit
	if s.m.p.Block == nil {
		return nil
	}
	for a := range s.m.p.Aircraft {
		if must := s.m.acMust[a]; must >= 0 && s.base.acEnd[a] != must && !s.d.home[a] && !s.grounded(int32(a), len(s.routeA[a])) {
			out = append(out, []edit{{kind: eHome, i: int32(a), val: 1}})
		}
	}
	return out
}

// strays is the moves for an aircraft or a crew that ends the day at
// another airport than it must: it changes its flights, from an airport
// where the 2 are, with one that ends the day there.
func (s *search) strays(kind uint8, r int32) [][]edit {
	m := s.m
	routes, first, ends, musts := s.routeA, m.acAt, s.base.acEnd, m.acMust
	if kind == eCR {
		routes, first, ends, musts = s.routeC, m.crAt, s.base.crEnd, m.crMust
	}
	must := musts[r]
	var out [][]edit
	visits := func(x int32, fn func(at, pos int32)) {
		if at := first[x]; at >= 0 {
			fn(at, 0)
		}
		for k, f := range routes[x] {
			if s.base.fly[f] {
				fn(m.fl[f].to, int32(k+1))
			}
		}
	}
	for b := range routes {
		if int32(b) == r || ends[b] != must {
			continue
		}
		if len(out) >= 6 {
			break
		}
		visits(r, func(at, x int32) {
			visits(int32(b), func(bt, y int32) {
				if at != bt || len(out) >= 6 || (int(x) == len(routes[r]) && int(y) == len(routes[b])) {
					return
				}
				if es, ok := s.give(kind, routes[r][x:], int32(b), nil); ok {
					if es, ok = s.give(kind, routes[b][y:], r, es); ok {
						out = append(out, es)
					}
				}
			})
		})
	}
	return out
}

// descend makes moves until none lowers the cost.
func (s *search) descend() {
	for !s.timeUp() {
		any := false
		for _, f := range s.troubled() {
			if s.timeUp() {
				return
			}
			if s.best(s.moves(f)) {
				any = true
			}
		}
		if !s.focused {
			for _, h := range s.homes() {
				if s.delta(h) < 0 && s.accept(h) {
					any = true
				}
			}
			for a := range s.m.p.Aircraft {
				if must := s.m.acMust[a]; must >= 0 && s.base.acEnd[a] != must && !s.timeUp() && s.best(s.strays(eAC, int32(a))) {
					any = true
				}
			}
			for c := range s.m.p.Crews {
				if s.m.p.FixedCrews {
					break
				}
				if must := s.m.crMust[c]; must >= 0 && s.base.crEnd[c] != must && !s.timeUp() && s.best(s.strays(eCR, int32(c))) {
					any = true
				}
			}
		}
		if !any {
			return
		}
	}
}

// setFocus keeps the descent to the flights of the aircraft and the crews
// that a set of edits touched.
func (s *search) setFocus(es []edit) {
	clear(s.focus)
	s.focused = true
	mark := func(routes [][]int32, r int32) {
		if r >= 0 && int(r) < len(routes) {
			for _, f := range routes[r] {
				s.focus[f] = 2
			}
		}
	}
	for _, e := range es {
		if e.kind == eHome {
			continue
		}
		s.focus[e.i] = 2
		// The flights that leave the 2 airports of the flight within 4
		// hours of it: an aircraft or a crew that the move brings there
		// or leaves there can fly them.
		em := &s.m.fl[e.i]
		for _, at := range [2]int32{em.from, em.to} {
			for _, f := range s.m.byFrom[at] {
				if d := s.m.fl[f].dep - em.dep; d >= -maxWait && d <= maxWait && s.focus[f] == 0 {
					s.focus[f] = 1
				}
			}
		}
		// The flights of the parties of the flight, as booked and as the
		// day now carries them.
		for _, pi := range s.m.on[e.i] {
			for _, f := range s.m.parties[pi].legs {
				s.focus[f] = 2
			}
			for _, f := range s.pax.path[pi] {
				s.focus[f] = 2
			}
		}
		mark(s.routeA, s.d.ac[e.i])
		mark(s.routeC, s.d.cr[e.i])
		switch e.kind {
		case eAC:
			mark(s.routeA, e.old)
		case eCR:
			mark(s.routeC, e.old)
		}
	}
}

// lookAhead tries each move that does not lower the cost alone, with the
// descent after it, and keeps the 2 together when the day then costs
// less.
func (s *search) lookAhead() {
	type scored struct {
		es []edit
		dl int64
	}
	for !s.timeUp() {
		any := false
		for _, f := range s.troubled() {
			var list []scored
			for _, c := range s.moves(f) {
				list = append(list, scored{c, s.delta(c)})
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].dl < list[j].dl })
			for _, c := range list {
				if s.timeUp() || (s.o.MaxLookAhead > 0 && s.tried >= s.o.MaxLookAhead) {
					return
				}
				s.tried++
				s.saved.copyFrom(s.d)
				old, n0, before := s.total, len(s.steps), s.counts()
				s.apply(c.es)
				s.commit()
				s.setFocus(c.es)
				s.kick = c.es
				s.descend()
				s.focused, s.kick = false, nil
				if s.total < old {
					flights := s.touched(c.es)
					for _, st := range s.steps[n0:] {
						flights = append(flights, st.flights...)
					}
					s.steps = append(s.steps[:n0], step{flights: flights, saves: old - s.total, before: before, after: s.counts()})
					any = true
					break
				}
				s.d.copyFrom(s.saved)
				s.commit()
				s.steps = s.steps[:n0]
			}
		}
		if !any {
			return
		}
		s.descend()
	}
}

func (s *search) run() {
	s.descend()
	if !s.o.NoLookAhead {
		s.lookAhead()
	}
}

// changeWords says in words how a step changed the day.
func changeWords(a, b Counts) string {
	var parts []string
	say := func(was, is int, one string) {
		switch {
		case is < was:
			parts = append(parts, fmt.Sprintf("%d fewer %s", was-is, one))
		case is > was:
			parts = append(parts, fmt.Sprintf("%d more %s", is-was, one))
		}
	}
	say(a.Cancelled, b.Cancelled, "flights cancelled")
	say(a.NoSeat, b.NoSeat, "passengers with no seat today")
	say(a.Missed, b.Missed, "passengers who miss a connection")
	say(a.Moved, b.Moved, "passengers moved")
	say(a.DelayMin, b.DelayMin, "minutes of delay of the flights")
	say(a.PaxDelayMin, b.PaxDelayMin, "minutes of delay of the passengers")
	say(a.Ferries, b.Ferries, "ferries")
	say(a.Reserves, b.Reserves, "reserve crews")
	say(a.AircraftOut, b.AircraftOut, "aircraft out of place tonight")
	say(a.CrewOut, b.CrewOut, "crews out of place tonight")
	if len(parts) == 0 {
		return "the day has the same counts"
	}
	return "the day then has " + strings.Join(parts, ", ")
}

// plan writes the decisions as they are as a plan.
func (s *search) plan() *Plan {
	m, p, d, b := s.m, s.m.p, s.d, s.base
	pl := &Plan{Before: s.before, BeforeCount: s.was, Bound: m.bound(), Stopped: s.stopped, Steps: len(s.steps), Evaluations: m.evals}
	pl.Cost = b.bill
	pl.Cost.add(s.pax.bill)
	pl.Count = s.counts()
	pl.Out, pl.OutPassengers = m.out, m.outPax
	last := make([]int32, len(m.fl))
	for f := range last {
		last[f] = -1
	}
	for i, st := range s.steps {
		for _, f := range st.flights {
			last[f] = int32(i)
		}
	}
	paxOn, connOn := make([]int, len(m.fl)), make([]int, len(m.fl))
	for i := range m.parties {
		pm := &m.parties[i]
		for _, f := range pm.legs {
			paxOn[f] += int(pm.n)
			if len(pm.legs) > 1 {
				connOn[f] += int(pm.n)
			}
		}
	}
	tail := func(a int32) string {
		if a < 0 {
			return ""
		}
		return p.Aircraft[a].Tail
	}
	crew := func(c int32) string {
		if c < 0 || !m.crews {
			return ""
		}
		return p.Crews[c].ID
	}
	why := func(f int32, forced string) (int64, string) {
		var saves int64
		var parts []string
		if forced != "" {
			parts = append(parts, forced)
		}
		if i := last[f]; i >= 0 {
			saves = s.steps[i].saves
			parts = append(parts, changeWords(s.steps[i].before, s.steps[i].after))
		}
		return saves, strings.Join(parts, ": ")
	}
	pl.Flights = make([]FlightPlan, len(p.Flights))
	for fi := range m.fl {
		f := int32(fi)
		fm := &m.fl[f]
		id := p.Flights[fm.in].ID
		fp := FlightPlan{ID: id, Cancelled: !b.fly[f], Dep: int(b.dep[f]), Arr: int(b.arr[f]), Aircraft: tail(d.ac[f]), Crew: crew(d.cr[f]), Held: int(d.hold[f]), Why: whyWords[b.why[f]]}
		if b.fly[f] {
			fp.Delay = int(b.dep[f] - fm.dep)
		}
		pl.Flights[fm.in] = fp
		if fm.left {
			continue
		}
		mv := Move{Flight: id, Aircraft: tail(d.ac[f]), Was: tail(fm.ac0), Crew: crew(d.cr[f]), WasCrew: crew(fm.cr0), Passengers: paxOn[f], Connecting: connOn[f]}
		if !b.fly[f] {
			mv.Kind, mv.Forced, mv.Cost = MoveCancel, !d.cancel[f], b.fcost[f]+s.pax.blame[f]
			forced := ""
			if mv.Forced {
				forced = whyWords[b.why[f]]
			}
			mv.Saves, mv.Why = why(f, forced)
			pl.Moves = append(pl.Moves, mv)
			continue
		}
		if d.hold[f] > fm.first && b.dep[f] >= d.hold[f] {
			mv.Kind, mv.Minutes, mv.Cost = MoveDelay, int(b.dep[f]-fm.dep), b.fcost[f]+s.pax.blame[f]
			mv.Saves, mv.Why = why(f, "")
			pl.Moves = append(pl.Moves, mv)
		}
		if d.ac[f] != fm.ac0 {
			mv.Kind, mv.Minutes, mv.Cost = MoveSwap, 0, m.c.Swap
			if p.Aircraft[d.ac[f]].Spare {
				mv.Kind, mv.Cost = MoveSpare, 0
			}
			mv.Saves, mv.Why = why(f, "")
			pl.Moves = append(pl.Moves, mv)
		}
		if m.crews && d.cr[f] != fm.cr0 {
			mv.Kind, mv.Minutes, mv.Cost = MoveCrew, 0, m.c.CrewSwap
			if p.Crews[d.cr[f]].Reserve {
				mv.Kind, mv.Cost = MoveReserve, 0
			}
			mv.Saves, mv.Why = why(f, "")
			pl.Moves = append(pl.Moves, mv)
		}
	}
	for _, fe := range b.ferries {
		mv := Move{Kind: MoveFerry, Aircraft: tail(fe.ac), From: m.apName[fe.from], To: m.apName[fe.to], Minutes: int(fe.arr - fe.dep),
			Cost: m.c.Ferry + m.c.FerryMinute*int64(fe.arr-fe.dep), Why: "the aircraft ends the day where it must"}
		if fe.before >= 0 {
			mv.Flight = p.Flights[m.fl[fe.before].in].ID
			mv.Saves, mv.Why = why(fe.before, "")
		}
		pl.Moves = append(pl.Moves, mv)
	}
	for _, r := range b.rides {
		mv := Move{Kind: MovePosition, Crew: crew(r.cr), On: p.Flights[m.fl[r.on].in].ID, Flight: p.Flights[m.fl[r.before].in].ID,
			From: m.apName[m.fl[r.on].from], To: m.apName[m.fl[r.on].to], Cost: m.c.Position}
		mv.Saves, mv.Why = why(r.before, "")
		pl.Moves = append(pl.Moves, mv)
	}
	for _, pi := range s.pax.disrupted {
		pm := &m.parties[pi]
		pp := PartyPlan{ID: p.Parties[pm.in].ID, Count: int(pm.n), Arrives: int(s.pax.arr[pi]), Missed: s.pax.miss[pi], At: p.Flights[m.fl[pm.legs[s.pax.brk[pi]]].in].ID, Cost: s.pax.cost[pi]}
		for _, f := range s.pax.path[pi] {
			pp.Legs = append(pp.Legs, p.Flights[m.fl[f].in].ID)
		}
		if pp.Arrives >= 0 {
			pp.Late = max(pp.Arrives-int(pm.sched), 0)
		}
		pl.Parties = append(pl.Parties, pp)
	}
	sort.SliceStable(pl.Parties, func(i, j int) bool { return pl.Parties[i].ID < pl.Parties[j].ID })
	return pl
}
