package recovery

import (
	"math"
	"sort"
)

// Why a flight does not fly.
const (
	whyFlies = iota
	whyCancelled
	whyNoAircraft
	whyBarred
	whyNoCrew
	whyCrewType
	whyCrewLimit
	whyAirport
)

var whyWords = [...]string{"", "the plan cancels it", "its aircraft is at another airport", "its aircraft may not fly it",
	"its crew is at another airport", "its crew may not fly the type", "its crew is over its limits", "the airports do not take it today"}

// flightM is a flight in the model: airports, aircraft and crews are
// numbers, and the flights are in the order of their scheduled times.
type flightM struct {
	from, to       int32
	dep, arr       int32
	block, first   int32
	turn           int32
	left           bool
	ac0, cr0       int32
	typ            string
	delayMin, canc int64
	in             int32
	// held is the minute to which the day holds the flight already, or 0.
	held int32
}

type partyM struct {
	legs        []int32
	n, cab      int32
	fare        int64
	dest, sched int32
	in          int32
}

type rateM struct {
	r     Rate
	count []int32
}

type airportM struct {
	noDep, noArr []Window
	arr, dep     []rateM
	connect      int32
}

// model is a problem made ready for the simulation.
type model struct {
	p  *Problem
	c  Costs
	fl []flightM
	ap []airportM
	// apName is the code of each airport.
	apName []string
	apIdx  map[string]int32
	acAt   []int32
	acMust []int32
	// acRide is the flight that brings the pilots of a ferry to each
	// aircraft (Aircraft.FerryRide): noRide with none, and badRide for a
	// name that is no flight of the problem.
	acRide []int32
	crAt   []int32
	crMust []int32
	// k is the most cabins that an aircraft has, and caps the seats of
	// each aircraft by cabin, with ncab the cabins that it has.
	k       int
	caps    [][]int32
	ncab    []int32
	parties []partyM
	// pax is the passengers of parties. out and outPax are the parties of
	// the problem that are not in parties, and their passengers.
	pax, out, outPax int
	on               [][]int32
	rank             []int32
	byFrom           [][]int32
	byTo             [][]int32
	byPair           map[uint64][]int32
	all              []int32
	blocks           map[uint64]int32
	crews            bool
	// The state of the simulation.
	sLoc, sArr, cLoc, cArr []int32
	sFlown, cFlown         []bool
	cRep                   []int32
	duty                   [][]Leg
	// The scratch of the passengers.
	// ord is the flights in the order in which the simulation flies them:
	// by the scheduled time, or by the minute that the plan holds a flight
	// to when that is later. done marks the flights that this pass has
	// flown or left.
	ord     []int32
	done    []uint32
	pass    uint32
	dl      []int32
	touched []int32
	sbrk    []int16
	sbump   []bool
	inList  []uint32
	epoch   uint32
	zero    []int32
	evals   int
}

// dec is a plan as decisions. hold is the minute before which a flight
// does not leave, and 0 for a flight that the plan does not hold.
type dec struct {
	ac, cr, ride, hold []int32
	cancel, ferry      []bool
	home               []bool
}

func (d *dec) clone() *dec {
	return &dec{ac: append([]int32(nil), d.ac...), cr: append([]int32(nil), d.cr...), ride: append([]int32(nil), d.ride...), hold: append([]int32(nil), d.hold...),
		cancel: append([]bool(nil), d.cancel...), ferry: append([]bool(nil), d.ferry...), home: append([]bool(nil), d.home...)}
}

func (d *dec) copyFrom(o *dec) {
	copy(d.ac, o.ac)
	copy(d.cr, o.cr)
	copy(d.ride, o.ride)
	copy(d.hold, o.hold)
	copy(d.cancel, o.cancel)
	copy(d.ferry, o.ferry)
	copy(d.home, o.home)
}

type ferryRec struct{ ac, from, to, dep, arr, before int32 }
type rideRec struct{ cr, on, before int32 }

// outcome is the flights of a day after the simulation.
type outcome struct {
	fly      []bool
	dep, arr []int32
	why      []uint8
	ac       []int32
	fcost    []int64
	acEnd    []int32
	crEnd    []int32
	acUsed   []bool
	crUsed   []bool
	ferries  []ferryRec
	rides    []rideRec
	bill     Bill
	cnt      Counts
}

func (m *model) newOutcome() *outcome {
	nf := len(m.fl)
	return &outcome{fly: make([]bool, nf), dep: make([]int32, nf), arr: make([]int32, nf), why: make([]uint8, nf), ac: make([]int32, nf), fcost: make([]int64, nf),
		acEnd: make([]int32, len(m.p.Aircraft)), crEnd: make([]int32, len(m.p.Crews)), acUsed: make([]bool, len(m.p.Aircraft)), crUsed: make([]bool, len(m.p.Crews))}
}

// The values of model.acRide that are no flight.
const (
	noRide  = -1
	badRide = -2
)

func pairKey(a, b int32) uint64 { return uint64(uint32(a))<<32 | uint64(uint32(b)) }

func build(p *Problem) *model {
	m := &model{p: p, c: p.Costs, apIdx: map[string]int32{}, byPair: map[uint64][]int32{}, blocks: map[uint64]int32{}}
	airport := func(name string) int32 {
		if name == "" {
			return -1
		}
		i, ok := m.apIdx[name]
		if !ok {
			i = int32(len(m.apName))
			m.apIdx[name] = i
			m.apName = append(m.apName, name)
		}
		return i
	}
	// The flights, in the order of their scheduled times.
	order := make([]int32, len(p.Flights))
	for i := range order {
		order[i] = int32(i)
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := &p.Flights[order[i]], &p.Flights[order[j]]
		if a.Dep != b.Dep {
			return a.Dep < b.Dep
		}
		return a.ID < b.ID
	})
	acIdx := map[string]int32{}
	for i, a := range p.Aircraft {
		acIdx[a.Tail] = int32(i)
		m.acAt = append(m.acAt, airport(a.At))
		m.acMust = append(m.acMust, airport(a.Must))
		m.k = max(m.k, len(a.Cabins))
	}
	m.k = max(m.k, 1)
	for _, a := range p.Aircraft {
		row := make([]int32, m.k)
		for c, n := range a.Cabins {
			row[c] = int32(n)
		}
		m.caps = append(m.caps, row)
		m.ncab = append(m.ncab, int32(max(len(a.Cabins), 1)))
	}
	crIdx := map[string]int32{}
	for i, c := range p.Crews {
		crIdx[c.ID] = int32(i)
		m.crAt = append(m.crAt, airport(c.At))
		m.crMust = append(m.crMust, airport(c.Must))
	}
	m.crews = len(p.Crews) > 0
	idx := map[string]int32{}
	for n, i := range order {
		f := &p.Flights[i]
		fm := flightM{from: airport(f.From), to: airport(f.To), dep: int32(f.Dep), arr: int32(f.Arr), block: int32(f.Arr - f.Dep), turn: int32(f.Turn), left: f.Left,
			ac0: -1, cr0: -1, typ: f.Type, delayMin: f.DelayMinute, canc: f.Cancel, in: i}
		fm.first = max(fm.dep, int32(f.Earliest))
		if !f.Left {
			fm.first = max(fm.first, int32(p.Now))
			fm.held = int32(f.Held)
		}
		if fm.turn == 0 {
			fm.turn = int32(p.Turn)
		}
		if fm.delayMin == 0 {
			fm.delayMin = p.Costs.DelayMinute
		}
		if fm.canc == 0 {
			fm.canc = p.Costs.Cancel
		}
		if a, ok := acIdx[f.Aircraft]; ok {
			fm.ac0 = a
			if fm.typ == "" {
				fm.typ = p.Aircraft[a].Type
			}
		}
		if c, ok := crIdx[f.Crew]; ok {
			fm.cr0 = c
		}
		idx[f.ID] = int32(n)
		m.fl = append(m.fl, fm)
	}
	for _, a := range p.Aircraft {
		ride := int32(noRide)
		if a.FerryRide != "" {
			ride = badRide
			if g, ok := idx[a.FerryRide]; ok {
				ride = g
			}
		}
		m.acRide = append(m.acRide, ride)
	}
	for _, name := range sortedKeys(p.Airports) {
		airport(name)
	}
	m.ap = make([]airportM, len(m.apName))
	for i, name := range m.apName {
		a := p.Airports[name]
		am := &m.ap[i]
		am.noDep = append(append([]Window(nil), a.Closed...), a.NoTakeoff...)
		am.noArr = append(append([]Window(nil), a.Closed...), a.NoLanding...)
		for _, r := range a.Arrivals {
			am.arr = append(am.arr, rateM{r: r, count: make([]int32, (max(r.To-r.From, 0)+59)/60)})
		}
		for _, r := range a.Departures {
			am.dep = append(am.dep, rateM{r: r, count: make([]int32, (max(r.To-r.From, 0)+59)/60)})
		}
		am.connect = int32(a.Connect)
		if am.connect == 0 {
			am.connect = int32(p.Connect)
		}
	}
	m.byFrom, m.byTo = make([][]int32, len(m.apName)), make([][]int32, len(m.apName))
	for f := range m.fl {
		fm := &m.fl[f]
		m.byFrom[fm.from] = append(m.byFrom[fm.from], int32(f))
		m.byTo[fm.to] = append(m.byTo[fm.to], int32(f))
		k := pairKey(fm.from, fm.to)
		m.byPair[k] = append(m.byPair[k], int32(f))
	}
	m.on = make([][]int32, len(m.fl))
	for i, pt := range p.Parties {
		pm := partyM{n: int32(pt.Count), cab: int32(max(pt.Cabin, 0)), fare: pt.Fare, in: int32(i)}
		for _, id := range pt.Legs {
			if f, ok := idx[id]; ok {
				pm.legs = append(pm.legs, f)
			}
		}
		if len(pm.legs) == 0 || pm.n <= 0 {
			m.out++
			m.outPax += max(pt.Count, 0)
			continue
		}
		m.pax += pt.Count
		last := &m.fl[pm.legs[len(pm.legs)-1]]
		pm.dest, pm.sched = last.to, last.arr
		n := int32(len(m.parties))
		for _, f := range pm.legs {
			m.on[f] = append(m.on[f], n)
		}
		m.parties = append(m.parties, pm)
	}
	// The order in which the parties get the seats that are left: the
	// highest fare by passenger first.
	byFare := make([]int32, len(m.parties))
	for i := range byFare {
		byFare[i] = int32(i)
	}
	sort.SliceStable(byFare, func(i, j int) bool {
		a, b := &m.parties[byFare[i]], &m.parties[byFare[j]]
		return a.fare*int64(b.n) > b.fare*int64(a.n)
	})
	m.rank = make([]int32, len(m.parties))
	for r, pi := range byFare {
		m.rank[pi] = int32(r)
	}
	na, nc, nf, np := len(p.Aircraft), len(p.Crews), len(m.fl), len(m.parties)
	m.sLoc, m.sArr, m.sFlown = make([]int32, na), make([]int32, na), make([]bool, na)
	m.cLoc, m.cArr, m.cFlown, m.cRep = make([]int32, nc), make([]int32, nc), make([]bool, nc), make([]int32, nc)
	m.duty = make([][]Leg, nc)
	m.dl, m.zero = make([]int32, nf*m.k), make([]int32, nf*m.k)
	m.ord, m.done = make([]int32, nf), make([]uint32, nf)
	for f := range m.ord {
		m.ord[f] = int32(f)
	}
	m.sbrk, m.sbump, m.inList = make([]int16, np), make([]bool, np), make([]uint32, np)
	m.all = make([]int32, np)
	for i := range m.all {
		m.all[i] = int32(i)
	}
	return m
}

func (m *model) start() *dec {
	nf := len(m.fl)
	d := &dec{ac: make([]int32, nf), cr: make([]int32, nf), ride: make([]int32, nf), hold: make([]int32, nf), cancel: make([]bool, nf), ferry: make([]bool, nf), home: make([]bool, len(m.p.Aircraft))}
	for f := range m.fl {
		d.ac[f], d.cr[f], d.ride[f], d.hold[f] = m.fl[f].ac0, m.fl[f].cr0, -1, m.fl[f].held
	}
	return d
}

// blockOf is the minutes of a ferry between 2 airports, or 0.
func (m *model) blockOf(from, to int32) int32 {
	if m.p.Block == nil || from < 0 || to < 0 {
		return 0
	}
	k := pairKey(from, to)
	b, ok := m.blocks[k]
	if !ok {
		b = int32(m.p.Block(m.apName[from], m.apName[to]))
		m.blocks[k] = b
	}
	return b
}

// ferryOut is the first minute at which an aircraft can leave as a ferry
// from where the simulation has it, before the airports are asked. An
// aircraft that has flown a flight leaves after its turn and the notice.
// An aircraft that has flown none is where the problem has it, and the
// problem says when its pilots are with it: from Aircraft.FerryFrom, and
// Problem.Sit minutes after the flight Aircraft.FerryRide lands in this
// pass. ok is false when no pilots come to it there: the problem says so,
// or the flight that they ride does not fly or is not flown yet.
func (m *model) ferryOut(a int32, o *outcome) (out int32, ok bool) {
	p := m.p
	out = m.sArr[a]
	notice := int32(p.Now + p.FerryNotice)
	if m.sFlown[a] {
		return max(out+int32(p.Turn), notice), true
	}
	from := p.Aircraft[a].FerryFrom
	g := m.acRide[a]
	if from < 0 || g == badRide {
		return 0, false
	}
	if from > 0 {
		notice = int32(max(from, p.Now))
	}
	if g != noRide {
		if m.done[g] != m.pass || !o.fly[g] {
			return 0, false
		}
		notice = max(notice, o.arr[g]+int32(p.Sit))
	}
	return max(out, notice), true
}

// allowed says an aircraft may fly a flight: its type is the type sold or
// may stand in for it, and nothing bars it.
func (m *model) allowed(a int32, f int32) bool {
	ac, fm := &m.p.Aircraft[a], &m.fl[f]
	if ac.Type != fm.typ && fm.typ != "" && (m.p.Substitute == nil || !m.p.Substitute(ac.Type, fm.typ)) {
		return false
	}
	return ac.Bars == nil || ac.Bars(m.p.Flights[fm.in]) == ""
}

// qualified says a crew may fly an aircraft's type.
func (m *model) qualified(c, a int32) bool {
	types := m.p.Crews[c].Types
	if len(types) == 0 {
		return true
	}
	for _, t := range types {
		if t == m.p.Aircraft[a].Type {
			return true
		}
	}
	return false
}

// window moves a flight of block minutes from an airport to another to
// the first minute at or after t at which the 2 airports take it: no
// closure and no night rule at either end.
func (m *model) window(from, to, block, t int32) int32 {
	for range 16 {
		moved := false
		for _, w := range m.ap[from].noDep {
			if w.has(t) {
				t, moved = int32(w.To), true
			}
		}
		for _, w := range m.ap[to].noArr {
			if w.has(t + block) {
				t, moved = int32(w.To)-block, true
			}
		}
		if !moved {
			break
		}
	}
	return t
}

// slot gives a flight the first place of a rate at or after t, and takes
// the place when take is set.
func slot(rates []rateM, t int32, take bool) int32 {
	for i := range rates {
		r := &rates[i]
		if int(t) < r.r.From || int(t) >= r.r.To {
			continue
		}
		h := (int(t) - r.r.From) / 60
		for h < len(r.count) && int(r.count[h]) >= r.r.PerHour {
			h++
			t = int32(r.r.From + 60*h)
		}
		if h < len(r.count) && take {
			r.count[h]++
		}
	}
	return t
}

// simulate flies the day under a set of decisions.
func (m *model) simulate(d *dec, o *outcome) {
	p, c := m.p, &m.c
	m.evals++
	m.pass++
	// A flight that the plan holds is flown at the place of its new time
	// among the others. The order changes little from pass to pass.
	key := func(f int32) int32 { return max(m.fl[f].dep, d.hold[f]) }
	for i := 1; i < len(m.ord); i++ {
		f := m.ord[i]
		j := i
		for ; j > 0; j-- {
			g := m.ord[j-1]
			if kg, kf := key(g), key(f); kg < kf || (kg == kf && g < f) {
				break
			}
			m.ord[j] = g
		}
		m.ord[j] = f
	}
	for a := range p.Aircraft {
		m.sLoc[a], m.sArr[a], m.sFlown[a] = m.acAt[a], int32(p.Aircraft[a].Free), false
		o.acUsed[a] = false
	}
	for i := range p.Crews {
		m.cLoc[i], m.cArr[i], m.cFlown[i] = m.crAt[i], int32(p.Crews[i].Free), false
		m.duty[i] = append(m.duty[i][:0], p.Crews[i].Flown...)
		m.cRep[i] = -1
		if len(p.Crews[i].Flown) > 0 {
			m.cRep[i] = int32(p.Crews[i].Report)
		}
		o.crUsed[i] = false
	}
	for i := range m.ap {
		for j := range m.ap[i].arr {
			clear(m.ap[i].arr[j].count)
		}
		for j := range m.ap[i].dep {
			clear(m.ap[i].dep[j].count)
		}
	}
	o.ferries, o.rides = o.ferries[:0], o.rides[:0]
	var bill Bill
	var cnt Counts
	end := int32(math.MaxInt32)
	if p.End > 0 {
		end = int32(p.End)
	}
	for _, f := range m.ord {
		fm := &m.fl[f]
		a, cr := d.ac[f], d.cr[f]
		o.ac[f], o.fcost[f] = a, 0
		m.done[f] = m.pass
		no := func(why uint8) {
			o.fly[f], o.why[f], o.dep[f], o.arr[f] = false, why, fm.dep, fm.arr
			o.fcost[f] = fm.canc
			bill.Cancel += fm.canc
			cnt.Cancelled++
		}
		if fm.left {
			o.fly[f], o.why[f], o.dep[f], o.arr[f] = true, whyFlies, fm.first, fm.first+fm.block
			if a >= 0 {
				m.sLoc[a], m.sArr[a], m.sFlown[a], o.acUsed[a] = fm.to, o.arr[f], true, true
			}
			if cr >= 0 {
				if m.cRep[cr] < 0 {
					m.cRep[cr] = fm.dep - int32(p.ReportLead)
				}
				m.cLoc[cr], m.cArr[cr], m.cFlown[cr], o.crUsed[cr] = fm.to, o.arr[f], true, true
				m.duty[cr] = append(m.duty[cr], Leg{Flight: p.Flights[fm.in].ID, Dep: int(o.dep[f]), Arr: int(o.arr[f])})
			}
			continue
		}
		switch {
		case d.cancel[f]:
			no(whyCancelled)
			continue
		case a < 0:
			no(whyNoAircraft)
			continue
		case m.crews && cr < 0:
			no(whyNoCrew)
			continue
		case m.crews && !m.qualified(cr, a):
			no(whyCrewType)
			continue
		}
		t := max(fm.first, d.hold[f])
		// The crew: where it is, and the flight that it rides to come.
		rode := int32(-1)
		crewAt, crewReady := int32(-1), int32(0)
		if m.crews {
			crewAt, crewReady = m.cLoc[cr], m.cArr[cr]
			if m.cFlown[cr] {
				crewReady += int32(p.Sit)
			}
			if g := d.ride[f]; crewAt != fm.from && g >= 0 && m.done[g] == m.pass && o.fly[g] && m.fl[g].from == crewAt && m.fl[g].to == fm.from && o.dep[g] >= crewReady {
				rode = g
				crewAt, crewReady = fm.from, o.arr[g]+int32(p.Sit)
			}
			if crewAt != fm.from {
				no(whyNoCrew)
				continue
			}
			t = max(t, crewReady)
		}
		// The aircraft: where it is, and the ferry that brings it.
		acAt, acReady := m.sLoc[a], m.sArr[a]
		if m.sFlown[a] {
			acReady += fm.turn
		}
		var fe ferryRec
		ferried := false
		if acAt != fm.from {
			blk := m.blockOf(acAt, fm.from)
			out, pilots := m.ferryOut(a, o)
			if !d.ferry[f] || blk <= 0 || !pilots {
				no(whyNoAircraft)
				continue
			}
			out = m.window(acAt, fm.from, blk, out)
			fe = ferryRec{ac: a, from: acAt, to: fm.from, dep: out, arr: out + blk, before: f}
			ferried = true
			acReady = fe.arr + fm.turn
		}
		t = max(t, acReady)
		t = m.window(fm.from, fm.to, fm.block, t)
		t = slot(m.ap[fm.from].dep, t, false)
		t = slot(m.ap[fm.to].arr, t+fm.block, false) - fm.block
		t = m.window(fm.from, fm.to, fm.block, t)
		ac := &p.Aircraft[a]
		switch {
		case t+fm.block > end:
			no(whyAirport)
			continue
		case ac.Until > 0 && int(t+fm.block) > ac.Until:
			no(whyBarred)
			continue
		case a != fm.ac0 && !m.allowed(a, f):
			no(whyBarred)
			continue
		}
		if m.crews {
			rep := m.cRep[cr]
			legs := m.duty[cr]
			if rode >= 0 {
				if rep < 0 {
					rep = o.dep[rode] - int32(p.ReportLead)
				}
				legs = append(legs, Leg{Flight: p.Flights[m.fl[rode].in].ID, Dep: int(o.dep[rode]), Arr: int(o.arr[rode]), Ride: true})
			}
			if rep < 0 {
				rep = t - int32(p.ReportLead)
			}
			legs = append(legs, Leg{Flight: p.Flights[fm.in].ID, Dep: int(t), Arr: int(t + fm.block)})
			if p.Legal != nil && !p.Legal(&p.Crews[cr], int(rep), legs) {
				m.duty[cr] = legs[:len(m.duty[cr])]
				no(whyCrewLimit)
				continue
			}
			m.duty[cr], m.cRep[cr] = legs, rep
			m.cLoc[cr], m.cArr[cr], m.cFlown[cr] = fm.to, t+fm.block, true
			if rode >= 0 {
				o.rides = append(o.rides, rideRec{cr: cr, on: rode, before: f})
				bill.Position += c.Position
				cnt.Rides++
			}
			if !o.crUsed[cr] {
				o.crUsed[cr] = true
				if p.Crews[cr].Reserve {
					bill.Reserve += c.Reserve
					cnt.Reserves++
				}
			}
			if cr != fm.cr0 && !p.Crews[cr].Reserve {
				bill.CrewSwap += c.CrewSwap
			}
		}
		slot(m.ap[fm.from].dep, t, true)
		slot(m.ap[fm.to].arr, t+fm.block, true)
		if ferried {
			o.ferries = append(o.ferries, fe)
			bill.Ferry += c.Ferry + c.FerryMinute*int64(fe.arr-fe.dep)
			cnt.Ferries++
		}
		o.fly[f], o.why[f], o.dep[f], o.arr[f] = true, whyFlies, t, t+fm.block
		m.sLoc[a], m.sArr[a], m.sFlown[a] = fm.to, t+fm.block, true
		if !o.acUsed[a] {
			o.acUsed[a] = true
			if ac.Spare {
				bill.Spare += c.Spare
				cnt.Spares++
			}
		}
		if a != fm.ac0 && !ac.Spare {
			bill.Swap += c.Swap
		}
		late := t - fm.dep
		cnt.DelayMin += int(late)
		if int(late) > c.Grace {
			cnt.Late++
			o.fcost[f] = fm.delayMin * int64(int(late)-c.Grace)
			bill.Delay += o.fcost[f]
		}
	}
	for a := range p.Aircraft {
		must := m.acMust[a]
		if must >= 0 && m.sLoc[a] != must && d.home[a] {
			if blk := m.blockOf(m.sLoc[a], must); blk > 0 {
				out, pilots := m.ferryOut(int32(a), o)
				out = m.window(m.sLoc[a], must, blk, out)
				if pilots && out+blk <= end && (p.Aircraft[a].Until == 0 || int(out+blk) <= p.Aircraft[a].Until) {
					o.ferries = append(o.ferries, ferryRec{ac: int32(a), from: m.sLoc[a], to: must, dep: out, arr: out + blk, before: -1})
					bill.Ferry += c.Ferry + c.FerryMinute*int64(blk)
					cnt.Ferries++
					m.sLoc[a] = must
				}
			}
		}
		o.acEnd[a] = m.sLoc[a]
		if must >= 0 && m.sLoc[a] != must {
			cost := p.Aircraft[a].MustCost
			if cost == 0 {
				cost = c.AircraftOut
			}
			bill.AircraftOut += cost
			cnt.AircraftOut++
		}
	}
	for i := range p.Crews {
		o.crEnd[i] = m.cLoc[i]
		if must := m.crMust[i]; must >= 0 && m.cLoc[i] != must {
			bill.CrewOut += c.CrewOut
			cnt.CrewOut++
		}
	}
	o.bill, o.cnt = bill, cnt
}

// paxState is the parties of a day after the simulation.
type paxState struct {
	use  []int32
	path [][]int32
	cost []int64
	arr  []int32
	brk  []int16
	at   []int32
	miss []bool
	bump []bool
	bill Bill
	cnt  Counts
	// blame is the cost of the parties by the flight where each trip
	// breaks or ends late. need is the most minutes that a flight must
	// wait for the parties that miss it, and need1 the fewest.
	blame       []int64
	need, need1 []int32
	disrupted   []int32
}

func (m *model) newPax() *paxState {
	np, nf := len(m.parties), len(m.fl)
	return &paxState{use: make([]int32, nf*m.k), path: make([][]int32, np), cost: make([]int64, np), arr: make([]int32, np), brk: make([]int16, np), at: make([]int32, np),
		miss: make([]bool, np), bump: make([]bool, np), blame: make([]int64, nf), need: make([]int32, nf), need1: make([]int32, nf)}
}

// seatIdx is the place of a party's cabin on a flight in the tables of
// seats: the party's own cabin, or the last cabin of a smaller aircraft.
func (m *model) seatIdx(o *outcome, f, cab int32) int {
	a := o.ac[f]
	if a < 0 {
		return int(f) * m.k
	}
	return int(f)*m.k + int(min(cab, m.ncab[a]-1))
}

func (m *model) seatsLeft(o *outcome, use []int32, f, cab int32) int32 {
	a := o.ac[f]
	if a < 0 {
		return 0
	}
	c := min(cab, m.ncab[a]-1)
	i := int(f)*m.k + int(c)
	return m.caps[a][c] - use[i] - m.dl[i]
}

func (m *model) take(i int, n int32) {
	if m.dl[i] == 0 {
		m.touched = append(m.touched, int32(i))
	}
	m.dl[i] += n
}

func (m *model) resetDelta() {
	for _, i := range m.touched {
		m.dl[i] = 0
	}
	m.touched = m.touched[:0]
}

// walk is the number of legs of a party's trip that the party flies as
// booked: all of them, or those before a flight that does not fly or a
// connection that it misses.
func (m *model) walk(pm *partyM, o *outcome) int16 {
	for i, f := range pm.legs {
		if !o.fly[f] {
			return int16(i)
		}
		if i > 0 && !m.fl[f].left && o.arr[pm.legs[i-1]]+m.ap[m.fl[f].from].connect > o.dep[f] {
			return int16(i)
		}
	}
	return int16(len(pm.legs))
}

func (m *model) lateCost(n int32, late int32) (minutes, steps int64) {
	if late <= 0 {
		return 0, 0
	}
	var step int64
	for _, s := range m.c.Late {
		if int(late) >= s.Minutes && s.Cost > step {
			step = s.Cost
		}
	}
	return int64(n) * m.c.PaxMinute * int64(late), int64(n) * step
}

// route is the 1 or 2 flights that bring a party from an airport to its
// destination first, with seats for it, leaving at t or later. With
// wishes, wish is a flight that would bring the party sooner if it left
// wait minutes later, within Problem.MaxHold, and -1 when no flight
// would.
func (m *model) route(o *outcome, use []int32, at, dest, t, n, cab int32, wishes bool) (g1, g2, arr, wish, wait int32) {
	g1, g2, wish, arr = -1, -1, -1, math.MaxInt32
	if m.p.End > 0 {
		arr = int32(m.p.End) + 1
	}
	hold, wishArr := int32(0), int32(math.MaxInt32)
	if wishes {
		hold = int32(m.p.MaxHold)
	}
	for _, g := range m.byPair[pairKey(at, dest)] {
		if !o.fly[g] || m.fl[g].left || m.seatsLeft(o, use, g, cab) < n {
			continue
		}
		switch {
		case o.dep[g] >= t:
			if o.arr[g] < arr {
				g1, arr = g, o.arr[g]
			}
		case o.dep[g]+hold >= t:
			if w := t - o.dep[g]; o.arr[g]+w < wishArr {
				wish, wait, wishArr = g, w, o.arr[g]+w
			}
		}
	}
	pair := func(g, h int32) {
		ready := o.arr[g] + m.ap[m.fl[g].to].connect
		switch {
		case o.dep[h] >= ready:
			if o.arr[h] < arr && m.seatsLeft(o, use, g, cab) >= n && m.seatsLeft(o, use, h, cab) >= n {
				g1, g2, arr = g, h, o.arr[h]
			}
		case o.dep[h]+hold >= ready:
			if w := ready - o.dep[h]; o.arr[h]+w < wishArr && m.seatsLeft(o, use, g, cab) >= n && m.seatsLeft(o, use, h, cab) >= n {
				wish, wait, wishArr = h, w, o.arr[h]+w
			}
		}
	}
	// The flights by the end that has fewer of them.
	if len(m.byFrom[at]) <= len(m.byTo[dest]) {
		for _, g := range m.byFrom[at] {
			via := m.fl[g].to
			if !o.fly[g] || m.fl[g].left || via == dest || o.dep[g] < t || o.arr[g]+m.ap[via].connect >= arr {
				continue
			}
			for _, h := range m.byPair[pairKey(via, dest)] {
				if o.fly[h] && !m.fl[h].left {
					pair(g, h)
				}
			}
		}
	} else {
		for _, h := range m.byTo[dest] {
			via := m.fl[h].from
			if !o.fly[h] || m.fl[h].left || via == at {
				continue
			}
			for _, g := range m.byPair[pairKey(at, via)] {
				if o.fly[g] && !m.fl[g].left && o.dep[g] >= t {
					pair(g, h)
				}
			}
		}
	}
	if wishArr >= arr {
		wish = -1
	}
	return g1, g2, arr, wish, wait
}

// flow carries the parties of a list on the flights of an outcome. use is
// the seats that the other parties have. check is the flights where a
// cabin can be too small for its parties, and nil is each flight. With
// rec, it writes what became of each party of the list there.
func (m *model) flow(o *outcome, list []int32, use []int32, check []int32, rec *paxState) (bill Bill, cnt Counts) {
	m.epoch++
	for _, pi := range list {
		pm := &m.parties[pi]
		b := m.walk(pm, o)
		m.sbrk[pi], m.sbump[pi], m.inList[pi] = b, false, m.epoch
		for _, f := range pm.legs[:b] {
			m.take(m.seatIdx(o, f, pm.cab), pm.n)
		}
	}
	// A cabin with more parties than seats leaves the parties of the
	// lowest fares.
	bump := func(f int32) {
		a := o.ac[f]
		if !o.fly[f] || a < 0 {
			return
		}
		for c := int32(0); c < m.ncab[a]; c++ {
			i := int(f)*m.k + int(c)
			over := use[i] + m.dl[i] - m.caps[a][c]
			if over <= 0 {
				continue
			}
			var on []int32
			for _, pi := range m.on[f] {
				pm := &m.parties[pi]
				if m.inList[pi] != m.epoch || min(pm.cab, m.ncab[a]-1) != c {
					continue
				}
				for _, g := range pm.legs[:m.sbrk[pi]] {
					if g == f && !m.fl[f].left {
						on = append(on, pi)
					}
				}
			}
			sort.Slice(on, func(x, y int) bool { return m.rank[on[x]] > m.rank[on[y]] })
			for _, pi := range on {
				if over <= 0 {
					break
				}
				pm := &m.parties[pi]
				at := 0
				for j, g := range pm.legs {
					if g == f {
						at = j
					}
				}
				for _, g := range pm.legs[at:m.sbrk[pi]] {
					m.take(m.seatIdx(o, g, pm.cab), -pm.n)
				}
				m.sbrk[pi], m.sbump[pi] = int16(at), true
				over -= pm.n
			}
		}
	}
	if check == nil {
		for f := range m.fl {
			bump(int32(f))
		}
	} else {
		for _, f := range check {
			bump(f)
		}
	}
	var broken []int32
	for _, pi := range list {
		pm := &m.parties[pi]
		b := int(m.sbrk[pi])
		if b < len(pm.legs) {
			broken = append(broken, pi)
			continue
		}
		last := pm.legs[b-1]
		late := max(o.arr[last]-pm.sched, 0)
		mins, steps := m.lateCost(pm.n, late)
		bill.PaxDelay += mins
		bill.PaxLate += steps
		cnt.PaxDelayMin += int(pm.n) * int(late)
		cnt.Kept += int(pm.n)
		if rec != nil {
			rec.path[pi], rec.cost[pi], rec.arr[pi], rec.brk[pi], rec.at[pi], rec.miss[pi], rec.bump[pi] = pm.legs, mins+steps, o.arr[last], int16(b), -1, false, false
			rec.blame[last] += mins + steps
		}
	}
	sort.Slice(broken, func(x, y int) bool { return m.rank[broken[x]] < m.rank[broken[y]] })
	for _, pi := range broken {
		pm := &m.parties[pi]
		b := int(m.sbrk[pi])
		lost := pm.legs[b]
		at, t := m.fl[lost].from, max(m.fl[lost].dep, int32(m.p.Now))
		missed := false
		if b > 0 {
			t = max(o.arr[pm.legs[b-1]]+m.ap[at].connect, int32(m.p.Now))
			missed = o.fly[lost] && !m.sbump[pi]
		}
		var cost int64
		if missed {
			cost += int64(pm.n) * m.c.Misconnect
			bill.Misconnect += int64(pm.n) * m.c.Misconnect
			cnt.Missed += int(pm.n)
		}
		g1, g2, arr, wish, wait := m.route(o, use, at, pm.dest, t, pm.n, pm.cab, rec != nil)
		if g1 >= 0 {
			m.take(m.seatIdx(o, g1, pm.cab), pm.n)
			if g2 >= 0 {
				m.take(m.seatIdx(o, g2, pm.cab), pm.n)
			}
			late := max(arr-pm.sched, 0)
			mins, steps := m.lateCost(pm.n, late)
			bill.PaxDelay += mins
			bill.PaxLate += steps
			bill.Moved += int64(pm.n) * m.c.Moved
			cnt.PaxDelayMin += int(pm.n) * int(late)
			cnt.Moved += int(pm.n)
			cost += mins + steps + int64(pm.n)*m.c.Moved
		} else {
			arr = -1
			lostFare := int64(float64(pm.fare)*m.c.FareLost + 0.5)
			bill.NoSeat += int64(pm.n) * m.c.NoSeat
			bill.FareLost += lostFare
			cnt.NoSeat += int(pm.n)
			cost += int64(pm.n)*m.c.NoSeat + lostFare
		}
		if rec != nil {
			path := append([]int32(nil), pm.legs[:b]...)
			if g1 >= 0 {
				path = append(path, g1)
			}
			if g2 >= 0 {
				path = append(path, g2)
			}
			rec.path[pi], rec.cost[pi], rec.arr[pi], rec.brk[pi], rec.at[pi], rec.miss[pi], rec.bump[pi] = path, cost, arr, int16(b), at, missed, m.sbump[pi]
			rec.blame[lost] += cost
			if wish >= 0 {
				// A flight that the party would be on if it waited.
				rec.blame[wish] += cost
				rec.need[wish] = max(rec.need[wish], wait)
				if rec.need1[wish] == 0 || wait < rec.need1[wish] {
					rec.need1[wish] = wait
				}
			}
			if missed {
				if wait := t - o.dep[lost]; wait > 0 && int(wait) <= m.p.MaxHold {
					rec.need[lost] = max(rec.need[lost], wait)
					if rec.need1[lost] == 0 || wait < rec.need1[lost] {
						rec.need1[lost] = wait
					}
				}
			}
			rec.disrupted = append(rec.disrupted, pi)
		}
	}
	return bill, cnt
}

// full works out the parties of a whole day.
func (m *model) full(o *outcome, rec *paxState) {
	clear(rec.blame)
	clear(rec.need)
	clear(rec.need1)
	rec.disrupted = rec.disrupted[:0]
	m.resetDelta()
	rec.bill, rec.cnt = m.flow(o, m.all, m.zero, nil, rec)
	copy(rec.use, m.dl)
	m.resetDelta()
}

// bound is a cost that no plan of the problem can be under: each flight
// leaves when the airports and its slot let it, with an aircraft and a
// crew there, or is cancelled when that costs less. A party with a
// flight that no airport takes today is moved or has no seat.
func (m *model) bound() int64 {
	end := int32(math.MaxInt32)
	if m.p.End > 0 {
		end = int32(m.p.End)
	}
	var sum int64
	cannot := make([]bool, len(m.fl))
	for f := range m.fl {
		fm := &m.fl[f]
		if fm.left {
			continue
		}
		t := m.window(fm.from, fm.to, fm.block, fm.first)
		if t+fm.block > end {
			cannot[f] = true
			sum += fm.canc
			continue
		}
		var delay int64
		if late := int(t - fm.dep); late > m.c.Grace {
			delay = fm.delayMin * int64(late-m.c.Grace)
		}
		sum += min(delay, fm.canc)
	}
	least := min(m.c.Moved, m.c.NoSeat)
	for i := range m.parties {
		for _, f := range m.parties[i].legs {
			if cannot[f] {
				sum += int64(m.parties[i].n) * least
				break
			}
		}
	}
	return sum
}
