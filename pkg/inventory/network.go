package inventory

import (
	"math"
	"strings"

	"github.com/adamf/jetway/pkg/pnr"
)

// Network revenue management, the bid-price kind. Leg-based control
// answers each leg on its own ladder, so a connecting passenger paying a
// through fare is accepted leg by leg even when the through fare is worth
// less than the two local passengers it displaces. Bid-price control
// values the last seat of each leg -- the fare of the cheapest class still
// open on it, the displacement cost -- and accepts an itinerary only when
// its fare covers the sum of the bid prices of the legs it uses. The bid
// prices here come from the same EMSR-b ladders that control the legs,
// which is the additive leg bid-price heuristic the textbooks give before
// the network linear programme; the numbers are the caller's, and the
// fares in the forecast must be money for the comparison to mean anything.

// LadderFares is the ladder for a cabin now and the fare of each class on
// it, for the bid price.
func (c *Controller) LadderFares(carrier, flightNum, wireDate, board, compartment string) ([]Level, map[string]float64) {
	if c == nil || c.Capacity == nil || c.Forecast == nil {
		return nil, nil
	}
	comps, ok := c.Capacity(carrier, flightNum, wireDate, board)
	if !ok {
		return nil, nil
	}
	seats, ok := comps[compartment]
	if !ok || seats <= 0 {
		return nil, nil
	}
	demand := c.Forecast(carrier, flightNum, wireDate, board, compartment, seats)
	fares := make(map[string]float64, len(demand))
	for _, d := range demand {
		fares[d.Class] = d.Fare
	}
	return c.adjusted(carrier, flightNum, wireDate, board, compartment, EMSRb(c.limit(carrier, flightNum, wireDate, board, compartment, seats), demand)), fares
}

// bidPrice is the displacement cost of one more seat in a cabin: the fare
// of the cheapest class still open under the ladder given what is sold,
// or the top fare when the ladder is shut and only the cabin's own count
// still admits. Called under the lock; the ladder and fares came from
// before it.
func (inv *Inventory) bidPrice(ladder []Level, fares map[string]float64, key string) (float64, bool) {
	if len(ladder) == 0 || len(fares) == 0 {
		return 0, false
	}
	best := math.Inf(1)
	found := false
	for at, l := range ladder {
		// Open as the inventory sells it: under its own authorisation and
		// under each one above it. Counted against its own alone, a class
		// that a higher class had closed still set the price of the seat.
		if inv.openAt(ladder, key, at) > 0 {
			if f, ok := fares[l.Class]; ok && f < best {
				best, found = f, true
			}
		}
	}
	if !found {
		// Nothing open on the ladder: the last seats are worth full fare.
		return fares[ladder[0].Class], true
	}
	return best, true
}

// itineraryFare is what the record pays for the given segments across its
// passengers, from its pricing, or false when the record is unpriced.
func itineraryFare(p *pnr.PNR, segs []*pnr.Segment) (float64, bool) {
	if p.Pricing == nil || len(p.Pricing.Passengers) == 0 {
		return 0, false
	}
	index := map[int]int{}
	for i := range p.Segments {
		index[p.Segments[i].Ref] = i
	}
	var total float64
	for _, pp := range p.Pricing.Passengers {
		for _, s := range segs {
			i, ok := index[s.Ref]
			if !ok || i >= len(pp.Segments) {
				return 0, false
			}
			total += float64(pp.Segments[i])
		}
	}
	return total, true
}

// netClass is the class a request is nested as when it is worth less than
// its own class's fare: the highest class at or below the one asked whose
// fare the value still covers, or the lowest class on the ladder when it
// covers none. The ladder comes highest fare first.
func netClass(ladder []Level, fares map[string]float64, class string, value float64) string {
	at := -1
	for i, l := range ladder {
		if strings.EqualFold(l.Class, class) {
			at = i
			break
		}
	}
	if at < 0 || len(fares) == 0 {
		return class
	}
	for i := at; i < len(ladder); i++ {
		if f, ok := fares[ladder[i].Class]; ok && value >= f {
			return ladder[i].Class
		}
	}
	return ladder[len(ladder)-1].Class
}

// NetworkValue is what a request over several legs is worth on one of
// them: its fare less the displacement cost of each other leg it uses,
// which is that leg's bid price. A connecting passenger's seat on this
// leg earns the fare and costs the network a seat on each of the others.
func NetworkValue(fare float64, displacement ...float64) float64 {
	for _, d := range displacement {
		if d > 0 {
			fare -= d
		}
	}
	return fare
}

// VirtualClass is the value class of a request on a leg under virtual
// nesting: the highest class whose floor the request's value reaches.
// floors is the least value of each class, the highest class first. The
// answer is the class's place in floors, or -1 for a value under every
// floor. A leg that is controlled by value classes sells a request when
// its value class is open, whatever fare type the request is. With the
// request's network value (NetworkValue) for the value, this is
// displacement-adjusted virtual nesting.
func VirtualClass(value float64, floors []float64) int {
	for i, f := range floors {
		if value >= f {
			return i
		}
	}
	return -1
}
