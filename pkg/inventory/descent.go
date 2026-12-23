package inventory

import (
	"math"
	"sort"
)

// The network programme of a whole schedule.
//
// NetworkBidPrices solves the deterministic programme with a dense
// simplex, which is right for one connecting point over a few hours: a
// hundred legs and a thousand products. A carrier's whole day, priced
// at each data collection point of the booking window, is thousands of
// legs and tens of thousands of products, many times over. DualPrices
// is for that. It works on the programme's dual, where each leg has one
// number:
//
//	minimise  sum of capacity(l) x price(l)
//	        + sum of demand(p) x max(0, fare(p) - prices of p's legs)
//	over      price(l) >= 0
//
// By the duality of linear programmes the least value of this is the
// most revenue the programme can allocate, and the prices that reach it
// are the simplex's duals: the bid prices. With every price but one
// held, the best value of that one is found exactly. Each product over
// the leg is worth its fare less the prices of its other legs, which is
// its displacement-adjusted value on this leg. The leg's price is the
// value of the product that takes its last seat when the products are
// seated in order of value, or nothing when they do not fill it. That
// is one leg's step, and DualPrices takes it leg after leg until no
// price moves.
//
// Steps of that kind can stop short of the least value where 2 legs
// share a product whose value is exactly their 2 prices: neither price
// can move alone. Two things are done about that. The first passes are
// made on a smoothed form of the dual, in which a product's term bends
// at the point where its value meets the prices and does not break
// there. The bend is made sharper pass by pass. The last passes are on
// the dual as it is, and between them price is moved from one leg of
// such a pair to the other where that lowers the dual. The answer is a
// feasible point of the dual in every case, so the value it gives is an
// upper bound on the programme's revenue.
//
// The method is this package's own and has no standing but its tests.
// They hold it against the simplex over networks small enough for both:
// the bound is within 1 part in 2,000 of the simplex's optimum, and
// within 1 part in 200 when the same network is priced 16 times in
// sequence, each time from the prices before and by the last passes
// alone. It prices the examples that are worked by hand exactly.
// Without the smoothed passes the worst of the same networks is 1 part
// in 166 over, and without the moves between 2 legs the example of
// NetworkBidPrices' own test is priced at 150.65 and 149.35 for legs
// that are worth 150 each.

// The smoothing's width is a share of the highest fare: wide at first,
// halved each round, and narrow at the end. Started from prices that
// are near the answer, there is 1 narrow round.
const (
	smoothFirst = 1.0 / 8
	smoothWarm  = 1.0 / 512
	smoothLast  = 1.0 / 1000
)

// DualPrices is the bid price of each leg of a network by descent on
// the dual of the deterministic programme, and the value of the dual at
// those prices, which bounds the programme's revenue from above. It
// takes what NetworkBidPrices takes. A leg that no itinerary uses is
// priced at 0, and a leg with no capacity is priced at the highest
// value of a product over it.
func DualPrices(capacity map[string]float64, its []Itinerary) (bids map[string]float64, bound float64) {
	return DualPricesFrom(capacity, its, nil, false)
}

// DualPricesFrom is DualPrices started from prices that are thought to
// be near the answer: those of the same network a little earlier in its
// booking window. A leg that start does not name starts at 0. With a
// start, the descent is 1 narrow smoothed round and the last passes.
// near says that the network has moved little since start was worked
// out, as from one data collection point to the next: the descent is
// then the last passes alone, which is several times quicker and a
// little further from the optimum.
func DualPricesFrom(capacity map[string]float64, its []Itinerary, start map[string]float64, near bool) (bids map[string]float64, bound float64) {
	names := make([]string, 0, len(capacity))
	for l := range capacity {
		names = append(names, l)
	}
	sort.Strings(names)
	index := make(map[string]int, len(names))
	for i, l := range names {
		index[l] = i
	}
	n := len(names)
	room := make([]float64, n)
	price := make([]float64, n)
	for i, l := range names {
		room[i] = math.Max(0, capacity[l])
		if v := start[l]; v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) {
			price[i] = v
		}
	}
	// The products, each with the legs it uses that have a capacity.
	type product struct {
		fare, demand float64
		legs         []int32
	}
	var products []product
	over := make([][]int32, n) // the products over each leg
	top := 0.0
	free := 0.0 // the revenue of products that use no leg with a capacity
	for _, it := range its {
		if !(it.Fare > 0) || !(it.Demand > 0) || math.IsInf(it.Fare, 0) || math.IsInf(it.Demand, 0) {
			continue
		}
		p := product{fare: it.Fare, demand: it.Demand}
		for _, l := range it.Legs {
			if i, ok := index[l]; ok {
				seen := false
				for _, j := range p.legs {
					seen = seen || int(j) == i
				}
				if !seen {
					p.legs = append(p.legs, int32(i))
				}
			}
		}
		if len(p.legs) == 0 {
			free += p.fare * p.demand
			continue
		}
		for _, i := range p.legs {
			over[i] = append(over[i], int32(len(products)))
		}
		products = append(products, p)
		top = math.Max(top, p.fare)
	}
	bids = make(map[string]float64, n)
	if len(products) == 0 {
		for _, l := range names {
			bids[l] = 0
		}
		return bids, free
	}
	// A leg whose products cannot fill it has no price whatever the
	// others are, and takes no part.
	live := make([]int, 0, n)
	for i := range over {
		var want float64
		for _, k := range over[i] {
			want += products[k].demand
		}
		if want > room[i] {
			live = append(live, i)
		} else {
			price[i] = 0
		}
	}
	// value is a product's worth on a leg: its fare less the prices of
	// its other legs.
	value := func(k int32, leg int) float64 {
		p := &products[k]
		v := p.fare
		for _, j := range p.legs {
			if int(j) != leg {
				v -= price[j]
			}
		}
		return v
	}
	vals := make([]float64, 0, 64)
	// smooth is one leg's step on the smoothed dual: the price at which
	// the products' smoothed take of the leg equals its room. The take
	// falls as the price rises, and the price is found by Newton's
	// method inside a bracket that halves when a step leaves it.
	smooth := func(i int, tau float64) float64 {
		vals = vals[:0]
		hi := 0.0
		for _, k := range over[i] {
			v := value(k, i)
			vals = append(vals, v)
			hi = math.Max(hi, v)
		}
		if room[i] <= 0 {
			return hi
		}
		take := func(x float64) (taken, slope float64) {
			for at, k := range over[i] {
				z := (x - vals[at]) / tau
				switch {
				case z > 36:
				case z < -36:
					taken += products[k].demand
				default:
					s := 1 / (1 + math.Exp(z))
					taken += products[k].demand * s
					slope += products[k].demand * s * (1 - s) / tau
				}
			}
			return
		}
		if taken, _ := take(0); taken <= room[i] {
			return 0
		}
		lo := 0.0
		hi += 40 * tau
		x := math.Min(math.Max(price[i], lo), hi)
		for it := 0; it < 60; it++ {
			taken, slope := take(x)
			if taken > room[i] {
				lo = x
			} else {
				hi = x
			}
			next := (lo + hi) / 2
			if slope > 0 {
				if step := x + (taken-room[i])/slope; step > lo && step < hi {
					next = step
				}
			}
			if math.Abs(next-x) < tau*1e-3 || hi-lo < tau*1e-3 {
				return next
			}
			x = next
		}
		return x
	}
	type worth struct{ value, demand float64 }
	var order []worth
	// exact is one leg's step on the dual as it is. The prices that are
	// best for the leg are a range, and the step moves the price into
	// the range by the least amount.
	exact := func(i int) float64 {
		order = order[:0]
		for _, k := range over[i] {
			if v := value(k, i); v > 0 {
				order = append(order, worth{v, products[k].demand})
			}
		}
		sort.Slice(order, func(a, b int) bool { return order[a].value > order[b].value })
		var seated float64
		low, high := 0.0, 0.0
		filled := false
		for at := 0; at < len(order); {
			v := order[at].value
			var here float64
			for ; at < len(order) && order[at].value == v; at++ {
				here += order[at].demand
			}
			if seated+here > room[i] {
				// The products of this value take the last seat.
				low, high, filled = v, v, true
				break
			}
			seated += here
			if seated == room[i] {
				// The leg is exactly full: any price from the next value
				// up to this one is best.
				high, filled = v, true
				if at < len(order) {
					low = order[at].value
				}
				break
			}
		}
		if !filled {
			return 0
		}
		return math.Min(math.Max(price[i], low), high)
	}
	tau := top * smoothFirst
	switch {
	case start != nil && near:
		tau = 0
	case start != nil:
		tau = top * smoothWarm
	}
	for ; tau > top*smoothLast; tau /= 2 {
		for pass := 0; pass < 20; pass++ {
			moved := 0.0
			for _, i := range live {
				x := smooth(i, tau)
				moved = math.Max(moved, math.Abs(x-price[i]))
				price[i] = x
			}
			if moved < tau*0.05 {
				break
			}
		}
	}
	isLive := make([]bool, n)
	for _, i := range live {
		isLive[i] = true
	}
	uses := func(k int32, leg int) bool {
		for _, j := range products[k].legs {
			if int(j) == leg {
				return true
			}
		}
		return false
	}
	type event struct{ at, demand float64 }
	var events []event
	// shift moves price from one leg to another, by the amount that is
	// best with every other price held. It is the step that one price
	// cannot take alone: 2 legs share a product that is worth exactly
	// their 2 prices, so the product's term does not change along the
	// move, and the move is paid for by the other products of the 2
	// legs. Raising the price of leg up by an amount and lowering that of
	// leg down by the same changes the dual at the rate of up's room less
	// down's, less the demand over up alone that is still worth seating,
	// plus the demand over down alone that is worth seating. The rate
	// rises as products over up drop out and products over down come in,
	// and the move stops where it is no longer under 0.
	shift := func(up, down int) float64 {
		if price[down] <= 0 {
			return 0
		}
		rate := room[up] - room[down]
		events = events[:0]
		for _, k := range over[up] {
			if uses(k, down) {
				continue
			}
			if v := value(k, up) - price[up]; v > 0 {
				rate -= products[k].demand
				events = append(events, event{v, products[k].demand})
			}
		}
		for _, k := range over[down] {
			if uses(k, up) {
				continue
			}
			if v := value(k, down) - price[down]; v >= 0 {
				rate += products[k].demand
			} else {
				events = append(events, event{-v, products[k].demand})
			}
		}
		if rate >= 0 {
			return 0
		}
		sort.Slice(events, func(a, b int) bool { return events[a].at < events[b].at })
		by := price[down]
		for _, e := range events {
			if e.at >= by {
				break
			}
			if rate += e.demand; rate >= 0 {
				by = e.at
				break
			}
		}
		price[up] += by
		price[down] -= by
		return by
	}
	// dual is the value of the dual at the prices as they stand.
	dual := func() float64 {
		v := free
		for i := range price {
			v += room[i] * price[i]
		}
		for k := range products {
			p := &products[k]
			worth := p.fare
			for _, j := range p.legs {
				worth -= price[j]
			}
			if worth > 0 {
				v += p.demand * worth
			}
		}
		return v
	}
	// The pairs: the products over 2 legs that both have a price to
	// find.
	var pairs []int32
	for k := range products {
		if p := &products[k]; len(p.legs) == 2 && isLive[p.legs[0]] && isLive[p.legs[1]] {
			pairs = append(pairs, int32(k))
		}
	}
	// The last passes: each leg's own step until no price moves by a
	// thousandth of a cent in a fare of 1,000, then the moves between 2
	// legs, and again while the dual falls by 1 part in 10 million.
	bound = dual()
	for round := 0; round < 40; round++ {
		for pass := 0; pass < 100; pass++ {
			moved := 0.0
			for _, i := range live {
				x := exact(i)
				moved = math.Max(moved, math.Abs(x-price[i]))
				price[i] = x
			}
			if moved < top*1e-8 {
				break
			}
		}
		shifted := false
		for _, k := range pairs {
			p := &products[k]
			a, b := int(p.legs[0]), int(p.legs[1])
			if math.Abs(p.fare-price[a]-price[b]) > top*1e-9 {
				continue
			}
			if shift(a, b) > 0 || shift(b, a) > 0 {
				shifted = true
			}
		}
		now := dual()
		fell := bound - now
		bound = now
		if !shifted || fell < bound*1e-7 {
			break
		}
	}
	for i, l := range names {
		bids[l] = price[i]
	}
	return bids, dual()
}
