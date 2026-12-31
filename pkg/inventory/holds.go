package inventory

import (
	"sort"
	"strings"

	"github.com/adamf/jetway/pkg/cabin"
	"github.com/adamf/jetway/pkg/rescode"
)

// An analyst's holds over the optimiser.
//
// Revenue management works out a cabin's ladder and its authorised
// capacity again at every question. An analyst who knows something the
// forecast does not (a convention in town, a rival's sale, a group about
// to cancel) sets a number by hand, and that number stands until the
// analyst lifts it. Inventory systems call this an analyst override, or a
// hold on the level.
//
// A hold on a class fixes its authorisation: how many of the cabin's
// bookings may be in that class and every class below it. The ladder
// stays nested around the hold. A class below a held class may take no
// more than it, and a class above it may take no less, because a seat a
// low fare may have, a higher fare may have too. Where two holds
// disagree, the higher class's stands.
//
// A hold on a cabin fixes its authorised capacity: the bookings the cabin
// may hold. Over the seats is overbooking by hand, and under them holds
// seats back, for a weight restriction say.

// SetAuthorization holds one class's authorisation on one departure at n
// bookings. A negative n lifts the hold and gives the class back to the
// optimiser.
func (inv *Inventory) SetAuthorization(carrier, flight, wireDate, board, class string, n int) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	key := classKey(carrier, flight, wireDate, board, strings.ToUpper(class))
	if n < 0 {
		delete(inv.holds, key)
		return
	}
	if inv.holds == nil {
		inv.holds = map[string]int{}
	}
	inv.holds[key] = n
}

// SetCapacity holds one cabin's authorised capacity on one departure at n
// bookings. A negative n lifts the hold.
func (inv *Inventory) SetCapacity(carrier, flight, wireDate, board, compartment string, n int) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	key := poolKey(carrier, flight, wireDate, board, strings.ToUpper(compartment))
	if n < 0 {
		delete(inv.caps, key)
		return
	}
	if inv.caps == nil {
		inv.caps = map[string]int{}
	}
	inv.caps[key] = n
}

// CabinLimit is the bookings a cabin may hold: the analyst's hold when
// there is one, else what Authorized answers, else the seats. A
// Controller whose ladder is to nest under a held capacity takes this as
// its Authorized.
func (inv *Inventory) CabinLimit(carrier, flight, wireDate, board, compartment string, seats int) int {
	inv.mu.Lock()
	n, held := inv.caps[poolKey(carrier, flight, wireDate, board, compartment)]
	inv.mu.Unlock()
	if held {
		return n
	}
	if inv.Authorized == nil {
		return seats
	}
	return max(inv.Authorized(carrier, flight, wireDate, board, compartment, seats), 0)
}

// held applies the analyst's holds to a cabin's ladder and keeps it
// nested. It returns the ladder it was given when no class is held.
func (inv *Inventory) held(ladder []Level, carrier, flight, wireDate, board string) []Level {
	if len(ladder) == 0 {
		return ladder
	}
	inv.mu.Lock()
	if len(inv.holds) == 0 {
		inv.mu.Unlock()
		return ladder
	}
	out := make([]Level, len(ladder))
	copy(out, ladder)
	pinned := make([]bool, len(out))
	any := false
	for i, l := range out {
		if n, ok := inv.holds[classKey(carrier, flight, wireDate, board, strings.ToUpper(l.Class))]; ok {
			out[i].Authorized, pinned[i], any = n, true, true
		}
	}
	inv.mu.Unlock()
	if !any {
		return ladder
	}
	// A class above a held class may take no less than it.
	floor := 0
	for i := len(out) - 1; i >= 0; i-- {
		if pinned[i] {
			floor = max(floor, out[i].Authorized)
		} else if out[i].Authorized < floor {
			out[i].Authorized = floor
		}
	}
	// A class may take no more than the class above it.
	for i := 1; i < len(out); i++ {
		if out[i].Authorized > out[i-1].Authorized {
			out[i].Authorized = out[i-1].Authorized
		}
	}
	return out
}

// ClassView is one booking class of a cabin as an analyst reads it.
type ClassView struct {
	Class string
	// Authorized is the bookings the class and every class below it may
	// hold, with the analyst's holds applied. Optimal is what the
	// optimiser gave before them. Both are -1 when the cabin has no
	// ladder and sells every class to the last seat.
	Authorized, Optimal int
	// Sold is the bookings in this class. Open is how many more the
	// class may take now, under the ladder and under the cabin's limit.
	Sold, Open int
	// Status is the forced status when the class has an override (UC for
	// closed), and Held says the authorisation is an analyst's hold.
	Status string
	Held   bool
}

// CabinView is one cabin of a departure as an analyst reads it.
type CabinView struct {
	Compartment string
	// Seats is the cabin's seats and Limit the bookings it may hold: its
	// authorised capacity. Optimal is the limit before an analyst's hold,
	// and LimitHeld says there is one.
	Seats, Limit, Optimal int
	LimitHeld             bool
	Sold, Waitlisted      int
	// Classes is the ladder, highest class first, then any class with
	// bookings that the ladder does not name.
	Classes []ClassView
}

// Departure is the cabins of one departure: what each may hold, what each
// class has sold and may still sell, and the holds in force. ok is false
// for a flight the carrier does not operate.
func (inv *Inventory) Departure(carrier, flight, wireDate, board string) (cabins []CabinView, ok bool) {
	if inv.Capacity == nil {
		return nil, false
	}
	comps, ok := inv.Capacity(carrier, flight, wireDate, board)
	if !ok || len(comps) == 0 {
		return nil, false
	}
	names := make([]string, 0, len(comps))
	for c := range comps {
		names = append(names, c)
	}
	// From the front of the aircraft: first, business, premium economy
	// and the main cabin.
	sort.Slice(names, func(i, j int) bool {
		ri, rj := cabin.Rank(names[i]), cabin.Rank(names[j])
		iok, jok := ri >= 0, rj >= 0
		if iok && jok {
			return ri < rj
		}
		if iok != jok {
			return iok
		}
		return names[i] < names[j]
	})
	// Revenue management is asked outside the lock, as for a decision.
	type asked struct {
		raw, ladder    []Level
		limit, optimal int
	}
	answers := make([]asked, len(names))
	for i, comp := range names {
		a := &answers[i]
		if inv.Levels != nil {
			a.raw = inv.Levels(carrier, flight, wireDate, board, comp)
		}
		a.ladder = inv.held(a.raw, carrier, flight, wireDate, board)
		a.optimal = comps[comp]
		if inv.Authorized != nil {
			a.optimal = max(inv.Authorized(carrier, flight, wireDate, board, comp, comps[comp]), 0)
		}
		a.limit = inv.CabinLimit(carrier, flight, wireDate, board, comp, comps[comp])
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	for i, comp := range names {
		a := answers[i]
		key := poolKey(carrier, flight, wireDate, board, comp)
		v := CabinView{Compartment: comp, Seats: comps[comp], Limit: a.limit, Optimal: a.optimal, Sold: inv.sold[key], Waitlisted: inv.waitlisted[key]}
		_, v.LimitHeld = inv.caps[key]
		left := max(a.limit-v.Sold, 0)
		seen := map[string]bool{}
		for k, l := range a.ladder {
			class := strings.ToUpper(l.Class)
			seen[class] = true
			cv := ClassView{Class: class, Authorized: l.Authorized, Optimal: a.raw[k].Authorized, Sold: inv.soldClass[key+"/"+class]}
			cv.Open = min(left, inv.classOpen(a.ladder, carrier, flight, wireDate, board, comp, class))
			cv.Status = inv.overrides[classKey(carrier, flight, wireDate, board, class)]
			_, cv.Held = inv.holds[classKey(carrier, flight, wireDate, board, class)]
			// A forced status that confirms opens the class to what the
			// cabin has left. Each other forced status sells nothing.
			switch forced := rescode.ActionCode(cv.Status); {
			case cv.Status == "" && inv.ClosedClasses[class]:
				cv.Open = 0
			case cv.Status == "":
			case forced.Confirmed():
				cv.Open = left
			default:
				cv.Open = 0
			}
			v.Classes = append(v.Classes, cv)
		}
		var rest []string
		for class, n := range inv.classes[key] {
			if n > 0 && !seen[class] {
				rest = append(rest, class)
			}
		}
		sort.Strings(rest)
		for _, class := range rest {
			cv := ClassView{Class: class, Authorized: -1, Optimal: -1, Sold: inv.soldClass[key+"/"+class], Open: left}
			cv.Status = inv.overrides[classKey(carrier, flight, wireDate, board, class)]
			if (cv.Status == "" && inv.ClosedClasses[class]) || (cv.Status != "" && !rescode.ActionCode(cv.Status).Confirmed()) {
				cv.Open = 0
			}
			v.Classes = append(v.Classes, cv)
		}
		cabins = append(cabins, v)
	}
	return cabins, true
}

// Lift takes every hold and every forced status off one departure: its
// classes go back to the optimiser and its cabins to their authorised
// capacity. A system that flies the same flight number on the same date
// more than once calls it when a departure is over.
func (inv *Inventory) Lift(carrier, flight, wireDate, board string) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	prefix := classKey(carrier, flight, wireDate, board, "")
	for k := range inv.overrides {
		if strings.HasPrefix(k, prefix) {
			delete(inv.overrides, k)
		}
	}
	for k := range inv.holds {
		if strings.HasPrefix(k, prefix) {
			delete(inv.holds, k)
		}
	}
	for k := range inv.caps {
		if strings.HasPrefix(k, prefix) {
			delete(inv.caps, k)
		}
	}
}

// LiftAll takes every hold and every forced status off every departure. A
// system that sells one date again and again calls it when the date
// begins again, so that an analyst's hold on yesterday's flight is not
// on today's.
func (inv *Inventory) LiftAll() {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.overrides = map[string]string{}
	inv.holds, inv.caps = nil, nil
}
