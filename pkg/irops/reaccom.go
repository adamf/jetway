package irops

// Reaccommodation: the rest of the trip, and the host's own passengers.
//
// The first engine in this package moves a passenger to another flight
// over the same city pair. That is 1 of the things a reaccommodation desk
// does. This file adds the other 2.
//
// A routing. When no flight over the pair has a seat, the passenger goes
// another way: over a connection, or on another carrier. A Router gives
// the ways in the order the airline prefers them, and each is 1 leg or
// more. The engine holds every leg of a routing before it lets the old
// itinerary go, and gives back what it took when 1 leg is refused.
//
// The rest of the trip. A passenger who was to connect off the cancelled
// flight is moved for the whole of what is left: the cancelled leg and the
// legs that connected to it. A leg that the new routing does not use is
// cancelled, so that no passenger holds a seat on a flight they cannot
// reach. A leg that the new routing uses again is kept as it is held.
//
// The host. A distribution system hears of a cancellation in a schedule
// message, and the gateway queues its bookings. The airline that cancels
// the flight sends that message and receives none. Reaccommodate is its
// side: it queues the bookings in its own book and works them at once.
//
// What is specified and what is not. The status codes are AIRIMP's, as
// pkg/rescode has them. The industry's rule for a passenger whose flight
// does not operate is IATA Resolution 735d, on an involuntary change of
// carrier, routing, class or type of fare. Its text is in the paid
// Resolutions Manual and was not read: nothing here claims to follow it.
// The order of the passengers, the order of the routings and what counts
// as a connection are each airline's practice. Each is a seam here, with a
// default that is named as a default. No standard sets how a
// reaccommodation function works inside a reservation system.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/rescode"
	"github.com/adamf/jetway/pkg/store"
)

// Routing is one way to carry a passenger over the rest of a trip: 1
// flight, or 2 or more that connect.
type Routing struct {
	Legs []Candidate
	// Kind is the Router's own word for what sort of alternative this is,
	// such as "own flight" or "partner". The engine copies it to the
	// outcome and does not read it.
	Kind string
}

// Describe renders the routing for notes and logs.
func (r Routing) Describe() string {
	parts := make([]string, len(r.Legs))
	for i, c := range r.Legs {
		parts[i] = c.Describe()
	}
	return strings.Join(parts, ", ")
}

// Trip is the part of a journey that a cancelled flight breaks.
type Trip struct {
	// Board is where the passenger starts from and Off is where the trip
	// ends: the cancelled leg's own points, or wider when the record has
	// legs that connect to it.
	Board, Off string
	// Dead is the segment on the cancelled flight.
	Dead pnr.Segment
	// Held are the trip's segments as the record holds them, in the order
	// they are flown, with the dead one among them. A routing may name a
	// held flight again, and the passenger then keeps that seat.
	Held []pnr.Segment
	// Seats is the size of the party.
	Seats int
}

// Router is where routings come from.
type Router interface {
	// Routings lists the ways to carry the party from the trip's start to
	// its end, the one the airline prefers first. The first leg of each
	// boards at Trip.Board, the last lands at Trip.Off, and each leg
	// boards where the leg before it lands.
	Routings(ctx context.Context, t Trip) ([]Routing, error)
}

// RouterFunc adapts a function to Router.
type RouterFunc func(ctx context.Context, t Trip) ([]Routing, error)

// Routings implements Router.
func (f RouterFunc) Routings(ctx context.Context, t Trip) ([]Routing, error) { return f(ctx, t) }

// FlightRef names one departure of a flight.
type FlightRef struct {
	Carrier, FlightNum string
	// Date is the departure date. Board narrows a flight number that
	// flies 2 legs or more to the leg that leaves from there.
	Date  time.Time
	Board string
}

// Describe renders the departure for notes and logs.
func (f FlightRef) Describe() string {
	s := fmt.Sprintf("%s%s %s", f.Carrier, f.FlightNum, pnr.FormatDate(f.Date))
	if f.Board != "" {
		s += " from " + f.Board
	}
	return s
}

// DefaultMaxConnect is the longest wait between 2 flights that the engine
// still reads as a connection when it works out the rest of a trip. A
// longer wait is a stopover: the passenger meant to be there. 24 hours is
// the usual line in fare rules for international travel. It is a default,
// and fare rules for travel inside North America use 4 hours.
const DefaultMaxConnect = 24 * time.Hour

func (e *Engine) maxConnect() time.Duration {
	if e.MaxConnect > 0 {
		return e.MaxConnect
	}
	return DefaultMaxConnect
}

// clock is a segment's departure and arrival as the record states them:
// its date with the HHMM times. The record has local times and no offset.
// An arrival that reads earlier than the departure is taken as the next
// day. ok is false when the segment has no times.
func clock(s *pnr.Segment) (dep, arr time.Time, ok bool) {
	d, okd := hhmm(s.DepartTime)
	a, oka := hhmm(s.ArriveTime)
	if s.Depart.IsZero() || !okd {
		return time.Time{}, time.Time{}, false
	}
	dep = s.Depart.Truncate(24 * time.Hour).Add(d)
	if !oka {
		return dep, time.Time{}, false
	}
	arr = s.Depart.Truncate(24 * time.Hour).Add(a)
	if arr.Before(dep) {
		arr = arr.Add(24 * time.Hour)
	}
	return dep, arr, true
}

func hhmm(s string) (time.Duration, bool) {
	if len(s) != 4 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n/100 > 23 || n%100 > 59 {
		return 0, false
	}
	return time.Duration(n/100)*time.Hour + time.Duration(n%100)*time.Minute, true
}

// connects says the record's segment b is flown as a connection off a:
// it boards where a lands, and no later than the longest connection. With
// no times on the record, the dates decide.
func (e *Engine) connects(a, b *pnr.Segment) bool {
	if a.Off == "" || a.Off != b.Board {
		return false
	}
	_, arr, oka := clock(a)
	dep, _, _ := clock(b)
	if oka && !dep.IsZero() {
		gap := dep.Sub(arr)
		return gap >= 0 && gap <= e.maxConnect()
	}
	if a.Depart.IsZero() || b.Depart.IsZero() {
		return a.WireDate == b.WireDate
	}
	gap := b.Depart.Sub(a.Depart)
	return gap >= 0 && gap <= e.maxConnect()
}

// departed says a segment's flight has left, so the passenger is no longer
// where it boards.
func (e *Engine) departed(s *pnr.Segment) bool {
	if e.Departed != nil {
		return e.Departed(*s)
	}
	now := time.Now().UTC()
	if e.Now != nil {
		now = e.Now()
	}
	if dep, _, _ := clock(s); !dep.IsZero() {
		return !now.Before(dep)
	}
	return !s.Depart.IsZero() && s.Depart.Truncate(24*time.Hour).Before(now.Truncate(24*time.Hour))
}

// trip works out what the cancelled segment breaks: the segment, the
// segments that connect onward from it, and the segments that connect
// into it whose flights have not left. It returns the trip and the
// record's own segments of it.
func (e *Engine) trip(rec *pnr.PNR, dead *pnr.Segment) (Trip, []*pnr.Segment) {
	var live []*pnr.Segment
	for i := range rec.Segments {
		s := &rec.Segments[i]
		if s.Type == pnr.SegmentAir && s.Status != "XX" {
			live = append(live, s)
		}
	}
	// The order they are flown in. A segment that an earlier rebooking
	// added is at the end of the record and may be flown first.
	sort.SliceStable(live, func(i, j int) bool {
		di, _, _ := clock(live[i])
		dj, _, _ := clock(live[j])
		if di.IsZero() || dj.IsZero() {
			return live[i].Depart.Before(live[j].Depart)
		}
		return di.Before(dj)
	})
	at := -1
	for i, s := range live {
		if s.Ref == dead.Ref {
			at = i
		}
	}
	if at < 0 {
		return Trip{Board: dead.Board, Off: dead.Off, Dead: *dead, Held: []pnr.Segment{*dead}, Seats: dead.Seats}, []*pnr.Segment{dead}
	}
	first, last := at, at
	// A point the trip has been through is not on the way: a segment that
	// comes back to one is the way home, and no connection.
	seen := map[string]bool{dead.Board: true, dead.Off: true}
	for last+1 < len(live) && e.connects(live[last], live[last+1]) && !seen[live[last+1].Off] {
		last++
		seen[live[last].Off] = true
	}
	for first > 0 && e.connects(live[first-1], live[first]) && !seen[live[first-1].Board] && !e.departed(live[first-1]) {
		first--
		seen[live[first].Board] = true
	}
	span := live[first : last+1]
	t := Trip{Board: span[0].Board, Off: span[len(span)-1].Off, Dead: *dead, Seats: dead.Seats}
	for _, s := range span {
		t.Held = append(t.Held, *s)
	}
	return t, span
}

// sameFlight says a candidate is the flight of a segment that the record
// holds.
func sameFlight(c Candidate, s *pnr.Segment) bool {
	return c.Carrier == s.Carrier && store.NormaliseFlightKey(c.Carrier+c.FlightNum) == store.NormaliseFlightKey(s.Carrier+s.FlightNum) &&
		c.Board == s.Board && c.Off == s.Off && pnr.FormatDate(c.Depart) == s.WireDate
}

// chained says a routing's legs go from the trip's start to its end with
// no gap.
func chained(r Routing, t Trip) bool {
	if len(r.Legs) == 0 || r.Legs[0].Board != t.Board || r.Legs[len(r.Legs)-1].Off != t.Off {
		return false
	}
	for i := 1; i < len(r.Legs); i++ {
		if r.Legs[i].Board != r.Legs[i-1].Off {
			return false
		}
	}
	return true
}

// order is the classes to ask for on a leg: the one the candidate names,
// or the passenger's own and then the fallbacks.
func (e *Engine) order(c Candidate, own string) []string {
	if c.Class != "" {
		return []string{c.Class}
	}
	if e.ClassOrder != nil {
		return e.ClassOrder(own)
	}
	return e.classesFor(own)
}

// reroute moves a booking over the first routing whose every leg can be
// held. It is Rebook for an engine that has a Router.
func (e *Engine) reroute(ctx context.Context, it *store.QueueItem, rec *pnr.PNR, dead *pnr.Segment) (*Outcome, error) {
	t, span := e.trip(rec, dead)
	routings, err := e.Routes.Routings(ctx, t)
	if err != nil {
		return nil, err
	}
	locator := rec.RecordLocator
	cancel := func(refs []int, reason string) {
		if len(refs) == 0 {
			return
		}
		if _, err := e.Gateway.Cancel(ctx, locator, gateway.CancelOptions{Segments: refs, By: e.By, Reason: reason}); err != nil && !errors.Is(err, gateway.ErrNothingToCancel) {
			e.log().Warn("irops: could not cancel", "locator", locator, "refs", refs, "err", err)
		}
	}
	tried := 0
	for _, r := range routings {
		if tried >= e.max() {
			break
		}
		if !chained(r, t) {
			e.log().Debug("irops: a routing does not cover the trip", "locator", locator, "routing", r.Describe())
			continue
		}
		uses := false
		for _, c := range r.Legs {
			uses = uses || sameFlight(c, dead)
		}
		if uses {
			continue
		}
		tried++
		kept := map[int]bool{}
		var added []int
		var legs []string
		var now []pnr.Segment
		class := ""
		held := true
		for _, c := range r.Legs {
			// A leg that the record already holds stays as it is held.
			var have *pnr.Segment
			for _, s := range span {
				if s.Ref != dead.Ref && sameFlight(c, s) {
					have = s
				}
			}
			if have != nil {
				kept[have.Ref] = true
				legs = append(legs, have.Describe())
				now = append(now, *have)
				continue
			}
			ref, took := 0, ""
			var got pnr.Segment
			for _, cl := range e.order(c, dead.Class) {
				if e.Gateway.Avail != nil {
					if d, _ := e.Gateway.Avail.Decide(avail.NewKey(c.Carrier, c.FlightNum, c.Depart, c.Board, c.Off, cl), t.Seats); d == avail.Refuse {
						continue
					}
				}
				sg := e.ask(ctx, locator, c, cl, keptBrand(dead, c), t.Seats, "rebooked from "+dead.Describe()+": "+it.Reason)
				if sg.Ref == 0 {
					continue
				}
				if rescode.ActionCode(sg.Status).Confirmed() {
					ref, got, took = sg.Ref, sg, cl
					break
				}
				// Waitlisted, refused or not answered: the request comes
				// off the record. A routing is held whole or not at all.
				cancel([]int{sg.Ref}, "not confirmed: "+sg.Status)
			}
			if ref == 0 {
				held = false
				break
			}
			added = append(added, ref)
			legs = append(legs, got.Describe())
			now = append(now, got)
			if class == "" {
				class = took
			}
		}
		if !held {
			cancel(added, "the routing could not be held whole")
			continue
		}
		var drop []int
		var dropped []pnr.Segment
		for _, s := range span {
			if !kept[s.Ref] {
				drop = append(drop, s.Ref)
				if s.Ref != dead.Ref {
					dropped = append(dropped, *s)
				}
			}
		}
		cancel(drop, "flight cancelled; rebooked onto "+r.Describe())
		note := fmt.Sprintf("rebooked %s -> %s", dead.Describe(), strings.Join(legs, ", "))
		if err := e.Queues.Work(ctx, it.ID, e.By, note); err != nil {
			e.log().Warn("irops: rerouted but could not work the queue item", "locator", locator, "err", err)
		}
		e.log().Info("irops: rerouted", "locator", locator, "from", dead.Describe(), "to", strings.Join(legs, ", "), "kind", r.Kind, "tried", tried)
		e.advise(ctx, rec, added, note)
		e.Notify.Notify(ctx, rec, notify.Event{Kind: notify.Moved, Segment: *dead, To: now})
		return &Outcome{Locator: locator, From: dead.Describe(), To: strings.Join(legs, ", "), Class: class, Tried: tried,
			Kind: r.Kind, Legs: legs, Kept: len(kept), Seats: t.Seats, Held: now, Dropped: dropped}, nil
	}
	return nil, ErrNoAlternative
}

// keptBrand is the brand that a passenger keeps on a new flight: the
// brand of the cancelled segment when the same carrier sells the new
// flight. A brand is a carrier's own product, so a flight that another
// carrier sells has none.
func keptBrand(dead *pnr.Segment, c Candidate) string {
	if dead == nil || !strings.EqualFold(dead.Carrier, c.Carrier) {
		return ""
	}
	return dead.Brand
}

// ask puts a leg on the record in a class and a brand, and waits for the
// answer. It returns the segment as it stands then. Its Ref is 0 when
// the leg could not be put on the record at all.
func (e *Engine) ask(ctx context.Context, locator string, c Candidate, class, brand string, seats int, reason string) pnr.Segment {
	wire := pnr.FormatDate(c.Depart)
	seg := gateway.BookingSegment{
		Carrier: c.Carrier, FlightNum: c.FlightNum, Class: class, Brand: brand, Date: wire,
		Board: c.Board, Off: c.Off, Seats: seats,
		DepartTime: c.DepartTime, ArriveTime: c.ArriveTime,
	}
	updated, err := e.Gateway.AddSegment(ctx, locator, seg, e.By, reason)
	if err != nil {
		e.log().Debug("irops: leg refused", "locator", locator, "candidate", c.Describe(), "class", class, "err", err)
		return pnr.Segment{}
	}
	var out pnr.Segment
	for _, s := range updated.Segments {
		if s.Carrier == c.Carrier && s.FlightNum == c.FlightNum && s.Board == c.Board && s.Off == c.Off && s.WireDate == wire && s.Class == class && s.Status != "XX" {
			out = s
		}
	}
	if out.Ref == 0 {
		return pnr.Segment{}
	}
	out.Status, _ = e.awaitAnswer(ctx, locator, out.Ref)
	if e.OnAsked != nil {
		e.OnAsked(c, class, out.Status)
	}
	return out
}

// Reaccommodate is the airline's own side of a cancellation: it moves
// every booking that this system holds on a flight that will not fly.
// Each booking goes on the schedule-change queue and is worked at once.
// One that is moved has its item worked. One that nothing could carry
// stays on the queue for a person, and is in the result with the reason.
//
// Call it again for the same flight, with another Router or after seats
// have come free, to try the bookings that are still on the flight.
//
// The bookings are worked in the order Before gives, or first booked
// first. A booking that Moves refuses is left alone: another system holds
// it and moves it.
func (e *Engine) Reaccommodate(ctx context.Context, f FlightRef, reason string) ([]Outcome, error) {
	if e.Queues == nil {
		return nil, errors.New("irops: reaccommodation needs a queue manager")
	}
	wire := pnr.FormatDate(f.Date)
	limit := e.FlightLimit
	if limit <= 0 {
		limit = 5000
	}
	recs, err := e.Store.FindPNRsByFlight(ctx, f.Carrier+f.FlightNum, wire, limit)
	if err != nil {
		return nil, fmt.Errorf("irops: find the bookings on %s: %w", f.Describe(), err)
	}
	if len(recs) >= limit {
		// Silence here would read as "these are all the passengers".
		e.log().Warn("irops: a cancelled flight has more bookings than one pass may move", "flight", f.Describe(), "limit", limit)
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if e.Before != nil {
			return e.Before(recs[i], recs[j])
		}
		if !recs[i].CreatedAt.Equal(recs[j].CreatedAt) {
			return recs[i].CreatedAt.Before(recs[j].CreatedAt)
		}
		return recs[i].RecordLocator < recs[j].RecordLocator
	})
	// told is the reason as a passenger is told it: the caller's words, and
	// nothing when the caller gave none.
	told := reason
	if reason == "" {
		reason = f.Describe() + " cancelled"
	}
	var out []Outcome
	for _, rec := range recs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if e.Moves != nil && !e.Moves(rec) {
			continue
		}
		for i := range rec.Segments {
			seg := &rec.Segments[i]
			if !store.SegmentOnFlight(seg, f.Carrier+f.FlightNum, wire) || (f.Board != "" && seg.Board != f.Board) {
				continue
			}
			// A passenger on the waitlist holds no seat to be moved from.
			if !rescode.ActionCode(seg.Status).Confirmed() {
				continue
			}
			if _, err := e.Queues.PlaceForSegment(ctx, rec, seg, store.QueueScheduleChange, codeCancelled, seg.Describe()+": "+reason, ""); err != nil {
				e.log().Warn("irops: could not queue a booking", "locator", rec.RecordLocator, "err", err)
				continue
			}
			items, err := e.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange, PNRID: rec.ID})
			if err != nil {
				e.log().Warn("irops: could not read a booking's queue items", "locator", rec.RecordLocator, "err", err)
				continue
			}
			var it *store.QueueItem
			for _, x := range items {
				if x.Pending() && x.Code == codeCancelled && x.SegmentRef == seg.Ref {
					it = x
				}
			}
			if it == nil {
				continue
			}
			o, err := e.Rebook(ctx, it)
			switch {
			case err == nil:
				if e.OnRebooked != nil {
					e.OnRebooked(ctx, it, *o)
				}
			case errors.Is(err, ErrWaitlisted):
				o.Left = "waitlisted, no seat confirmed"
			case errors.Is(err, ErrNoAlternative):
				o = &Outcome{Locator: rec.RecordLocator, From: seg.Describe(), Left: "no alternative with a seat"}
			default:
				e.log().Warn("irops: reaccommodation failed", "locator", rec.RecordLocator, "err", err)
				o = &Outcome{Locator: rec.RecordLocator, From: seg.Describe(), Left: err.Error()}
			}
			if o.Seats == 0 {
				o.Seats = seg.Seats
			}
			if o.Left != "" {
				// The passengers of a booking that nothing could carry are
				// told of the cancellation. Those who were moved were told
				// of their new flights when they were moved.
				e.Notify.Notify(ctx, rec, notify.Event{Kind: notify.Cancelled, Segment: *seg, Reason: told})
			}
			out = append(out, *o)
		}
	}
	return out, nil
}
