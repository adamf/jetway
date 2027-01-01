// Package inventory is a carrier's seat inventory: what each flight offers
// per cabin, what is sold, what is waitlisted, and the answer to a request
// for more.
//
// It answers the two questions a carrier's reservations system is asked
// from outside. A sell arrives as a request status on a segment and gets a
// decision -- confirmed, waitlisted, or unable -- under the same lock that
// commits the seats, so the decision and the count can never disagree. An
// availability broadcast asks what the carrier would grant without being
// asked, per class and date, and gets the seats left.
//
// Capacity is per compartment, not per booking class: a 737 has 174 seats in
// one cabin whatever letter the fare was sold under, and every class in the
// cabin draws on the same pool. Booking classes map to compartments the
// way the departure control system maps them (F, A, P, R to first; J, C, D,
// I, Z to business; the rest to economy), falling back to the cabins the
// aircraft actually has. Revenue management's controls are the caller's:
// Levels is the nested authorisation by class, and Authorized the cabin's
// overbooking limit. Without them this is the physical inventory, and a
// class is open while its cabin has a seat.
//
// The count is rebuilt from the book of record, not remembered: Seed adds
// what a stored record holds, and a carrier restarting rebuilds the day
// from its store before it answers anything. What was sold before the
// system came up is not free just because the system forgot it.
package inventory

import (
	"context"
	"fmt"
	"github.com/adamf/jetway/pkg/metrics"
	"strings"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/cabin"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/rescode"
)

// Level is one booking class's authorisation in a cabin: how many of the
// cabin's seats may be sold in this class and every class below it. Levels
// nest: the highest class carries the cabin's capacity, each lower class a
// number at or below the one above, and a class is open while its
// authorisation exceeds what is sold in it and beneath it. This is the
// serial nesting a revenue management system publishes; the numbers move
// as the flight fills and the department reconsiders.
type Level struct {
	Class      string
	Authorized int
}

// Levels returns the class ladder for a cabin, highest class first, or
// nil to sell every class while the cabin has a seat.
type Levels func(carrier, flightNum, wireDate, board, compartment string) []Level

// Capacity says how many seats a flight leg offers per compartment on a
// date. The boarding point names the leg, because a carrier flies one
// number over several legs in a day and each is its own aircraft; "" is
// accepted when the caller does not know it and means the first leg the
// carrier can name. ok false means the carrier does not fly it.
type Capacity func(carrier, flightNum, wireDate, board string) (compartments map[string]int, ok bool)

// Inventory is one carrier's seats. It implements gateway.Responder and
// gateway.Releaser.
type Inventory struct {
	// Carrier is the designator whose segments this inventory answers;
	// other carriers' segments on a shared record are not its to decide.
	Carrier string
	// Capacity is the schedule's side of the question.
	Capacity Capacity
	// WaitlistShare is how deep a waitlist a cabin takes once full, as a
	// share of its seats, at least MinWaitlist. Default a tenth and two.
	WaitlistShare float64
	MinWaitlist   int
	// Classes is the carrier's own table of booking classes by cabin.
	// Nil is the standard table (pkg/cabin).
	Classes cabin.Table
	// ClosedClasses never sell, whatever the cabin holds.
	ClosedClasses map[string]bool
	// Levels, when set, is the class ladder revenue management publishes
	// per cabin; nil sells every class to the last seat.
	Levels Levels
	// Authorized, when set, is the cabin's authorised capacity: how many
	// confirmed seats revenue management lets it hold. Over the seats is
	// overbooking, set against the passengers who will not come (see
	// overbook.go). Under them holds seats back. Nil sells the seats the
	// cabin has. A cabin sold past its seats is the departure control
	// system's to resolve at the airport.
	Authorized func(carrier, flightNum, wireDate, board, compartment string, seats int) int
	// Network, when set, adds bid-price control over the ladders: a record
	// asking for two or more of this carrier's legs at once is accepted
	// only when its fare for them covers the sum of the legs' bid prices
	// (see network.go). Unpriced records are left to the ladders alone.
	Network *Controller

	mu         sync.Mutex
	sold       map[string]int // carrier/flight/date/board/compartment
	waitlisted map[string]int
	soldClass  map[string]int // carrier/flight/date/board/compartment/class
	// classes indexes soldClass by pool, so a pool's classes are read
	// without walking every key the inventory holds.
	classes   map[string]map[string]int
	overrides map[string]string // carrier/flight/date/board/class -> forced status
	// An analyst's holds (see holds.go): a class's authorisation, by the
	// key of overrides, and a cabin's authorised capacity, by the key of
	// sold.
	holds map[string]int
	caps  map[string]int
}

// New returns an empty inventory for a carrier.
func New(carrier string, capacity Capacity) *Inventory {
	return &Inventory{Carrier: carrier, Capacity: capacity, WaitlistShare: 0.1, MinWaitlist: 2,
		sold: map[string]int{}, waitlisted: map[string]int{}, soldClass: map[string]int{}, classes: map[string]map[string]int{}, overrides: map[string]string{}}
}

// CompartmentFor maps a booking class onto the cabin it sells from, given
// the cabins the aircraft has, by the standard table of classes
// (pkg/cabin). A class of a cabin that the aircraft has not sells from
// the nearest cabin behind it, and then from the nearest in front.
func CompartmentFor(class string, compartments map[string]int) string {
	return CompartmentIn(nil, class, compartments)
}

// CompartmentIn is CompartmentFor by a carrier's own table of classes.
func CompartmentIn(t cabin.Table, class string, compartments map[string]int) string {
	return cabin.Seats(t.Of(class), func(code string) bool {
		_, ok := compartments[code]
		return ok
	})
}

func poolKey(carrier, flight, date, board, comp string) string {
	return strings.Join([]string{carrier, strings.TrimLeft(flight, "0"), strings.ToUpper(date), board, comp}, "/")
}

func classKey(carrier, flight, date, board, class string) string {
	return strings.Join([]string{carrier, strings.TrimLeft(flight, "0"), strings.ToUpper(date), board, class}, "/")
}

func (inv *Inventory) waitlistFor(seats int) int {
	w := int(float64(seats) * inv.WaitlistShare)
	if w < inv.MinWaitlist {
		w = inv.MinWaitlist
	}
	return w
}

// pool resolves a segment to its cabin and the cabin's seats.
func (inv *Inventory) pool(carrier, flight, date, board, class string) (key string, seats int, ok bool) {
	key, _, seats, ok = inv.cabin(carrier, flight, date, board, class)
	return key, seats, ok
}

func (inv *Inventory) cabin(carrier, flight, date, board, class string) (key, comp string, seats int, ok bool) {
	if inv.Capacity == nil {
		return "", "", 0, false
	}
	comps, ok := inv.Capacity(carrier, flight, date, board)
	if !ok || len(comps) == 0 {
		return "", "", 0, false
	}
	comp = CompartmentIn(inv.Classes, class, comps)
	return poolKey(carrier, flight, date, board, comp), comp, comps[comp], true
}

// limitFor asks revenue management for the authorised capacity of the
// cabin a class sells from. Like ladderFor it is called before the
// inventory's lock is taken. ok is false for a flight the carrier does not
// operate.
func (inv *Inventory) limitFor(carrier, flight, date, board, class string) (limit int, ok bool) {
	_, comp, seats, ok := inv.cabin(carrier, flight, date, board, class)
	if !ok {
		return 0, false
	}
	return inv.CabinLimit(carrier, flight, date, board, comp, seats), true
}

// ladderFor asks revenue management for a cabin's ladder. It is called
// before the inventory's lock is taken, never under it: a forecaster is
// entitled to ask the inventory what it has sold (SoldByClass), and did,
// and a ladder asked for under the lock deadlocked every decision.
func (inv *Inventory) ladderFor(carrier, flight, date, board, class string) []Level {
	if inv.Levels == nil {
		return nil
	}
	_, comp, _, ok := inv.cabin(carrier, flight, date, board, class)
	if !ok {
		return nil
	}
	return inv.held(inv.Levels(carrier, flight, date, board, comp), carrier, flight, date, board)
}

// classOpen reports how many seats the class may still sell under the
// ladder: its authorisation less what is sold in it and every class below
// it, or what a class above it has left when that is less, and never less
// than none. Without a ladder, or for a class not on
// it, the cabin's own count decides and this returns -1. The ladder comes
// from ladderFor, asked before the lock.
//
// The floor matters. The ladder is set again at every question, and a
// forecast that strengthens puts a class's authorisation under what the
// class has already sold. A negative answer here read as "no ladder" to
// the callers, and a class sold past its limit sold on to the last seat
// of the cabin.
func (inv *Inventory) classOpen(ladder []Level, carrier, flight, date, board, comp, class string) int {
	if len(ladder) == 0 {
		return -1
	}
	at := -1
	for i, l := range ladder {
		if strings.EqualFold(l.Class, class) {
			at = i
		}
	}
	if at < 0 {
		return -1
	}
	return inv.openAt(ladder, poolKey(carrier, flight, date, board, comp), at)
}

// openAt is how many seats the class at one place on a ladder may still
// sell in the cabin with the given key.
//
// A booking in a class counts against that class's authorisation and
// against the authorisation of every class above it, so the class may
// take the least of what each of them has left. Counted against its own
// alone, a low class stayed open after the class above it had closed,
// and the dearer fare's passenger bought the cheaper one.
func (inv *Inventory) openAt(ladder []Level, key string, at int) int {
	below := 0
	for _, l := range ladder[at+1:] {
		below += inv.soldClass[key+"/"+strings.ToUpper(l.Class)]
	}
	open := -1
	for j := at; j >= 0; j-- {
		below += inv.soldClass[key+"/"+strings.ToUpper(ladder[j].Class)]
		if left := max(0, ladder[j].Authorized-below); open < 0 || left < open {
			open = left
		}
	}
	return open
}

// Decide implements gateway.Responder: a status per segment awaiting one.
func (inv *Inventory) Decide(ctx context.Context, p *pnr.PNR, peer *gateway.Peer) (map[string]string, error) {
	// Revenue management's ladders first, outside the lock (see ladderFor).
	ladders := map[string][]Level{}
	limits := map[string]int{}
	fares := map[string]map[string]float64{}
	netBids := map[string]float64{}
	var asked []*pnr.Segment
	for i := range p.Segments {
		s := &p.Segments[i]
		if s.Type == pnr.SegmentAir && awaitingDecision(s.Status) && (inv.Carrier == "" || s.Carrier == inv.Carrier) {
			ladders[s.Key()] = inv.ladderFor(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)
			if l, ok := inv.limitFor(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class); ok {
				limits[s.Key()] = l
			}
			asked = append(asked, s)
			if inv.Network != nil {
				if _, comp, _, ok := inv.cabin(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class); ok {
					l, f := inv.Network.LadderFares(s.Carrier, s.FlightNum, s.WireDate, s.Board, comp)
					ladders[s.Key()], fares[s.Key()] = inv.held(l, s.Carrier, s.FlightNum, s.WireDate, s.Board), f
					if inv.Network.BidPrice != nil {
						if b, ok := inv.Network.BidPrice(s.Carrier, s.FlightNum, s.WireDate, s.Board, comp); ok {
							netBids[s.Key()] = b
						}
					}
				}
			}
		}
	}
	// What the request is worth to the carrier, by its own estimate when it
	// has one, else by the record's price.
	var worth float64
	valued, own := false, false
	if inv.Network != nil && len(asked) > 0 {
		if inv.Network.Value != nil {
			worth, valued = inv.Network.Value(p, asked, peer)
			own = valued
		}
		if !valued {
			worth, valued = itineraryFare(p, asked)
		}
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	out := map[string]string{}
	// A single leg valued by the carrier is nested by its value: the class
	// asked for, or a lower one when the value does not cover that class's
	// fare.
	nestAs := map[string]string{}
	if own && len(asked) == 1 {
		s := asked[0]
		nestAs[s.Key()] = netClass(ladders[s.Key()], fares[s.Key()], s.Class, worth/float64(max(s.Seats, 1)))
	}
	// Bid-price control for a connecting itinerary: the record's fare for
	// this carrier's legs must cover what the legs' last seats are worth.
	displaced := false
	if inv.Network != nil && len(asked) >= 2 {
		if fare, ok := worth, valued; ok {
			var bid float64
			for _, s := range asked {
				key, comp, _, ok := inv.cabin(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)
				if !ok {
					continue
				}
				_ = comp
				if b, ok := netBids[s.Key()]; ok {
					bid += b * float64(max(s.Seats, 1))
					continue
				}
				if b, ok := inv.bidPrice(ladders[s.Key()], fares[s.Key()], key); ok {
					bid += b * float64(max(s.Seats, 1))
				}
			}
			displaced = bid > 0 && fare < bid
		}
	}
	for _, s := range p.Segments {
		if s.Type != pnr.SegmentAir || (inv.Carrier != "" && s.Carrier != inv.Carrier) {
			continue
		}
		if !awaitingDecision(s.Status) {
			continue
		}
		// An analyst's forced status (SetOverride). A status that does not
		// confirm is the answer: the class is closed, or its requests go
		// to the waitlist. A status that confirms opens the class: the
		// request is not held against the class's ladder, the classes that
		// never sell or the bid price, and it is held against the
		// authorised capacity of the cabin as each request is.
		forced, opened := inv.overrides[classKey(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)]
		if opened && !rescode.ActionCode(forced).Confirmed() {
			out[s.Key()] = forced
			inv.commit(s, forced)
			continue
		}
		if !opened && (inv.ClosedClasses[s.Class] || displaced) {
			// Displaced: the through fare does not cover the seats it
			// would take from higher-paying local passengers. Unable, not
			// waitlisted; the seats exist and are being held.
			out[s.Key()] = "UC"
			continue
		}
		key, comp, seats, ok := inv.cabin(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)
		if !ok {
			// A flight the carrier does not operate on that date: unable,
			// and the requester's schedule is wrong, which UN says.
			out[s.Key()] = "UN"
			continue
		}
		// The cabin sells to its authorised capacity, which is its seats
		// unless revenue management overbooks it.
		limit := seats
		if l, ok := limits[s.Key()]; ok {
			limit = l
		}
		// The class ladder closes a class before the cabin is full: a
		// closed class is unable, not waitlisted, because the seats exist
		// and are being held for a higher fare.
		if !opened && s.Seats <= limit-inv.sold[key] {
			class := s.Class
			if as, ok := nestAs[s.Key()]; ok {
				class = as
			}
			if open := inv.classOpen(ladders[s.Key()], s.Carrier, s.FlightNum, s.WireDate, s.Board, comp, class); open >= 0 && s.Seats > open {
				out[s.Key()] = "UC"
				continue
			}
		}
		// No request is confirmed over the authorised capacity of its
		// cabin, whatever the status of its class. Until v0.1.141 a class
		// with a forced confirming status answered each request with that
		// status and counted its seats with no look at the cabin: seat 11
		// of a cabin of 10 was confirmed.
		confirm := "KK"
		if opened {
			confirm = forced
		}
		switch {
		case s.Seats <= limit-inv.sold[key]:
			inv.sold[key] += s.Seats
			inv.addClass(key, strings.ToUpper(s.Class), s.Seats)
			out[s.Key()] = confirm
		case s.Seats <= inv.waitlistFor(seats)-inv.waitlisted[key]:
			inv.waitlisted[key] += s.Seats
			out[s.Key()] = "US"
		default:
			out[s.Key()] = "UC"
		}
	}
	for _, status := range out {
		metrics.Counter("jetway_inventory_decisions_total", "sell requests answered, by status code",
			metrics.Labels{"carrier": inv.Carrier, "status": status})
	}
	return out, nil
}

// Publish registers the inventory's aggregate gauges with a registry: seats
// sold, seats waitlisted and cabins with no seat left, per carrier. They are
// read at scrape time rather than kept, because a day is a hundred thousand
// cabins and the operator wants the shape, not each one; the per-cabin
// figure revenue management works from is Snapshot.
//
// It returns a function that takes the gauges' callback out of the
// registry. Call it when the inventory is no longer used: the registry
// holds the inventory until then, and with it what Capacity, Authorized and
// Network can reach. The last values of the 3 gauges stay in the registry.
func (inv *Inventory) Publish(r *metrics.Registry) (unpublish func()) {
	return r.OnCollect(func() {
		inv.mu.Lock()
		defer inv.mu.Unlock()
		sold, waiting, full := 0, 0, 0
		for key, n := range inv.sold {
			sold += n
			parts := strings.Split(key, "/")
			if len(parts) == 5 && inv.Capacity != nil {
				if comps, ok := inv.Capacity(parts[0], parts[1], parts[2], parts[3]); ok && n >= comps[parts[4]] {
					full++
				}
			}
		}
		for _, n := range inv.waitlisted {
			waiting += n
		}
		l := metrics.Labels{"carrier": inv.Carrier}
		r.Gauge("jetway_inventory_sold_seats", "seats sold across the carrier's cabins", l, float64(sold))
		r.Gauge("jetway_inventory_waitlisted_seats", "seats on waitlists across the carrier's cabins", l, float64(waiting))
		r.Gauge("jetway_inventory_full_cabins", "cabins with no seat left", l, float64(full))
	})
}

func (inv *Inventory) commit(s pnr.Segment, status string) {
	key, _, ok := inv.pool(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)
	if !ok {
		key = poolKey(s.Carrier, s.FlightNum, s.WireDate, s.Board, CompartmentIn(inv.Classes, s.Class, nil))
	}
	switch status {
	case "KK", "KL", "TK", "HK":
		inv.sold[key] += s.Seats
		inv.addClass(key, strings.ToUpper(s.Class), s.Seats)
	case "US", "UU", "TL", "HL":
		inv.waitlisted[key] += s.Seats
	}
}

// Seed counts a segment a stored record already holds: a confirmed one into
// the cabin's sold seats, a waitlisted one into its waitlist. It is how the
// inventory is rebuilt from the book of record.
func (inv *Inventory) Seed(s pnr.Segment) {
	if s.Type != pnr.SegmentAir || (inv.Carrier != "" && s.Carrier != inv.Carrier) {
		return
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.commit(s, s.Status)
}

// Release implements gateway.Releaser: a confirmed segment cancelled gives
// its seats back; a waitlisted one leaves the waitlist.
func (inv *Inventory) Release(ctx context.Context, s pnr.Segment, was string) {
	if s.Type != pnr.SegmentAir || (inv.Carrier != "" && s.Carrier != inv.Carrier) {
		return
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	key, _, ok := inv.pool(s.Carrier, s.FlightNum, s.WireDate, s.Board, s.Class)
	if !ok {
		key = poolKey(s.Carrier, s.FlightNum, s.WireDate, s.Board, CompartmentIn(inv.Classes, s.Class, nil))
	}
	switch was {
	case "KK", "KL", "TK", "HK":
		inv.sold[key] = max(0, inv.sold[key]-s.Seats)
		inv.addClass(key, strings.ToUpper(s.Class), -s.Seats)
	case "US", "UU", "TL", "HL":
		inv.waitlisted[key] = max(0, inv.waitlisted[key]-s.Seats)
	}
}

// Reset forgets every count, before a rebuild from the store.
func (inv *Inventory) Reset() {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.sold, inv.waitlisted, inv.soldClass = map[string]int{}, map[string]int{}, map[string]int{}
	inv.classes = map[string]map[string]int{}
}

// addClass moves a class's sold count on a pool, never below zero, and
// keeps the per-pool index in step.
func (inv *Inventory) addClass(pool, class string, delta int) {
	ck := pool + "/" + class
	n := max(0, inv.soldClass[ck]+delta)
	inv.soldClass[ck] = n
	if inv.classes == nil {
		inv.classes = map[string]map[string]int{}
	}
	m := inv.classes[pool]
	if m == nil {
		if n == 0 {
			return
		}
		m = map[string]int{}
		inv.classes[pool] = m
	}
	if n == 0 {
		delete(m, class)
		if len(m) == 0 {
			delete(inv.classes, pool)
		}
		return
	}
	m[class] = n
}

// SetOverride is an analyst's hand on one class of one flight and date: a
// forced status, which is the answer that the class gives in place of the
// answer of its ladder. An empty status takes the hand off and gives the
// class back to the ladder.
//
// A status that confirms (KK, KL, TK, HK) opens the class. Its requests
// are not held against the ladder, the classes that never sell or the bid
// price, and they are confirmed with that status while the cabin is under
// its authorised capacity. At that capacity a request goes to the
// waitlist or is refused, as for each class: an open class sells to the
// level of its cabin and not past it. A status that waitlists (US, UU, TL,
// HL) puts each request on the waitlist, and each other reply (UC, UN,
// NO, TN) refuses each request.
//
// A sale over the authorised capacity is not a status of a class. A
// member of staff who puts a passenger on a full flight makes a move of
// its own, with a name and a count of its own. This inventory has no such
// move.
//
// The status must be an answer to a request: a reply code or a holding
// code. Another word is refused with an error, and the class keeps what
// it had. Until v0.1.141 such a word was kept and given to the requester
// as the status of the segment.
func (inv *Inventory) SetOverride(carrier, flight, wireDate, board, class, status string) error {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if status == "" {
		delete(inv.overrides, classKey(carrier, flight, wireDate, board, class))
		return nil
	}
	code := rescode.ActionCode(status)
	if cat := code.Category(); (cat != rescode.CatReply && cat != rescode.CatHolding) || awaitingDecision(status) {
		return fmt.Errorf("inventory: %q is not an answer to a request: a forced status is a reply or a holding code, as KK, US or UC", status)
	}
	inv.overrides[classKey(carrier, flight, wireDate, board, class)] = status
	return nil
}

// Availability reports what the carrier would grant per key: the seats left
// in the class's cabin, and open, waitlist or closed accordingly.
func (inv *Inventory) Availability(keys []avail.Key, asOf time.Time) []avail.Entry {
	ladders := make([][]Level, len(keys))
	limits := make([]int, len(keys))
	for i, k := range keys {
		ladders[i] = inv.ladderFor(k.Carrier, k.FlightNum, availWire(k), k.Board, k.Class)
		limits[i] = -1
		if l, ok := inv.limitFor(k.Carrier, k.FlightNum, availWire(k), k.Board, k.Class); ok {
			limits[i] = l
		}
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	out := make([]avail.Entry, 0, len(keys))
	for i, k := range keys {
		if inv.Carrier != "" && k.Carrier != inv.Carrier {
			continue
		}
		e := avail.Entry{Key: k, Source: avail.SourceAVS, AsOf: asOf}
		wire := availWire(k)
		if wire == "" {
			continue
		}
		if inv.ClosedClasses[k.Class] {
			e.Status = avail.Closed
			out = append(out, e)
			continue
		}
		// A forced status that does not confirm is what the class shows. A
		// class that is forced open shows the seats that its cabin has
		// left to its authorised capacity, with no look at its ladder: it
		// was shown as open with no count, also when the cabin was full.
		forced, opened := inv.overrides[classKey(k.Carrier, k.FlightNum, wire, k.Board, k.Class)]
		if code := rescode.ActionCode(forced); opened && !code.Confirmed() {
			e.Status = avail.Closed
			if code.Waitlisted() {
				e.Status = avail.Waitlist
			}
			out = append(out, e)
			continue
		}
		key, comp, seats, ok := inv.cabin(k.Carrier, k.FlightNum, wire, k.Board, k.Class)
		if !ok {
			// Not a flight the carrier operates that day: say nothing
			// rather than advertise a seat on it.
			continue
		}
		limit := seats
		if limits[i] >= 0 {
			limit = limits[i]
		}
		left := limit - inv.sold[key]
		if open := inv.classOpen(ladders[i], k.Carrier, k.FlightNum, wire, k.Board, comp, k.Class); !opened && open >= 0 && open < left {
			left = open
			if left <= 0 {
				// Closed by the ladder while the cabin has seats: not a
				// waitlist, the class is simply not for sale.
				e.Seats, e.SeatsKnown, e.Status = 0, true, avail.Closed
				out = append(out, e)
				continue
			}
		}
		e.Seats, e.SeatsKnown = max(left, 0), true
		switch {
		case left > 0:
			e.Status = avail.Open
		case inv.waitlisted[key] < inv.waitlistFor(seats):
			e.Status = avail.Waitlist
		default:
			e.Status = avail.Closed
		}
		out = append(out, e)
	}
	return out
}

// Pool is one cabin's count, for the console. Authorized is the cabin's
// authorised capacity, which is Seats unless revenue management set
// another.
type Pool struct {
	Flight, Date, Board, Compartment string
	Seats, Sold, Waitlisted          int
	Authorized                       int

	carrier, number string
}

// Snapshot lists every cabin with anything sold or waitlisted.
func (inv *Inventory) Snapshot() []Pool {
	out := inv.snapshot()
	// Revenue management is asked outside the lock, as for a decision.
	for i := range out {
		p := &out[i]
		p.Authorized = p.Seats
		if p.Seats > 0 {
			p.Authorized = inv.CabinLimit(p.carrier, p.number, p.Date, p.Board, p.Compartment, p.Seats)
		}
	}
	return out
}

func (inv *Inventory) snapshot() []Pool {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	seen := map[string]bool{}
	var out []Pool
	add := func(key string) {
		if seen[key] {
			return
		}
		seen[key] = true
		parts := strings.Split(key, "/")
		if len(parts) != 5 {
			return
		}
		p := Pool{Flight: parts[0] + parts[1], Date: parts[2], Board: parts[3], Compartment: parts[4], Sold: inv.sold[key], Waitlisted: inv.waitlisted[key],
			carrier: parts[0], number: parts[1]}
		if inv.Capacity != nil {
			if comps, ok := inv.Capacity(parts[0], parts[1], parts[2], parts[3]); ok {
				p.Seats = comps[parts[4]]
			}
		}
		out = append(out, p)
	}
	for k := range inv.sold {
		add(k)
	}
	for k := range inv.waitlisted {
		add(k)
	}
	return out
}

// awaitingDecision reports whether a segment status means somebody is
// waiting on us: HN and PN, and any request code that reached the record
// unmapped.
func awaitingDecision(status string) bool {
	if status == "HN" || status == "PN" {
		return true
	}
	return rescode.ActionCode(status).NeedsReply()
}

// SoldByClass is what a cabin has sold, class by class: the booked-to-date
// a forecaster adds its expected pickup to. Classes with nothing sold are
// absent.
func (inv *Inventory) SoldByClass(carrier, flightNum, wireDate, board, compartment string) map[string]int {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	// A pool's classes come from the index: a walk of every key the
	// inventory holds made a big book's every flight cost a scan.
	out := map[string]int{}
	for class, n := range inv.classes[poolKey(carrier, flightNum, wireDate, board, compartment)] {
		if n > 0 {
			out[class] += n
		}
	}
	return out
}

// availWire is an availability key's date as the wire writes it, DDMMM,
// or "" when the key's date does not parse.
func availWire(k avail.Key) string {
	date, err := time.Parse("2006-01-02", k.Date)
	if err != nil {
		return ""
	}
	return pnr.FormatDate(date)
}
