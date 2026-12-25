package fare

import (
	"testing"
)

// branded is a filing of 1 carrier that sells its main cabin as 3 brands.
// Class K has a fare of each brand and class V has 2. The figures of the
// tests below are worked from these amounts by hand.
func branded() *Filing {
	fares := func(o, d string, k, v [3]int64) []Fare {
		mk := func(class, basis, brand string, cents int64, r Rule) Fare {
			return Fare{Carrier: "LH", Origin: o, Destination: d, Class: class, Basis: basis, Brand: brand, OneWay: usd(cents), Rule: r, Directional: true}
		}
		return []Fare{
			mk("K", "KLGT", "LIGHT", k[0], Rule{NoChanges: true}),
			mk("K", "KCLS", "CLASSIC", k[1], Rule{ChangeFee: usd(7000)}),
			mk("K", "KFLX", "FLEX", k[2], Rule{Refundable: true}),
			mk("V", "VLGT", "LIGHT", v[0], Rule{NoChanges: true}),
			mk("V", "VCLS", "CLASSIC", v[1], Rule{ChangeFee: usd(7000)}),
		}
	}
	f := &Filing{Products: []Brand{
		{Carrier: "LH", Code: "FLEX", Name: "Economy Flex", Cabin: "Y", Tier: 3, Baggage: "1PC",
			Features: []Feature{{Service: "BAG", Application: Included}, {Service: "REFUND", Application: Included}}},
		{Carrier: "LH", Code: "LIGHT", Name: "Economy Light", Cabin: "Y", Tier: 1, Baggage: "0PC",
			Features: []Feature{{Service: "BAG", Application: Chargeable}, {Service: "REFUND", Application: NotOffered}}},
		{Carrier: "LH", Code: "CLASSIC", Name: "Economy Classic", Cabin: "Y", Tier: 2, Baggage: "1PC"},
		{Carrier: "LH", Code: "BUSINESS", Cabin: "C", Tier: 1},
		{Carrier: "BA", Code: "BASIC", Cabin: "Y", Tier: 1},
	}}
	f.Filed = append(f.Filed, fares("FRA", "LHR", [3]int64{9000, 12000, 20000}, [3]int64{6000, 8000, 0})...)
	f.Filed = append(f.Filed, fares("LHR", "JFK", [3]int64{30000, 36000, 52000}, [3]int64{21000, 25000, 0})...)
	return f
}

// A segment that is booked in a brand is paid for by a fare of that
// brand. With no brand the cheapest fare of the class pays. Class K from
// Frankfurt to London is 90.00 as Light, 120.00 as Classic and 200.00 as
// Flex. An adult and a child in Flex pay 200.00 and 150.00.
func TestASegmentInABrandIsPricedAtThatBrandsFare(t *testing.T) {
	f := branded()
	dep := day(2026, 3, 10, 9)
	seg := func(brand string) []Segment {
		return []Segment{{Carrier: "LH", Origin: "FRA", Destination: "LHR", Class: "K", Depart: dep, Brand: brand}}
	}
	for _, c := range []struct {
		brand, basis, paid string
		cents              int64
	}{
		{"", "KLGT", "LIGHT", 9000},
		{"LIGHT", "KLGT", "LIGHT", 9000},
		{"classic", "KCLS", "CLASSIC", 12000},
		{"FLEX", "KFLX", "FLEX", 20000},
	} {
		q := one(t, f, Request{Segments: seg(c.brand), Purchased: day(2026, 2, 1, 9)})
		got := q.Passengers[0].Segments[0]
		if q.Base.Amount != c.cents || got.Basis != c.basis || got.Brand != c.paid || q.Components[0].Fare.Brand != c.paid {
			t.Errorf("booked in %q: %d on %s in the brand %q, want %d on %s in %s", c.brand, q.Base.Amount, got.Basis, got.Brand, c.cents, c.basis, c.paid)
		}
	}
	q := one(t, f, Request{Segments: seg("FLEX"), Passengers: []PaxType{Adult, Child}, Purchased: day(2026, 2, 1, 9)})
	if q.Base.Amount != 35000 || !q.Components[0].Fare.Rule.Refundable {
		t.Errorf("an adult and a child in Flex pay %d, want 35000, and the fare is refundable: %v", q.Base.Amount, q.Components[0].Fare.Rule.Refundable)
	}
	// A brand that the class has no fare of is not sold in the class.
	refused(t, f, Request{Segments: []Segment{{Carrier: "LH", Origin: "FRA", Destination: "LHR", Class: "V", Depart: dep, Brand: "FLEX"}}}, "brand not filed in the class")
	// A class that the market does not have is still said to be that.
	refused(t, f, Request{Segments: []Segment{{Carrier: "LH", Origin: "FRA", Destination: "LHR", Class: "Q", Depart: dep, Brand: "FLEX"}}}, "class not filed on the market")
}

// The lowest fare search stays in the brand that is asked for. Classes K
// and V are open. With no brand the search takes V Light at 60.00. In
// Classic it takes V at 80.00, and not K Light at 90.00 or V Light. In
// Flex it takes K at 200.00, the 1 class that has a Flex fare.
func TestTheLowestFareSearchStaysInTheBrand(t *testing.T) {
	f := branded()
	req := func(brand string) Request {
		return Request{Segments: []Segment{{Carrier: "LH", Origin: "FRA", Destination: "LHR", Depart: day(2026, 3, 10, 9), Brand: brand}},
			Purchased: day(2026, 2, 1, 9), Open: func(int, string) bool { return true }}
	}
	for _, c := range []struct {
		brand, class string
		cents        int64
	}{{"", "V", 6000}, {"CLASSIC", "V", 8000}, {"FLEX", "K", 20000}} {
		q := one(t, f, req(c.brand))
		if got := q.Passengers[0].Segments[0]; q.Base.Amount != c.cents || got.Class != c.class {
			t.Errorf("the lowest fare in %q is %d in class %s, want %d in %s", c.brand, q.Base.Amount, got.Class, c.cents, c.class)
		}
	}
}

// Each segment of a journey has its own brand. Frankfurt to London in
// Classic at 120.00 and London to New York in Flex at 520.00 are 640.00,
// with the brand of each on its segment.
func TestEachSegmentHasItsOwnBrand(t *testing.T) {
	f := branded()
	q := one(t, f, Request{Purchased: day(2026, 2, 1, 9), Segments: []Segment{
		{Carrier: "LH", Origin: "FRA", Destination: "LHR", Class: "K", Depart: day(2026, 3, 10, 9), Brand: "CLASSIC"},
		{Carrier: "LH", Origin: "LHR", Destination: "JFK", Class: "K", Depart: day(2026, 3, 12, 9), Brand: "FLEX"},
	}})
	segs := q.Passengers[0].Segments
	if q.Base.Amount != 64000 || segs[0].Brand != "CLASSIC" || segs[1].Brand != "FLEX" || segs[0].Base.Amount != 12000 || segs[1].Base.Amount != 52000 {
		t.Errorf("the journey is %d, and its segments are %+v", q.Base.Amount, segs)
	}
}

// A filing gives the brands of a carrier, and a cabin's ladder is in the
// order of the tiers.
func TestAFilingHasTheBrandsOfACarrier(t *testing.T) {
	f := branded()
	if n := len(f.Brands("lh")); n != 4 {
		t.Fatalf("the filing has %d brands of LH, want 4", n)
	}
	var codes []string
	for _, b := range Ladder(f.Brands("LH"), "y") {
		codes = append(codes, b.Code)
	}
	if len(codes) != 3 || codes[0] != "LIGHT" || codes[1] != "CLASSIC" || codes[2] != "FLEX" {
		t.Errorf("the ladder of the main cabin is %v, want Light, Classic, Flex", codes)
	}
	b, ok := BrandOf(f, "LH", "flex")
	if !ok || b.Baggage != "1PC" {
		t.Fatalf("the Flex brand of LH: %+v %v", b, ok)
	}
	if _, ok := BrandOf(f, "BA", "FLEX"); ok {
		t.Error("BA has no Flex brand in the filing")
	}
	if _, ok := BrandOf(&Filing{}, "LH", "FLEX"); ok {
		t.Error("a filing with no brands has a brand")
	}
	if _, ok := BrandOf(nil, "LH", "FLEX"); ok {
		t.Error("no tariff has a brand")
	}
	if a, ok := b.Has("bag"); !ok || a != Included || !a.Known() {
		t.Errorf("Flex has the bag as %q %v", a, ok)
	}
	light, _ := BrandOf(f, "LH", "LIGHT")
	if a, _ := light.Has("BAG"); a != Chargeable || !a.Known() {
		t.Errorf("Light has the bag as %q", a)
	}
	if a, _ := light.Has("REFUND"); a != NotOffered || !a.Known() {
		t.Errorf("Light has the refund as %q", a)
	}
	if _, ok := light.Has("SEAT"); ok {
		t.Error("Light does not say how it has a seat")
	}
}

// A brand needs a code and a tier, and each feature a service and 1 of
// the 3 applications.
func TestABrandIsValidated(t *testing.T) {
	good := Brand{Code: "FLEX", Tier: 1, Features: []Feature{{Service: "BAG", Application: Included}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]Brand{
		"no code":           {Tier: 1},
		"tier 0":            {Code: "FLEX"},
		"no service":        {Code: "FLEX", Tier: 1, Features: []Feature{{Application: Included}}},
		"an unknown letter": {Code: "FLEX", Tier: 1, Features: []Feature{{Service: "BAG", Application: "X"}}},
	} {
		if b.Validate() == nil {
			t.Errorf("a brand with %s is valid", name)
		}
	}
}
