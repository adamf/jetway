package inventory

import (
	"math"
	"slices"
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
// A leg's step reads its own price and the prices of the legs that
// share a product with it: the legs beside it. When none of those has
// moved since the leg's last step, the step would give the price that
// the leg has, and it is not taken. Most passes of a descent are passes
// in which a few legs still move, each a little nearer to its
// neighbour. Such a pass costs the steps of those legs and of the legs
// beside them. Before this, each pass took a step of every leg, and a
// carrier of 3,800 legs short of seats took 790,000 steps at one data
// collection point for 5,000 that moved a price.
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
// are near the answer, there is 1 narrow round. On the smoothed dual
// every step moves its leg a little, so a leg takes its step when the
// prices beside it have moved by smoothSlack of the width in all since
// its last step.
const (
	smoothFirst = 1.0 / 8
	smoothWarm  = 1.0 / 512
	smoothLast  = 1.0 / 1000
	smoothSlack = 1.0 / 100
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
// little further from the optimum. A caller that prices one network
// many times makes a DualNetwork, which reads the names once.
func DualPricesFrom(capacity map[string]float64, its []Itinerary, start map[string]float64, near bool) (bids map[string]float64, bound float64) {
	names := make([]string, 0, len(capacity))
	for l := range capacity {
		names = append(names, l)
	}
	sort.Strings(names)
	products := make([][]string, len(its))
	fare, demand := make([]float64, len(its)), make([]float64, len(its))
	for k, it := range its {
		products[k], fare[k], demand[k] = it.Legs, it.Fare, it.Demand
	}
	room := make([]float64, len(names))
	var from []float64
	if start != nil {
		from = make([]float64, len(names))
	}
	for i, l := range names {
		room[i] = capacity[l]
		if start != nil {
			from[i] = start[l]
		}
	}
	price, bound := NewDualNetwork(names, products).Prices(room, fare, demand, from, near)
	bids = make(map[string]float64, len(names))
	for i, l := range names {
		bids[l] = price[i]
	}
	return bids, bound
}

// DualNetwork is the legs of a network and the legs that each of its
// products uses, for a network that is priced many times: at each data
// collection point of a booking window the legs and the products are
// the same, and their capacity, fares and demand are not. The names are
// read once, when the network is made.
type DualNetwork struct {
	legs int
	// uses is, for each product, the legs it uses that the network has,
	// each once.
	uses [][]int32
}

// NewDualNetwork makes a network of the legs named, each named once,
// and of products that each use the legs given. A product's leg that is
// not one of the network's has no capacity, and is not counted.
func NewDualNetwork(legs []string, products [][]string) *DualNetwork {
	index := make(map[string]int32, len(legs))
	for i, l := range legs {
		index[l] = int32(i)
	}
	total := 0
	for _, p := range products {
		total += len(p)
	}
	flat := make([]int32, 0, total)
	uses := make([][]int32, len(products))
	for k, p := range products {
		at := len(flat)
		for _, l := range p {
			if i, ok := index[l]; ok && !slices.Contains(flat[at:], i) {
				flat = append(flat, i)
			}
		}
		uses[k] = flat[at:len(flat):len(flat)]
	}
	return &DualNetwork{legs: len(legs), uses: uses}
}

// Prices is DualPricesFrom for the network. capacity and the answer
// are by leg, and fare and demand by product, each in the order that
// the network was made with. A product whose fare or demand is not
// over 0 takes no part. start is the prices to start from, by leg, or
// nil to start from nothing. The legs take their steps in their order,
// so the answer for one network is the same each time.
func (net *DualNetwork) Prices(capacity, fare, demand, start []float64, near bool) (price []float64, bound float64) {
	price, bound, _ = net.descend(capacity, fare, demand, start, near, false)
	return price, bound
}

// descend is Prices, and how many steps of a leg the descent took. With
// every set, each pass takes a step of every leg and each round tries
// the move over every pair, whether a price that they read has moved or
// not. The package's tests hold the descent against that.
func (net *DualNetwork) descend(capacity, fare, demand, start []float64, near, every bool) (price []float64, bound float64, steps int) {
	n := net.legs
	price = make([]float64, n)
	// The products that take part, each with the legs it uses.
	type product struct {
		fare, demand float64
		legs         []int32
	}
	products := make([]product, 0, len(net.uses))
	ends := make([]int32, n+1) // where each leg's products end, once summed
	top := 0.0
	free := 0.0 // the revenue of products that use no leg with a capacity
	for k, legs := range net.uses {
		if k >= len(fare) || k >= len(demand) {
			break
		}
		f, d := fare[k], demand[k]
		if !(f > 0) || !(d > 0) || math.IsInf(f, 0) || math.IsInf(d, 0) {
			continue
		}
		if len(legs) == 0 {
			free += f * d
			continue
		}
		for _, i := range legs {
			ends[i+1]++
		}
		products = append(products, product{fare: f, demand: d, legs: legs})
		top = math.Max(top, f)
	}
	if len(products) == 0 {
		return price, free, 0
	}
	room := make([]float64, n)
	for i := range room {
		if i < len(capacity) {
			room[i] = math.Max(0, capacity[i])
		}
		if i < len(start) {
			if v := start[i]; v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) {
				price[i] = v
			}
		}
	}
	// The products over each leg, in the order of the products.
	for i := 0; i < n; i++ {
		ends[i+1] += ends[i]
	}
	listing := make([]int32, ends[n])
	next := make([]int32, n)
	copy(next, ends[:n])
	for k := range products {
		for _, i := range products[k].legs {
			listing[next[i]] = int32(k)
			next[i]++
		}
	}
	over := make([][]int32, n)
	for i := range over {
		over[i] = listing[ends[i]:ends[i+1]]
	}
	// A leg whose products cannot fill it has no price whatever the
	// others are, and takes no part.
	live := make([]int, 0, n)
	isLive := make([]bool, n)
	for i := range over {
		var want float64
		for _, k := range over[i] {
			want += products[k].demand
		}
		if want > room[i] {
			live = append(live, i)
			isLive[i] = true
		} else {
			price[i] = 0
		}
	}
	// The legs beside each leg: those with a price to find that share a
	// product with it.
	beside := make([][]int32, n)
	{
		listed := make([]int32, n) // the leg that last listed each leg, from 1
		flat := make([]int32, 0, len(listing))
		from := make([]int, len(live)+1)
		for at, i := range live {
			for _, k := range over[i] {
				for _, j := range products[k].legs {
					if int(j) != i && isLive[j] && listed[j] != int32(i)+1 {
						listed[j] = int32(i) + 1
						flat = append(flat, j)
					}
				}
			}
			from[at+1] = len(flat)
		}
		for at, i := range live {
			beside[i] = flat[from[at]:from[at+1]]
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
		slices.SortFunc(order, func(a, b worth) int {
			switch {
			case a.value > b.value:
				return -1
			case a.value < b.value:
				return 1
			}
			return 0
		})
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
	// The smoothed passes. A new width moves every leg, so each takes a
	// step in the first pass of a round. owed is how far the prices
	// beside a leg have moved since its last step.
	owed := make([]float64, n)
	for ; tau > top*smoothLast; tau /= 2 {
		for _, i := range live {
			owed[i] = math.Inf(1)
		}
		for pass := 0; pass < 20; pass++ {
			moved := 0.0
			for _, i := range live {
				if owed[i] < tau*smoothSlack && !every {
					continue
				}
				owed[i] = 0
				steps++
				x := smooth(i, tau)
				by := math.Abs(x - price[i])
				price[i] = x
				if by > 0 {
					moved = math.Max(moved, by)
					for _, j := range beside[i] {
						owed[j] += by
					}
				}
			}
			if moved < tau*0.05 {
				break
			}
		}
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
		slices.SortFunc(events, func(a, b event) int {
			switch {
			case a.at < b.at:
				return -1
			case a.at > b.at:
				return 1
			}
			return 0
		})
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
	//
	// On the dual as it is, a step that is not taken would have moved
	// nothing, so the prices are those of passes that step every leg. A
	// move between 2 legs reads the prices of the 2 legs and of the legs
	// beside them. It is tried again when one of those has moved since
	// it was last tried.
	stale := make([]bool, n)
	clock := 1                         // counts the moves of a price
	movedAt := make([]int, n)          // when a price at a leg or beside it last moved
	triedAt := make([]int, len(pairs)) // when the move over a pair was last tried
	for _, i := range live {
		stale[i], movedAt[i] = true, clock
	}
	// touched marks a leg whose price has moved: each leg beside it is
	// to take a step. The 2 legs of a pair are beside each other, so a
	// move between them marks both.
	touched := func(i int) {
		clock++
		movedAt[i] = clock
		for _, j := range beside[i] {
			stale[j], movedAt[j] = true, clock
		}
	}
	bound = dual()
	for round := 0; round < 40; round++ {
		for pass := 0; pass < 100; pass++ {
			moved := 0.0
			for _, i := range live {
				if !stale[i] && !every {
					continue
				}
				stale[i] = false
				steps++
				if x := exact(i); x != price[i] {
					moved = math.Max(moved, math.Abs(x-price[i]))
					price[i] = x
					touched(i)
				}
			}
			if moved < top*1e-8 {
				break
			}
		}
		shifted := false
		for q, k := range pairs {
			p := &products[k]
			a, b := int(p.legs[0]), int(p.legs[1])
			if math.Abs(p.fare-price[a]-price[b]) > top*1e-9 {
				continue
			}
			if triedAt[q] >= max(movedAt[a], movedAt[b]) && !every {
				continue
			}
			triedAt[q] = clock
			if shift(a, b) > 0 || shift(b, a) > 0 {
				shifted = true
				touched(a)
				touched(b)
			}
		}
		now := dual()
		fell := bound - now
		bound = now
		if !shifted || fell < bound*1e-7 {
			break
		}
	}
	return price, dual(), steps
}
