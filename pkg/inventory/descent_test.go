package inventory

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"
)

// The descent on the examples that are worked by hand.
func TestDualPricesOnTheExamplesWorkedByHand(t *testing.T) {
	// One leg of 100 seats, and 60 travellers at each of 300, 200 and
	// 100. The 60 at 300 are seated and then 40 of those at 200, who
	// take the last seat: the leg's price is 200. The revenue is
	// 60 x 300 + 40 x 200 = 26,000, and the dual is the same:
	// 100 x 200 + 60 x (300 - 200).
	bids, bound := DualPrices(map[string]float64{"A": 100}, []Itinerary{
		{Legs: []string{"A"}, Fare: 300, Demand: 60},
		{Legs: []string{"A"}, Fare: 200, Demand: 60},
		{Legs: []string{"A"}, Fare: 100, Demand: 60},
	})
	if bids["A"] != 200 || math.Abs(bound-26000) > 1e-6 {
		t.Errorf("one leg: price %v and bound %v, want 200 and 26000", bids["A"], bound)
	}
	// The same leg with 200 seats is not filled, and is worth nothing at
	// the margin. Everybody is seated: 36,000.
	bids, bound = DualPrices(map[string]float64{"A": 200}, []Itinerary{
		{Legs: []string{"A"}, Fare: 300, Demand: 60},
		{Legs: []string{"A"}, Fare: 200, Demand: 60},
		{Legs: []string{"A"}, Fare: 100, Demand: 60},
	})
	if bids["A"] != 0 || math.Abs(bound-36000) > 1e-6 {
		t.Errorf("a leg with room: price %v and bound %v, want 0 and 36000", bids["A"], bound)
	}
	// The 2 legs of NetworkBidPrices' own test: each seats 100. A local
	// on A pays 200 (60 of them), a local on B 150 (80), and a passenger
	// over both 300 (50). The best is 60 locals on A, 60 on B and 40
	// through, worth 33,000. A seat on either leg is worth 150.
	two := []Itinerary{
		{Legs: []string{"A"}, Fare: 200, Demand: 60},
		{Legs: []string{"B"}, Fare: 150, Demand: 80},
		{Legs: []string{"A", "B"}, Fare: 300, Demand: 50},
	}
	bids, bound = DualPrices(map[string]float64{"A": 100, "B": 100}, two)
	if math.Abs(bids["A"]-150) > 1e-6 || math.Abs(bids["B"]-150) > 1e-6 || math.Abs(bound-33000) > 1e-6 {
		t.Errorf("2 legs: prices %v and bound %v, want 150, 150 and 33000", bids, bound)
	}
	// A leg with room to spare is worth nothing, and the other still 150.
	bids, _ = DualPrices(map[string]float64{"A": 1000, "B": 100}, two)
	if bids["A"] != 0 || math.Abs(bids["B"]-150) > 1e-6 {
		t.Errorf("a slack leg: prices %v, want 0 and 150", bids)
	}
	// 2 legs of 100 seats, 80 locals at 100 on each, and 50 through at
	// 150. A through passenger takes a seat on both legs, and 2 locals
	// pay 200 for those. So the 80 locals of each leg are seated first
	// and 20 through passengers take what is left: 8,000 + 8,000 + 3,000
	// = 19,000. The 2 prices together are the through fare.
	bids, bound = DualPrices(map[string]float64{"A": 100, "B": 100}, []Itinerary{
		{Legs: []string{"A"}, Fare: 100, Demand: 80},
		{Legs: []string{"B"}, Fare: 100, Demand: 80},
		{Legs: []string{"A", "B"}, Fare: 150, Demand: 50},
	})
	if math.Abs(bids["A"]+bids["B"]-150) > 1e-6 || bids["A"] > 100 || bids["B"] > 100 || math.Abs(bound-19000) > 1e-6 {
		t.Errorf("a through fare under 2 locals: prices %v and bound %v, want 150 together and 19000", bids, bound)
	}
	// A leg with no seat is priced at the most a product over it is
	// worth. A leg that nothing uses is priced at nothing. A product
	// that uses no leg with a capacity is revenue that nothing limits.
	bids, bound = DualPrices(map[string]float64{"A": 0, "B": 50}, []Itinerary{
		{Legs: []string{"A"}, Fare: 250, Demand: 10},
		{Legs: []string{"A"}, Fare: 120, Demand: 10},
		{Legs: []string{"C"}, Fare: 70, Demand: 3},
	})
	if bids["A"] != 250 || bids["B"] != 0 || math.Abs(bound-210) > 1e-6 {
		t.Errorf("a leg with no seat: prices %v and bound %v, want 250, 0 and 210", bids, bound)
	}
}

// randomNetwork makes a network of stations and legs between them, most
// through 2 hubs. Each leg has 6 local products, and a leg connects to
// up to 3 others with 3 products over the 2 legs. load is the demand
// over the seats.
func randomNetwork(rng *rand.Rand, stations, legs int, load float64) (map[string]float64, []Itinerary) {
	type leg struct {
		name     string
		from, to int
		full     float64
	}
	var ls []leg
	capacity := map[string]float64{}
	for i := 0; i < legs; i++ {
		a := rng.Intn(stations)
		b := rng.Intn(stations - 1)
		if b >= a {
			b++
		}
		if rng.Float64() < 0.8 {
			if rng.Intn(2) == 0 {
				a = rng.Intn(2)
				if b == a {
					b = 2 + rng.Intn(stations-2)
				}
			} else {
				b = rng.Intn(2)
				if a == b {
					a = 2 + rng.Intn(stations-2)
				}
			}
		}
		l := leg{name: fmt.Sprintf("L%02d", i), from: a, to: b, full: 200 + 600*rng.Float64()}
		ls = append(ls, l)
		capacity[l.name] = float64(60 + rng.Intn(140))
	}
	shares := []float64{1, 0.78, 0.56, 0.4, 0.31, 0.22}
	var its []Itinerary
	for _, l := range ls {
		want := capacity[l.name] * load * (0.5 + rng.Float64())
		for _, s := range shares {
			its = append(its, Itinerary{Legs: []string{l.name}, Fare: math.Round(l.full * s), Demand: math.Round(want*(0.05+0.3*rng.Float64())*10) / 10})
		}
	}
	for _, a := range ls {
		n := 0
		for _, b := range ls {
			if a.to != b.from || b.to == a.from || n >= 3 || rng.Float64() < 0.4 {
				continue
			}
			n++
			through := 0.72 * (a.full + b.full)
			for _, s := range []float64{1, 0.5, 0.25} {
				its = append(its, Itinerary{Legs: []string{a.name, b.name}, Fare: math.Round(through * s), Demand: math.Round(40*load*rng.Float64()*10) / 10})
			}
		}
	}
	return capacity, its
}

// revenue is the most the deterministic programme earns, by the simplex.
func revenue(t *testing.T, capacity map[string]float64, its []Itinerary) float64 {
	t.Helper()
	_, x, err := NetworkBidPrices(capacity, its)
	if err != nil {
		t.Fatal(err)
	}
	var obj float64
	for j := range its {
		obj += x[j] * its[j].Fare
	}
	return obj
}

// The descent against the simplex, which is exact. Over 150 networks of
// 10 to 29 legs, with demand from 0.6 to 1.4 of the seats, the value of
// the dual at the descent's prices is never under the simplex's optimum,
// because any prices bound the revenue from above, and never more than 1
// part in 2,000 over it. Measured on 23 December 2026: 1 part in 8,317
// over at the worst. Without the smoothed passes the worst was 1 part
// in 166 over.
func TestDualPricesAgainstTheSimplex(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	worst := 0.0
	for trial := 0; trial < 150; trial++ {
		capacity, its := randomNetwork(rng, 5+rng.Intn(5), 10+rng.Intn(20), 0.6+0.8*rng.Float64())
		best := revenue(t, capacity, its)
		bids, bound := DualPrices(capacity, its)
		for l, b := range bids {
			if b < 0 || math.IsNaN(b) {
				t.Fatalf("network %d: leg %s is priced at %v", trial, l, b)
			}
		}
		gap := bound/best - 1
		if gap < -1e-9 {
			t.Fatalf("network %d: the dual's value %.2f is under the optimum %.2f", trial, bound, best)
		}
		worst = math.Max(worst, gap)
	}
	t.Logf("the worst of 150 networks is 1 part in %.0f over the optimum", 1/worst)
	if worst > 1.0/2000 {
		t.Errorf("the worst network is 1 part in %.0f over the simplex's optimum, want no more than 1 in 2,000", 1/worst)
	}
}

// A network priced 16 times in sequence, as at the 16 data collection
// points of a booking window: at each step the legs have less room and
// the products less demand to come. Each step is priced from the prices
// of the step before by the last passes alone. Over 40 networks the
// bound is never more than 1 part in 200 over the simplex's optimum.
// Measured on 23 December 2026: 1 part in 665 at the worst.
func TestDualPricesFromTheStepBefore(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	worst := 0.0
	for trial := 0; trial < 40; trial++ {
		capacity, its := randomNetwork(rng, 5+rng.Intn(5), 10+rng.Intn(20), 0.8+0.6*rng.Float64())
		legs := make([]string, 0, len(capacity))
		for l := range capacity {
			legs = append(legs, l)
		}
		sort.Strings(legs)
		var last map[string]float64
		for step := 0; step < 16; step++ {
			best := revenue(t, capacity, its)
			var bound float64
			last, bound = DualPricesFrom(capacity, its, last, last != nil)
			if best > 0 {
				gap := bound/best - 1
				if gap < -1e-9 {
					t.Fatalf("network %d, step %d: the dual's value %.2f is under the optimum %.2f", trial, step, bound, best)
				}
				worst = math.Max(worst, gap)
			}
			// In the order of the legs' names, so that each leg draws the
			// same number in each run.
			for _, l := range legs {
				capacity[l] = math.Round(capacity[l] * (0.85 + 0.1*rng.Float64()))
			}
			its = append([]Itinerary(nil), its...)
			for j := range its {
				its[j].Demand *= 0.8 + 0.15*rng.Float64()
			}
		}
	}
	t.Logf("the worst of 640 steps is 1 part in %.0f over the optimum", 1/worst)
	if worst > 1.0/200 {
		t.Errorf("the worst step is 1 part in %.0f over the simplex's optimum, want no more than 1 in 200", 1/worst)
	}
}

// The descent takes a leg's step when a price that the step reads has
// moved, and at no other time.
//
// The network is the 2 legs of NetworkBidPrices' own test and 1,000
// legs that share no product with another leg. Each of the 1,000 seats
// 100, and 60 travellers at each of 300, 200 and 100 want it, so its
// price is 200, as in the first example worked by hand. The descent
// starts from prices of nothing and makes the last passes alone.
//
// The first pass steps each of the 1,002 legs. Leg A, with leg B at
// nothing, seats the 50 through passengers at 300 and 50 of its 60
// locals at 200, and its price is 200. To leg B the through passengers
// are then worth 300 - 200 = 100. Leg B seats its 80 locals at 150 and
// 20 of the through passengers, and its price is 100. Each of the 1,000
// goes to 200. Leg B has moved since leg A took its step, so the second
// pass steps leg A and no other leg. To leg A the through passengers
// are now worth 200, as its locals are, and its price stays. That is
// 1,003 steps. The through fare is now the 2 prices together, and the
// move between the 2 legs takes 50 from leg A's price and gives it to
// leg B's: 150 and 150. The 2 legs were moved, so each takes a step,
// and neither moves: 1,005 steps in all. A pass that steps every leg
// takes 1,002 steps, and there are 3 passes: 3,006 steps.
//
// The value of the dual is 33,000 for the 2 legs, and for each of the
// 1,000 it is 100 x 200 + 60 x (300 - 200) = 26,000.
func TestDualPricesTakeTheStepsOfTheLegsThatMove(t *testing.T) {
	legs := []string{"A", "B"}
	products := [][]string{{"A"}, {"B"}, {"A", "B"}}
	fare := []float64{200, 150, 300}
	demand := []float64{60, 80, 50}
	for i := 0; i < 1000; i++ {
		l := fmt.Sprintf("S%04d", i)
		legs = append(legs, l)
		for _, f := range []float64{300, 200, 100} {
			products = append(products, []string{l})
			fare, demand = append(fare, f), append(demand, 60)
		}
	}
	capacity := make([]float64, len(legs))
	for i := range capacity {
		capacity[i] = 100
	}
	net := NewDualNetwork(legs, products)
	price, bound, steps := net.descend(capacity, fare, demand, make([]float64, len(legs)), true, false)
	if _, _, all := net.descend(capacity, fare, demand, make([]float64, len(legs)), true, true); all != 3006 {
		t.Errorf("with a step of every leg in each pass the descent took %d steps, want 3006", all)
	}
	if steps != 1005 {
		t.Errorf("the descent took %d steps, want 1005: a step of each of 1,002 legs, and 3 more of the 2 legs that share a product", steps)
	}
	if price[0] != 150 || price[1] != 150 {
		t.Errorf("legs A and B are priced at %v and %v, want 150 and 150", price[0], price[1])
	}
	for i := 2; i < len(price); i++ {
		if price[i] != 200 {
			t.Fatalf("leg %s is priced at %v, want 200", legs[i], price[i])
		}
	}
	if bound != 33000+1000*26000 {
		t.Errorf("the value of the dual is %v, want 26033000", bound)
	}
}

// byIndex is a network that is given by its names, as DualNetwork takes
// it: the legs in the order of their names.
func byIndex(capacity map[string]float64, its []Itinerary) (net *DualNetwork, legs []string, room, fare, demand []float64) {
	for l := range capacity {
		legs = append(legs, l)
	}
	sort.Strings(legs)
	products := make([][]string, len(its))
	for k, it := range its {
		products[k] = it.Legs
		fare, demand = append(fare, it.Fare), append(demand, it.Demand)
	}
	for _, l := range legs {
		room = append(room, capacity[l])
	}
	return NewDualNetwork(legs, products), legs, room, fare, demand
}

// The steps that the descent does not take would have moved nothing.
//
// The 40 networks of TestDualPricesFromTheStepBefore are priced at 16
// points each, from the prices of the point before and by the last
// passes alone. Each point is priced twice from the same start: with a
// step of every leg in each pass and a try of every pair in each round,
// and as Prices does it. The 2 give the same price for each leg, to the
// last bit, and Prices takes no more than 2 steps for each 3. Measured
// on 23 December 2026: 20,658 steps against 38,466. These networks have
// 10 to 29 legs. In a carrier's day most legs are far from a leg that
// still moves, and the share is much less.
//
// From nothing, the first passes are on the smoothed dual, where a leg
// takes its step when the prices beside it have moved by a hundredth of
// the width. That is not the same descent to the last bit. Over the 150
// networks of TestDualPricesAgainstTheSimplex the 2 values of the dual
// are within 1 part in 100,000. Measured: 1 part in 2,239,772 at the
// worst.
func TestDualPricesAreThoseOfAStepOfEveryLeg(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	taken, all := 0, 0
	for trial := 0; trial < 40; trial++ {
		capacity, its := randomNetwork(rng, 5+rng.Intn(5), 10+rng.Intn(20), 0.8+0.6*rng.Float64())
		var last []float64
		for step := 0; step < 16; step++ {
			net, legs, room, fare, demand := byIndex(capacity, its)
			start := last
			if start == nil {
				start = make([]float64, len(room))
			}
			price, bound, n := net.descend(room, fare, demand, start, true, false)
			every, same, m := net.descend(room, fare, demand, start, true, true)
			taken, all = taken+n, all+m
			for i := range price {
				if price[i] != every[i] {
					t.Fatalf("network %d, point %d, leg %d: %v, and %v with a step of every leg", trial, step, i, price[i], every[i])
				}
			}
			if bound != same {
				t.Fatalf("network %d, point %d: the dual is %v, and %v with a step of every leg", trial, step, bound, same)
			}
			last = price
			for i := range room {
				capacity[legs[i]] = math.Round(room[i] * (0.85 + 0.1*rng.Float64()))
			}
			its = append([]Itinerary(nil), its...)
			for j := range its {
				its[j].Demand *= 0.8 + 0.15*rng.Float64()
			}
		}
	}
	t.Logf("%d steps, and %d with a step of every leg in each pass", taken, all)
	if taken*3 > all*2 {
		t.Errorf("the descent took %d steps, and %d with a step of every leg: want no more than 2 for each 3", taken, all)
	}

	rng = rand.New(rand.NewSource(7))
	worst := 0.0
	for trial := 0; trial < 150; trial++ {
		capacity, its := randomNetwork(rng, 5+rng.Intn(5), 10+rng.Intn(20), 0.6+0.8*rng.Float64())
		net, _, room, fare, demand := byIndex(capacity, its)
		_, bound, _ := net.descend(room, fare, demand, nil, false, false)
		_, every, _ := net.descend(room, fare, demand, nil, false, true)
		worst = math.Max(worst, math.Abs(bound/every-1))
	}
	t.Logf("from nothing, the worst of 150 networks is 1 part in %.0f from the descent that steps every leg", 1/worst)
	if worst > 1e-5 {
		t.Errorf("from nothing, the worst network is 1 part in %.0f from the descent that steps every leg, want no more than 1 in 100,000", 1/worst)
	}
}

// A start is kept where it is still best. One leg seats 100, and 100
// travellers at 300 and 60 at 100 want it. The 100 at 300 fill it
// exactly, so any price from 100 to 300 is best: the dual is 100 x
// price + 100 x (300 - price) = 30,000 at each. The step moves a price
// into that range by the least amount. From 250 the price stays at
// 250, from nothing it goes to 100, and from 400 it goes to 300.
func TestDualPricesFromKeepsAStartThatIsBest(t *testing.T) {
	capacity := map[string]float64{"A": 100}
	its := []Itinerary{{Legs: []string{"A"}, Fare: 300, Demand: 100}, {Legs: []string{"A"}, Fare: 100, Demand: 60}}
	for _, c := range []struct{ start, want float64 }{{250, 250}, {0, 100}, {400, 300}} {
		bids, bound := DualPricesFrom(capacity, its, map[string]float64{"A": c.start}, true)
		if bids["A"] != c.want || bound != 30000 {
			t.Errorf("from %v the leg is priced at %v and the dual is %v, want %v and 30000", c.start, bids["A"], bound, c.want)
		}
	}
}

// A network that is made once and priced 3 times, as at 3 data
// collection points. It is the 2 legs of NetworkBidPrices' own test.
// The through product names leg A twice, and uses it once. A fourth
// product is over a leg that the network does not have: its 3
// travellers at 70 are revenue that nothing limits, 210.
//
// At the first point each leg seats 100, and a seat on either is worth
// 150: the dual is 33,000 + 210. At the second the through product has
// no demand to come. Leg A has 60 travellers for 100 seats and leg B
// has 80, so neither has a price, and everybody is seated: 60 x 200 +
// 80 x 150 + 210 = 24,210. At the third leg A seats 50. Its 60 locals
// at 200 fill it, its price is 200, and it earns 50 x 200: 10,000 +
// 12,000 + 210 = 22,210. Each point starts from the prices of the point
// before.
func TestADualNetworkIsPricedManyTimes(t *testing.T) {
	net := NewDualNetwork([]string{"A", "B"}, [][]string{{"A"}, {"B"}, {"A", "B", "A"}, {"C"}})
	fare := []float64{200, 150, 300, 70}
	price, bound := net.Prices([]float64{100, 100}, fare, []float64{60, 80, 50, 3}, nil, false)
	if math.Abs(price[0]-150) > 1e-6 || math.Abs(price[1]-150) > 1e-6 || math.Abs(bound-33210) > 1e-6 {
		t.Errorf("at the first point the prices are %v and the dual %v, want 150, 150 and 33210", price, bound)
	}
	// The same from the names, as DualPrices reads it.
	bids, same := DualPrices(map[string]float64{"A": 100, "B": 100}, []Itinerary{
		{Legs: []string{"A"}, Fare: 200, Demand: 60},
		{Legs: []string{"B"}, Fare: 150, Demand: 80},
		{Legs: []string{"A", "B", "A"}, Fare: 300, Demand: 50},
		{Legs: []string{"C"}, Fare: 70, Demand: 3},
	})
	if bids["A"] != price[0] || bids["B"] != price[1] || same != bound {
		t.Errorf("DualPrices has %v and %v, and the network made once has %v and %v", bids, same, price, bound)
	}
	price, bound = net.Prices([]float64{100, 100}, fare, []float64{60, 80, 0, 3}, price, true)
	if price[0] != 0 || price[1] != 0 || math.Abs(bound-24210) > 1e-6 {
		t.Errorf("with no through demand the prices are %v and the dual %v, want 0, 0 and 24210", price, bound)
	}
	price, bound = net.Prices([]float64{50, 100}, fare, []float64{60, 80, 0, 3}, price, true)
	if price[0] != 200 || price[1] != 0 || math.Abs(bound-22210) > 1e-6 {
		t.Errorf("with 50 seats on leg A the prices are %v and the dual %v, want 200, 0 and 22210", price, bound)
	}
	// A network with no product that takes part has no price.
	price, bound = net.Prices([]float64{50, 100}, fare, []float64{0, 0, 0, 0}, price, true)
	if price[0] != 0 || price[1] != 0 || bound != 0 {
		t.Errorf("with no demand the prices are %v and the dual %v, want 0, 0 and 0", price, bound)
	}
}

// carrierDay is a network in the shape of one carrier's day in a
// booking window of 16 data collection points, as wholesky's network
// programme has it. The shape is that of the 2 largest carriers of a
// recorded US day there. A leg seats 175 on average. Each leg has a
// local trip, and is the first leg of 2.5 trips over 2 legs on average.
// A trip is 8 products, one for each booking class. The low classes
// book early and stop early, so the products fall from 8 a trip to 2.
// The demand to come and the room of a leg fall from point to point.
//
// The fares are in cents. The 2 highest classes of a trip have one
// fare, and what a product pays moves by up to 2 per cent over the
// window, so the products of a trip are near to each other in value, as
// the forecasts of a carrier's records are. That is what makes the
// descent long: 2 legs that share such a trip move each other by the
// difference of 2 values in each pass.
//
// At busy 1 the demand over a leg is 1.18 times its seats at the
// median, and 3,613 of 4,222 legs are short of seats at the first
// point. The carrier of 4,222 legs had 3,797 short. At busy 0.83 the
// median is 0.99 and 1,107 of 2,330 legs are short. The carrier of
// 2,330 legs had 1,106.
type carrierDay struct {
	legs     []string
	products [][]string
	// capacity is by point and leg, and fare and demand by point and
	// product.
	capacity, fare, demand [16][]float64
}

func newCarrierDay(rng *rand.Rand, legs int, busy float64) *carrierDay {
	// The classes: the fare as a share of the full fare, the share of a
	// trip's demand, and the first and last points at which it books.
	classes := []struct {
		fare, share float64
		first, last int
	}{
		{1.00, 0.02, 6, 15}, {1.00, 0.03, 4, 15}, {0.82, 0.10, 2, 13}, {0.54, 0.18, 0, 13},
		{0.37, 0.15, 0, 11}, {0.40, 0.22, 0, 11}, {0.25, 0.25, 0, 9}, {0.18, 0.05, 0, 7},
	}
	// toCome is the share of a class's demand that is still to come at
	// a point.
	toCome := func(class, point int) float64 {
		c := classes[class]
		return math.Max(0, float64(c.last+1-max(point, c.first))/float64(c.last+1-c.first))
	}
	stations := max(legs/40, 4)
	// A few stations have most of the flights.
	station := func() int { u := rng.Float64(); return int(float64(stations) * u * u) }
	type leg struct {
		from, to    int
		seats, full float64
	}
	ls := make([]leg, legs)
	from := make([][]int, stations)
	d := &carrierDay{}
	for i := range ls {
		a, b := station(), station()
		for b == a {
			b = station()
		}
		ls[i] = leg{from: a, to: b, seats: math.Round(120 + 110*rng.Float64()), full: math.Round(30000 + 40000*rng.Float64())}
		from[a] = append(from[a], i)
		d.legs = append(d.legs, fmt.Sprintf("%04d/S%03d", i, a))
	}
	// total is each product's demand over the whole window, and price
	// its fare.
	var total, price, drift []float64
	var class []int
	trip := func(want, full float64, over ...int) {
		for c := range classes {
			names := make([]string, len(over))
			for k, i := range over {
				names[k] = d.legs[i]
			}
			d.products = append(d.products, names)
			total = append(total, busy*want*classes[c].share*(0.6+0.8*rng.Float64()))
			price = append(price, math.Round(full*classes[c].fare))
			drift = append(drift, 0.04*(rng.Float64()-0.5))
			class = append(class, c)
		}
	}
	for i, l := range ls {
		trip(l.seats*0.84*(0.9+0.2*rng.Float64()), l.full, i)
		onward := from[l.to]
		for n, tries := 1+rng.Intn(4), 0; n > 0 && tries < 12 && len(onward) > 0; tries++ {
			j := onward[rng.Intn(len(onward))]
			if ls[j].to == l.from {
				continue
			}
			trip(6+12*rng.Float64(), 0.72*(l.full+ls[j].full), i, j)
			n--
		}
	}
	index := map[string]int{}
	for i, l := range d.legs {
		index[l] = i
	}
	whole := make([]float64, legs)
	for g := range d.capacity {
		d.capacity[g], d.fare[g], d.demand[g] = make([]float64, legs), make([]float64, len(total)), make([]float64, len(total))
		want := make([]float64, legs)
		for k := range total {
			d.fare[g][k] = price[k] * (1 + drift[k]*float64(g)/15)
			d.demand[g][k] = total[k] * toCome(class[k], g)
			for _, l := range d.products[k] {
				want[index[l]] += d.demand[g][k]
			}
		}
		if g == 0 {
			copy(whole, want)
		}
		// A leg has booked 0.88 of the demand that has come.
		for i, l := range ls {
			d.capacity[g][i] = math.Round(l.seats - 0.88*(whole[i]-want[i])*l.seats/math.Max(whole[i], l.seats))
		}
	}
	return d
}

// A carrier's day priced at its 16 data collection points, each from
// the prices of the point before, as wholesky's network programme
// prices it.
//
// Measured on 23 December 2026 on an Apple M2 Max. The network of 2,330
// legs and 66,520 products takes 0.13 seconds and 41,128 steps. The
// network of 4,222 legs and 118,728 products takes 0.43 seconds and
// 170,322 steps: 3.4 times the time for 3.3 times the legs that are
// short of seats. When each pass took a step of every leg, the same 2
// networks took 0.55 and 4.39 seconds from their names.
func BenchmarkDualNetworkOverACarriersDay(b *testing.B) {
	for _, c := range []struct {
		name string
		legs int
		busy float64
	}{
		{"2330 legs", 2330, 0.83},
		{"4222 legs", 4222, 1},
	} {
		day := newCarrierDay(rand.New(rand.NewSource(1)), c.legs, c.busy)
		b.Run(c.name, func(b *testing.B) {
			steps := 0
			for i := 0; i < b.N; i++ {
				net := NewDualNetwork(day.legs, day.products)
				var last []float64
				for g := range day.capacity {
					var n int
					last, _, n = net.descend(day.capacity[g], day.fare[g], day.demand[g], last, last != nil, false)
					steps += n
				}
			}
			b.ReportMetric(float64(steps)/float64(b.N), "steps/op")
			b.ReportMetric(float64(len(day.products)), "products")
		})
	}
}

// The fares of Belobaba's lecture on origin-destination control (MIT
// OpenCourseWare 16.75J, lecture 20, 26 April 2006): one way, by class,
// from Nice to Frankfurt and on to Hong Kong or New York.
var (
	nceFRA = map[string]float64{"Y": 450, "B": 380, "M": 225, "Q": 165, "V": 135}
	nceHKG = map[string]float64{"Y": 1415, "B": 975, "M": 770, "Q": 590, "V": 499}
	nceJFK = map[string]float64{"Y": 950, "B": 710, "M": 550, "Q": 425, "V": 325}
)

// The lecture's slide "Virtual Class Mapping by ODF Revenue Value": the
// Nice to Frankfurt leg has 10 virtual classes by revenue range, and
// each fare of each itinerary over the leg is in one of them.
func TestVirtualClassAgainstBelobabasMapping(t *testing.T) {
	// The least value of each virtual class, from the slide's ranges:
	// 1200 and over, 900 to 1199, 750 to 899, 600 to 749, 500 to 599,
	// 430 to 499, 340 to 429, 200 to 339, 150 to 199, and 0 to 149.
	floors := []float64{1200, 900, 750, 600, 500, 430, 340, 200, 150, 0}
	for _, c := range []struct {
		market map[string]float64
		name   string
		class  string
		want   int // the slide's virtual class, from 1
	}{
		{nceHKG, "NCEHKG", "Y", 1},
		{nceHKG, "NCEHKG", "B", 2}, {nceJFK, "NCEJFK", "Y", 2},
		{nceHKG, "NCEHKG", "M", 3},
		{nceJFK, "NCEJFK", "B", 4},
		{nceHKG, "NCEHKG", "Q", 5}, {nceJFK, "NCEJFK", "M", 5},
		{nceHKG, "NCEHKG", "V", 6}, {nceFRA, "NCEFRA", "Y", 6},
		{nceFRA, "NCEFRA", "B", 7}, {nceJFK, "NCEJFK", "Q", 7},
		{nceJFK, "NCEJFK", "V", 8}, {nceFRA, "NCEFRA", "M", 8},
		{nceFRA, "NCEFRA", "Q", 9},
		{nceFRA, "NCEFRA", "V", 10},
	} {
		if got := VirtualClass(c.market[c.class], floors) + 1; got != c.want {
			t.Errorf("%s %s at %.0f is in virtual class %d, and the slide has it in %d", c.class, c.name, c.market[c.class], got, c.want)
		}
	}
	// A range begins at its least value: 900 is in the class of 900 to
	// 1199, and 899 in the class under it.
	if at, under := VirtualClass(900, floors)+1, VirtualClass(899, floors)+1; at != 2 || under != 3 {
		t.Errorf("900 is in virtual class %d and 899 in %d, want 2 and 3", at, under)
	}
	if got := VirtualClass(-5, floors); got != -1 {
		t.Errorf("a value under every floor is in class %d, want none", got)
	}
}

// The lecture's slides "Example: Bid Price Control": on a line of 3
// legs from A to D the bid prices are 35, 240 and 160. A fare is
// available when it is more than the bid prices of its legs together,
// which is to say when its network value on a leg is more than that
// leg's bid price: the slide "Alternative Mechanism: Bid Price" says
// the 2 rules are the same.
func TestNetworkValueAgainstBelobabasBidPrices(t *testing.T) {
	ab, bc, cd := 35.0, 240.0, 160.0
	for _, c := range []struct {
		name  string
		fare  float64
		legs  []float64
		avail bool
	}{
		// B to C, bid price 240.
		{"B-C Y", 440, []float64{bc}, true}, {"B-C M", 315, []float64{bc}, true}, {"B-C B", 223, []float64{bc}, false}, {"B-C Q", 177, []float64{bc}, false},
		// A to C, bid price 275.
		{"A-C Y", 519, []float64{ab, bc}, true}, {"A-C M", 374, []float64{ab, bc}, true}, {"A-C B", 292, []float64{ab, bc}, true}, {"A-C Q", 201, []float64{ab, bc}, false},
		// A to D, bid price 435.
		{"A-D Y", 582, []float64{ab, bc, cd}, true}, {"A-D M", 399, []float64{ab, bc, cd}, false}, {"A-D B", 322, []float64{ab, bc, cd}, false}, {"A-D Q", 249, []float64{ab, bc, cd}, false},
	} {
		// On the first leg: the fare less the other legs' prices, against
		// the first leg's own price.
		if got := NetworkValue(c.fare, c.legs[1:]...) > c.legs[0]; got != c.avail {
			t.Errorf("%s at %.0f: available %v, and the slide says %v", c.name, c.fare, got, c.avail)
		}
	}
}
