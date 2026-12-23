package inventory

import (
	"fmt"
	"math"
	"math/rand"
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
// part in 2,000 over it. Measured on 23 December 2026: 1 part in 8,318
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
// Measured on 23 December 2026: 1 part in 710 at the worst.
func TestDualPricesFromTheStepBefore(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	worst := 0.0
	for trial := 0; trial < 40; trial++ {
		capacity, its := randomNetwork(rng, 5+rng.Intn(5), 10+rng.Intn(20), 0.8+0.6*rng.Float64())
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
			for l, c := range capacity {
				capacity[l] = math.Round(c * (0.85 + 0.1*rng.Float64()))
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
