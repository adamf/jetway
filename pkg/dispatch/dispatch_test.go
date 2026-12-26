package dispatch

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/ats"
)

// plain is an aircraft whose figures make the sums of the rules easy to
// work by hand: 2,400 kg an hour in the cruise, 2,000 kg an hour in a
// hold, 12 kg a minute on the ground.
var plain = Performance{Cruise: 2400, Hold: 2000, Taxi: 12, Speed: 450}

func build(t *testing.T, r Request) *Plan {
	t.Helper()
	p, err := Build(r)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func parts(p *Plan) map[string]int {
	out := map[string]int{}
	for _, part := range p.Parts {
		out[part.Name] = part.Kg
	}
	return out
}

// 14 CFR 121.639: fuel to the airport of dispatch, then to the most
// distant alternate, then 45 minutes at normal cruising fuel consumption.
// A flight of 2 hours burns 4,800 kg, 30 minutes to the alternate burn
// 1,200 kg, and 45 minutes are 1,800 kg. 10 minutes of taxi are 120 kg.
func TestADomesticFlightCarries45MinutesAfterItsAlternate(t *testing.T) {
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, TaxiMinutes: 10,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	want := map[string]int{PartTaxi: 120, PartTrip: 4800, PartAlternate: 1200, PartReserve: 1800}
	if got := parts(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts %v, want %v", got, want)
	}
	if p.Block != 7920 || p.TakeOff != 7800 || p.Landing != 3000 {
		t.Errorf("block %d, take-off %d, landing %d; want 7920, 7800, 3000", p.Block, p.TakeOff, p.Landing)
	}
	if p.Taxi != 120 || p.Trip != 4800 || p.Alternate != 1200 || p.Reserve != 1800 || p.Contingency != 0 {
		t.Errorf("the fields do not have the parts: %+v", p)
	}
	// 3,000 kg after the trip are 75 minutes of the cruise: 3 h 15 in all.
	if p.Endurance != 195*time.Minute {
		t.Errorf("endurance %v, want 3h15m", p.Endurance)
	}
	// The flight lands with its alternate fuel and its reserve and no
	// more: it cannot hold.
	if p.HoldMinutes != 0 {
		t.Errorf("the flight can hold %v minutes with no fuel for it", p.HoldMinutes)
	}
	if p.AlternateFor != "KBWI" || p.AlternateMinutes != 30 || p.TripMinutes != 120 || p.Rules != "14 CFR 121.639" {
		t.Errorf("alternate %q in %v minutes, trip %v, rules %q", p.AlternateFor, p.AlternateMinutes, p.TripMinutes, p.Rules)
	}
	// With no alternate the flight carries the trip and the 45 minutes.
	p = build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, TaxiMinutes: 10})
	if p.Block != 6720 || p.Alternate != 0 || p.Reserve != 1800 {
		t.Errorf("with no alternate: block %d, alternate %d, reserve %d; want 6720, 0, 1800", p.Block, p.Alternate, p.Reserve)
	}
	// The rule has no figure for a destination with no available alternate.
	if _, err := Build(Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Isolated: true}); err == nil {
		t.Error("121.639 planned a flight to a destination with no available alternate")
	}
}

// 14 CFR 121.645(b): fuel to the airport of release, then 10 per cent of
// the time of the flight, then the alternate, then 30 minutes at holding
// speed. A flight of 8 hours at 6,000 kg an hour burns 48,000 kg, 48
// minutes are 4,800 kg, 30 minutes to the alternate are 3,000 kg, and 30
// minutes of a hold at 5,000 kg an hour are 2,500 kg.
func TestAFlagFlightCarries10PerCentOfItsTimeAndAHold(t *testing.T) {
	heavy := Performance{Cruise: 6000, Hold: 5000}
	p := build(t, Request{Rules: Flag, Performance: heavy, Trip: Leg{Minutes: 480},
		Alternates: []Alternate{{Aerodrome: "EGKK", Leg: Leg{Minutes: 30}}}})
	want := map[string]int{PartTaxi: 0, PartTrip: 48000, PartContingency: 4800, PartAlternate: 3000, PartReserve: 2500}
	if got := parts(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("parts %v, want %v", got, want)
	}
	if p.Block != 58300 {
		t.Errorf("block %d, want 58300", p.Block)
	}
	for _, part := range p.Parts {
		if part.Name == PartContingency && part.Minutes != 48 {
			t.Errorf("the contingency is for %v minutes, want 48", part.Minutes)
		}
		if part.Name == PartReserve && part.Minutes != 30 {
			t.Errorf("the final reserve is for %v minutes, want 30", part.Minutes)
		}
	}
	// It lands with 10,300 kg. Less the alternate and the reserve, 4,800 kg
	// are 57.6 minutes of a hold at 5,000 kg an hour.
	if p.HoldMinutes < 57.59 || p.HoldMinutes > 57.61 {
		t.Errorf("the flight can hold %v minutes, want 57.6", p.HoldMinutes)
	}
	// With no alternate the hold is above the destination, and the flight
	// can hold on all that it has over the 30 minutes: 4,800 kg again.
	p = build(t, Request{Rules: Flag, Performance: heavy, Trip: Leg{Minutes: 480}})
	if p.Block != 55300 || p.HoldMinutes < 57.59 || p.HoldMinutes > 57.61 {
		t.Errorf("with no alternate: block %d, hold %v; want 55300 and 57.6", p.Block, p.HoldMinutes)
	}
	// Paragraph (c): 2 hours at normal cruising fuel consumption after the
	// trip, in place of the other reserves.
	p = build(t, Request{Rules: Flag, Performance: heavy, Trip: Leg{Minutes: 480}, Isolated: true})
	if p.Block != 60000 || p.Reserve != 12000 || p.Contingency != 0 || p.Alternate != 0 {
		t.Errorf("isolated: block %d, reserve %d, contingency %d, alternate %d; want 60000, 12000, 0, 0", p.Block, p.Reserve, p.Contingency, p.Alternate)
	}
	if _, err := Build(Request{Rules: Flag, Performance: heavy, Trip: Leg{Minutes: 480}, Isolated: true,
		Alternates: []Alternate{{Aerodrome: "EGKK", Leg: Leg{Minutes: 30}}}}); err == nil {
		t.Error("a destination with no available alternate had an alternate")
	}
	// The rule needs the burn of a hold.
	if _, err := Build(Request{Rules: Flag, Performance: Performance{Cruise: 6000}, Trip: Leg{Minutes: 480}}); err == nil {
		t.Error("121.645 planned a hold with no burn for it")
	}
}

// 14 CFR 121.641: after the alternate, 30 minutes and 15 per cent of the
// time to the destination and the alternate, or 90 minutes, whichever is
// less. 100 minutes and 20 minutes give 30 + 18 = 48 minutes: 480 kg at
// 600 kg an hour. 400 minutes and 40 minutes give 96 minutes, so 90.
func TestAFlagPropellerFlightCarries30MinutesAnd15PerCent(t *testing.T) {
	prop := Performance{Cruise: 600}
	p := build(t, Request{Rules: FlagPropeller, Performance: prop, Trip: Leg{Minutes: 100},
		Alternates: []Alternate{{Aerodrome: "TNCM", Leg: Leg{Minutes: 20}}}})
	if p.Trip != 1000 || p.Alternate != 200 || p.Reserve != 480 || p.Block != 1680 {
		t.Errorf("trip %d, alternate %d, reserve %d, block %d; want 1000, 200, 480, 1680", p.Trip, p.Alternate, p.Reserve, p.Block)
	}
	p = build(t, Request{Rules: FlagPropeller, Performance: prop, Trip: Leg{Minutes: 400},
		Alternates: []Alternate{{Aerodrome: "TNCM", Leg: Leg{Minutes: 40}}}})
	if p.Reserve != 900 {
		t.Errorf("reserve %d, want the 90 minutes: 900", p.Reserve)
	}
	// Paragraph (b): 3 hours with no available alternate.
	p = build(t, Request{Rules: FlagPropeller, Performance: prop, Trip: Leg{Minutes: 100}, Isolated: true})
	if p.Reserve != 1800 || p.Block != 2800 {
		t.Errorf("isolated: reserve %d, block %d; want 1800, 2800", p.Reserve, p.Block)
	}
}

// The basic fuel scheme: contingency is 5 per cent of the trip fuel or 5
// minutes of a hold, whichever is higher. The final reserve is 30 minutes
// of a hold. A flight with no alternate carries 15 minutes of a hold. At
// 2,400 kg an hour in the cruise and 2,400 in a hold, 5 minutes are 200
// kg, 15 minutes are 600 kg and 30 minutes are 1,200 kg.
func TestTheEuropeanSchemeByPart(t *testing.T) {
	jet := Performance{Cruise: 2400, Hold: 2400, Taxi: 12}
	// A trip of 150 minutes burns 6,000 kg: 5 per cent is 300 kg.
	p := build(t, Request{Rules: EASA, Performance: jet, Trip: Leg{Minutes: 150}, TaxiMinutes: 15,
		Alternates: []Alternate{{Aerodrome: "EDDK", Leg: Leg{Minutes: 30}}}})
	want := []Part{{PartTaxi, 180, 15}, {PartTrip, 6000, 150}, {PartContingency, 300, 0}, {PartAlternate, 1200, 30}, {PartReserve, 1200, 30}}
	if !reflect.DeepEqual(p.Parts, want) {
		t.Fatalf("parts %v, want %v", p.Parts, want)
	}
	if p.Block != 8880 {
		t.Errorf("block %d, want 8880", p.Block)
	}
	// A trip of 75 minutes burns 3,000 kg: 5 per cent is 150 kg, under the
	// 200 kg of 5 minutes of a hold.
	p = build(t, Request{Rules: EASA, Performance: jet, Trip: Leg{Minutes: 75},
		Alternates: []Alternate{{Aerodrome: "EDDK", Leg: Leg{Minutes: 30}}}})
	if p.Contingency != 200 {
		t.Errorf("contingency %d, want the 5 minutes of a hold: 200", p.Contingency)
	}
	if got := p.Parts[2]; got != (Part{PartContingency, 200, 5}) {
		t.Errorf("the contingency is %v, want 200 kg for 5 minutes", got)
	}
	// A trip of 100 minutes burns 4,000 kg: 5 per cent is the 200 kg.
	p = build(t, Request{Rules: EASA, Performance: jet, Trip: Leg{Minutes: 100}})
	if p.Contingency != 200 || p.Alternate != 600 || p.Reserve != 1200 || p.Block != 6000 {
		t.Errorf("no alternate: contingency %d, in place of the alternate %d, reserve %d, block %d; want 200, 600, 1200, 6000",
			p.Contingency, p.Alternate, p.Reserve, p.Block)
	}
	// It holds on the 200 kg and the 600 kg: 20 minutes.
	if p.HoldMinutes != 20 {
		t.Errorf("the flight can hold %v minutes, want 20", p.HoldMinutes)
	}
	// The scheme here has no figure for an isolated aerodrome.
	if _, err := Build(Request{Rules: EASA, Performance: jet, Trip: Leg{Minutes: 100}, Isolated: true}); err == nil {
		t.Error("the scheme planned a flight to an isolated aerodrome with no figure for it")
	}
	if _, err := Build(Request{Rules: EASA, Performance: Performance{Cruise: 2400}, Trip: Leg{Minutes: 100}}); err == nil {
		t.Error("the scheme planned a hold with no burn for it")
	}
}

// What the carrier adds: minutes at the hold burn, and fuel by weight.
func TestThePartsThatACarrierAdds(t *testing.T) {
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120},
		ExtraMinutes: 30, Extra: 100, Additional: 250, Discretionary: 300, Tanker: 2000})
	// 30 minutes of a hold at 2,000 kg an hour are 1,000 kg.
	want := []Part{{PartTaxi, 0, 0}, {PartTrip, 4800, 120}, {PartReserve, 1800, 45}, {PartAdditional, 250, 0},
		{PartExtra, 1100, 30}, {PartDiscretionary, 300, 0}, {PartTanker, 2000, 0}}
	if !reflect.DeepEqual(p.Parts, want) {
		t.Fatalf("parts %v, want %v", p.Parts, want)
	}
	if p.Block != 10250 || p.Extra != 1100 || p.Additional != 250 || p.Discretionary != 300 || p.Tanker != 2000 {
		t.Errorf("block %d, want 10250: %+v", p.Block, p)
	}
	// It holds on all that it has over the reserve: 3,650 kg at 2,000 kg an
	// hour are 109.5 minutes.
	if p.HoldMinutes != 109.5 {
		t.Errorf("the flight can hold %v minutes, want 109.5", p.HoldMinutes)
	}
	if _, err := Build(Request{Rules: Domestic, Performance: Performance{Cruise: 2400}, Trip: Leg{Minutes: 120}, ExtraMinutes: 30}); err == nil {
		t.Error("minutes of a hold were planned with no burn for it")
	}
	// A plan with no hold burn and no need for one says nothing of a hold.
	p = build(t, Request{Rules: Domestic, Performance: Performance{Cruise: 2400}, Trip: Leg{Minutes: 120}, Extra: 500})
	if p.HoldMinutes != 0 || p.Extra != 500 {
		t.Errorf("hold %v, extra %d; want 0 and 500", p.HoldMinutes, p.Extra)
	}
}

// Another regime is a Rules value that the caller writes. Each number of
// such a value works alone.
func TestACarriersOwnRules(t *testing.T) {
	noHold := Performance{Cruise: 2400}
	jet := Performance{Cruise: 2400, Hold: 1800}
	// A least contingency of 10 minutes of a hold, and no other rule: 300
	// kg at 1,800 kg an hour.
	own := Rules{Name: "own", ContingencyHold: 10}
	if p := build(t, Request{Rules: own, Performance: jet, Trip: Leg{Minutes: 60}}); p.Contingency != 300 || p.Block != 2700 {
		t.Errorf("contingency %d, block %d; want 300, 2700", p.Contingency, p.Block)
	}
	if _, err := Build(Request{Rules: own, Performance: noHold, Trip: Leg{Minutes: 60}}); err == nil {
		t.Error("a least contingency in a hold was planned with no burn for it")
	}
	// 20 minutes of a hold in place of an alternate: 600 kg. A release with
	// an alternate does not carry them, and needs no hold burn.
	own = Rules{Name: "own", NoAlternateHold: 20}
	if p := build(t, Request{Rules: own, Performance: jet, Trip: Leg{Minutes: 60}}); p.Alternate != 600 || p.AlternateMinutes != 20 {
		t.Errorf("in place of the alternate %d kg for %v minutes, want 600 for 20", p.Alternate, p.AlternateMinutes)
	}
	if _, err := Build(Request{Rules: own, Performance: noHold, Trip: Leg{Minutes: 60}}); err == nil {
		t.Error("a hold in place of an alternate was planned with no burn for it")
	}
	if p := build(t, Request{Rules: own, Performance: noHold, Trip: Leg{Minutes: 60},
		Alternates: []Alternate{{Aerodrome: "LFPO", Leg: Leg{Minutes: 30}}}}); p.Alternate != 1200 {
		t.Errorf("alternate %d, want 1200", p.Alternate)
	}
	// Rules with a figure for an isolated destination and a hold in place
	// of an alternate: the isolated flight carries the first and not the
	// second. 60 minutes of the cruise are 2,400 kg.
	own = Rules{Name: "own", NoAlternateHold: 20, Isolated: 60, ContingencyFuel: 0.05, ReserveMinutes: 30}
	if p := build(t, Request{Rules: own, Performance: jet, Trip: Leg{Minutes: 60}, Isolated: true}); p.Alternate != 0 || p.Reserve != 2400 || p.Contingency != 0 || p.Block != 4800 {
		t.Errorf("isolated: alternate %d, reserve %d, contingency %d, block %d; want 0, 2400, 0, 4800", p.Alternate, p.Reserve, p.Contingency, p.Block)
	}
	// Rules with no rule for an alternate say nothing of one.
	if p := build(t, Request{Rules: own, Performance: jet, Trip: Leg{Minutes: 60}, Destination: &Destination{ETA: eta}}); p.AlternateRequired || p.AlternateWhy != "" {
		t.Errorf("rules with no rule for an alternate: required %v (%q)", p.AlternateRequired, p.AlternateWhy)
	}
}

// A leg by its distance: 900 nautical miles at 450 knots are 120 minutes
// in still air, 135 minutes into 50 knots and 108 minutes with 50 knots
// behind.
func TestALegByItsDistanceAndTheWind(t *testing.T) {
	for _, c := range []struct {
		wind    float64
		minutes float64
		trip    int
	}{{0, 120, 4800}, {-50, 135, 5400}, {50, 108, 4320}} {
		p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Distance: 900, Wind: c.wind}})
		if math.Abs(p.TripMinutes-c.minutes) > 1e-9 || p.Trip != c.trip {
			t.Errorf("wind %v: %v minutes and %d kg, want %v and %d", c.wind, p.TripMinutes, p.Trip, c.minutes, c.trip)
		}
	}
	// The minutes of a leg stand when it gives both.
	if p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 100, Distance: 900}}); p.TripMinutes != 100 {
		t.Errorf("a leg with its minutes took %v minutes from its distance", p.TripMinutes)
	}
	// An alternate by its distance: 225 nautical miles are 30 minutes.
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120},
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Distance: 225}}}})
	if p.Alternate != 1200 || p.AlternateMinutes != 30 {
		t.Errorf("alternate %d kg in %v minutes, want 1200 and 30", p.Alternate, p.AlternateMinutes)
	}
	for name, r := range map[string]Request{
		"a wind as fast as the aircraft": {Rules: Domestic, Performance: plain, Trip: Leg{Distance: 900, Wind: -450}},
		"a leg with nothing":             {Rules: Domestic, Performance: plain},
		"a distance with no speed":       {Rules: Domestic, Performance: Performance{Cruise: 2400}, Trip: Leg{Distance: 900, Wind: 50}},
		"no burn of the cruise":          {Rules: Domestic, Performance: Performance{Speed: 450}, Trip: Leg{Minutes: 120}},
		"an alternate with nothing":      {Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Alternates: []Alternate{{Aerodrome: "KBWI"}}},
	} {
		if _, err := Build(r); err == nil {
			t.Errorf("%s gave a plan", name)
		}
	}
}

// The allowances of the aircraft, and a leg whose fuel the carrier gives.
func TestTheAllowancesAndACarriersOwnLeg(t *testing.T) {
	perf := plain
	perf.Climb, perf.Approach, perf.Missed = 300, 100, 50
	p := build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120},
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	// The trip: 300 + 4,800 + 100. The alternate: 50 + 300 + 1,200 + 100.
	if p.Trip != 5200 || p.Alternate != 1650 {
		t.Errorf("trip %d, alternate %d; want 5200, 1650", p.Trip, p.Alternate)
	}
	p = build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120, Fuel: 5123},
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30, Fuel: 1777}}}})
	if p.Trip != 5123 || p.Alternate != 1777 {
		t.Errorf("trip %d, alternate %d; want the carrier's own 5123 and 1777", p.Trip, p.Alternate)
	}
	// A part is a whole number of kilograms, rounded up: 100 minutes at
	// 800 kg an hour are 1,333.3 kg.
	p = build(t, Request{Rules: Domestic, Performance: Performance{Cruise: 800}, Trip: Leg{Minutes: 100}})
	if p.Trip != 1334 || p.Reserve != 600 || p.Block != 1934 {
		t.Errorf("trip %d, reserve %d, block %d; want 1334, 600, 1934", p.Trip, p.Reserve, p.Block)
	}
}

// The plan carries the fuel of the alternate that needs the most, and
// names each alternate of the release.
func TestTheMostDistantAlternate(t *testing.T) {
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Alternates: []Alternate{
		{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}, {Aerodrome: "KRIC", Leg: Leg{Minutes: 45}}, {Aerodrome: "KPHL", Leg: Leg{Minutes: 40}}}})
	if p.AlternateFor != "KRIC" || p.Alternate != 1800 || p.AlternateMinutes != 45 {
		t.Errorf("alternate %q with %d kg in %v minutes, want KRIC with 1800 in 45", p.AlternateFor, p.Alternate, p.AlternateMinutes)
	}
	if want := []string{"KBWI", "KRIC", "KPHL"}; !reflect.DeepEqual(p.Alternates, want) {
		t.Errorf("alternates %v, want %v", p.Alternates, want)
	}
}

// The fuel that a flight carries costs fuel to carry. At 0.03 kg for each
// kilogram and hour, a flight of 2 hours that lands 1,000 kg over the
// weight of its figures burns 60 kg more.
func TestTheWeightAtTheLandingCostsFuel(t *testing.T) {
	perf := plain
	perf.Carry, perf.Weight = 0.03, 60000
	w := &Weights{DryOperating: 42000, Payload: 16000}
	// It lands at 58,000 + 1,200 + 1,800 = 61,000 kg.
	p := build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120}, Weights: w,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	if p.Carry != 60 || p.Trip != 4860 {
		t.Errorf("carry %d, trip %d; want 60, 4860", p.Carry, p.Trip)
	}
	// 2,000 kg for the next leg: 3,000 kg over, 180 kg more.
	p = build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120}, Weights: w, Tanker: 2000,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	if p.Carry != 180 || p.Trip != 4980 || p.LandingWeight != 63000 {
		t.Errorf("carry %d, trip %d, landing weight %d; want 180, 4980, 63000", p.Carry, p.Trip, p.LandingWeight)
	}
	// Each part that the flight lands with is weight. 500 kg of additional
	// fuel, 30 minutes of a hold (1,000 kg) and 100 kg of extra fuel, and
	// 400 kg at the commander's discretion: 61,000 + 2,000 = 63,000 kg.
	p = build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120}, Weights: w,
		Additional: 500, ExtraMinutes: 30, Extra: 100, Discretionary: 400,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	if p.Carry != 180 || p.LandingWeight != 63000 {
		t.Errorf("carry %d, landing weight %d; want 180, 63000", p.Carry, p.LandingWeight)
	}
	for _, r := range []Request{
		{Additional: 2000}, {Extra: 2000}, {ExtraMinutes: 60}, {Discretionary: 2000},
	} {
		r.Rules, r.Performance, r.Trip, r.Weights = Domestic, perf, Leg{Minutes: 120}, w
		r.Alternates = []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}
		if p = build(t, r); p.Carry != 180 {
			t.Errorf("2,000 kg more as %+v: carry %d, want 180", r, p.Carry)
		}
	}
	// A lighter flight burns less: with no alternate it lands at 59,800 kg,
	// 200 kg under, and burns 12 kg less.
	p = build(t, Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120}, Weights: w})
	if p.Carry != -12 || p.Trip != 4788 {
		t.Errorf("carry %d, trip %d; want -12, 4788", p.Carry, p.Trip)
	}
	// The contingency of the European scheme is a share of the trip fuel,
	// which has the cost of the contingency. A trip of 200 minutes at
	// 2,400 kg an hour burns 8,000 kg at the weight of the figures. With
	// figures for 56,220 kg the sums settle at a trip of 8,400 kg and a
	// contingency of 420 kg: the flight lands at 58,000 + 420 + 600 + 1,200
	// = 60,220 kg, 4,000 kg over, and 4,000 x 0.03 x 200/60 is 400 kg.
	jet := Performance{Cruise: 2400, Hold: 2400, Carry: 0.03, Weight: 56220}
	p = build(t, Request{Rules: EASA, Performance: jet, Trip: Leg{Minutes: 200}, Weights: w})
	if p.Trip != 8400 || p.Contingency != 420 || p.Carry != 400 {
		t.Errorf("trip %d, contingency %d, carry %d; want 8400, 420, 400", p.Trip, p.Contingency, p.Carry)
	}
	if _, err := Build(Request{Rules: Domestic, Performance: perf, Trip: Leg{Minutes: 120}}); err == nil {
		t.Error("a burn that changes with the weight was planned with no weights")
	}
}

// The weights of the flight against the limits of the aircraft.
func TestTheWeightsAgainstTheLimits(t *testing.T) {
	w := Weights{DryOperating: 42600, Payload: 16000, MaxZeroFuel: 62500, MaxTakeOff: 78000, MaxLanding: 66000, MaxFuel: 19000}
	r := Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, TaxiMinutes: 10, Weights: &w,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}}
	p := build(t, r)
	// Zero fuel 58,600. Take-off with 7,800 kg of fuel 66,400. Landing
	// after 4,800 kg 61,600.
	if p.ZeroFuelWeight != 58600 || p.TakeOffWeight != 66400 || p.LandingWeight != 61600 {
		t.Errorf("weights %d, %d, %d; want 58600, 66400, 61600", p.ZeroFuelWeight, p.TakeOffWeight, p.LandingWeight)
	}
	// The room: 3,900 under the zero fuel limit, 11,600 under the take-off
	// limit, 4,400 under the landing limit. The tanks have room for 11,080.
	if len(p.Over) != 0 || p.Underload != 3900 || p.FuelRoom != 4400 {
		t.Errorf("over %v, underload %d, room for fuel %d; want none, 3900, 4400", p.Over, p.Underload, p.FuelRoom)
	}
	// 5,000 kg more of payload: 1,100 over the zero fuel limit and 600 over
	// the landing limit.
	w.Payload = 21000
	p = build(t, r)
	if want := []Excess{{LimitZeroFuel, 1100}, {LimitLanding, 600}}; !reflect.DeepEqual(p.Over, want) {
		t.Errorf("over %v, want %v", p.Over, want)
	}
	if p.Underload != -1100 || p.FuelRoom != -600 {
		t.Errorf("underload %d, room for fuel %d; want -1100, -600", p.Underload, p.FuelRoom)
	}
	// A take-off limit of 70,000 kg: the flight is 1,400 over it.
	w.MaxTakeOff = 70000
	p = build(t, r)
	if want := []Excess{{LimitZeroFuel, 1100}, {LimitTakeOff, 1400}, {LimitLanding, 600}}; !reflect.DeepEqual(p.Over, want) {
		t.Errorf("over %v, want %v", p.Over, want)
	}
	if p.Underload != -1400 {
		t.Errorf("underload %d, want -1400", p.Underload)
	}
	// Tanks of 7,000 kg do not hold the 7,920 kg of the plan. The payload
	// has nothing to do with it.
	w = Weights{DryOperating: 42600, Payload: 16000, MaxFuel: 7000}
	p = build(t, r)
	if want := []Excess{{LimitFuel, 920}}; !reflect.DeepEqual(p.Over, want) {
		t.Errorf("over %v, want %v", p.Over, want)
	}
	if p.Underload != 0 || p.FuelRoom != -920 {
		t.Errorf("underload %d, room for fuel %d; want 0, -920", p.Underload, p.FuelRoom)
	}
	// A take-off limit of 68,000 kg leaves room for 1,600 kg of fuel, and a
	// landing limit of 62,000 kg leaves room for 400 kg of payload.
	w = Weights{DryOperating: 42600, Payload: 16000, MaxZeroFuel: 62500, MaxTakeOff: 68000, MaxLanding: 66000, MaxFuel: 19000}
	if p = build(t, r); p.FuelRoom != 1600 || p.Underload != 1600 {
		t.Errorf("a take-off limit of 68,000: room for fuel %d, underload %d; want 1600, 1600", p.FuelRoom, p.Underload)
	}
	w = Weights{DryOperating: 42600, Payload: 16000, MaxZeroFuel: 62500, MaxTakeOff: 78000, MaxLanding: 62000, MaxFuel: 19000}
	if p = build(t, r); p.FuelRoom != 400 || p.Underload != 400 {
		t.Errorf("a landing limit of 62,000: room for fuel %d, underload %d; want 400, 400", p.FuelRoom, p.Underload)
	}
	// A flight at a limit is not over it.
	w = Weights{DryOperating: 42600, Payload: 16000, MaxZeroFuel: 58600, MaxTakeOff: 66400, MaxLanding: 61600, MaxFuel: 7920}
	if p = build(t, r); len(p.Over) != 0 || p.Underload != 0 || p.FuelRoom != 0 {
		t.Errorf("at each limit: over %v, underload %d, room %d", p.Over, p.Underload, p.FuelRoom)
	}
	// With no limit the plan has the weights and no room to give.
	w = Weights{DryOperating: 42600, Payload: 16000}
	if p = build(t, r); len(p.Over) != 0 || p.Underload != 0 || p.FuelRoom != 0 || p.TakeOffWeight != 66400 {
		t.Errorf("no limits: over %v, underload %d, room %d, take-off %d", p.Over, p.Underload, p.FuelRoom, p.TakeOffWeight)
	}
}

var eta = time.Date(2027, 1, 24, 18, 0, 0, 0, time.UTC)

// sky is a forecast for the whole evening.
func sky(ceiling, visibility int) []Forecast {
	return []Forecast{{From: eta.Add(-6 * time.Hour), To: eta.Add(6 * time.Hour), Ceiling: ceiling, Visibility: visibility}}
}

// 14 CFR 121.619(a): no alternate with a ceiling of at least 2,000 feet
// and a visibility of at least 3 miles for 1 hour before and after the
// estimated time of arrival.
func TestADomesticFlightNeedsAnAlternateUnder2000FeetAnd3Miles(t *testing.T) {
	for _, c := range []struct {
		name     string
		forecast []Forecast
		required bool
	}{
		{"at the limits", sky(2000, Miles(3)), false},
		{"no ceiling", sky(NoCeiling, 9999), false},
		{"a ceiling of 1,999 feet", sky(1999, Miles(3)), true},
		{"a second forecast for 20 minutes inside the first", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999},
			{From: eta.Add(-10 * time.Minute), To: eta.Add(10 * time.Minute), Ceiling: 5000, Visibility: 9999}}, false},
		{"a low visibility that ends 30 minutes before the arrival", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(-30 * time.Minute), Ceiling: 5000, Visibility: 1600},
			{From: eta.Add(-30 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, true},
		{"a low ceiling that ends 30 minutes before the arrival", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(-30 * time.Minute), Ceiling: 500, Visibility: 9999},
			{From: eta.Add(-30 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, true},
		{"a visibility of 1 metre less", sky(2000, Miles(3)-1), true},
		{"no forecast", nil, true},
		{"a forecast that ends 30 minutes after the arrival", []Forecast{{From: eta.Add(-6 * time.Hour), To: eta.Add(30 * time.Minute), Ceiling: 5000, Visibility: 9999}}, true},
		{"a forecast that begins 30 minutes before the arrival", []Forecast{{From: eta.Add(-30 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, true},
		{"2 forecasts with 10 minutes between them", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta, Ceiling: 5000, Visibility: 9999},
			{From: eta.Add(10 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, true},
		{"fog that lifts 1 hour before the arrival", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(-time.Hour), Ceiling: 200, Visibility: 400},
			{From: eta.Add(-time.Hour), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, false},
		{"fog that lifts 59 minutes before the arrival", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(-59 * time.Minute), Ceiling: 200, Visibility: 400},
			{From: eta.Add(-59 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999}}, true},
		{"fog that comes 1 hour after the arrival", []Forecast{
			{From: eta.Add(time.Hour), To: eta.Add(6 * time.Hour), Ceiling: 200, Visibility: 400},
			{From: eta.Add(-6 * time.Hour), To: eta.Add(time.Hour), Ceiling: 5000, Visibility: 9999}}, false},
		{"fog that comes 59 minutes after the arrival", []Forecast{
			{From: eta.Add(59 * time.Minute), To: eta.Add(6 * time.Hour), Ceiling: 200, Visibility: 400},
			{From: eta.Add(-6 * time.Hour), To: eta.Add(59 * time.Minute), Ceiling: 5000, Visibility: 9999}}, true},
		{"a low visibility for 20 minutes around the arrival", []Forecast{
			{From: eta.Add(-6 * time.Hour), To: eta.Add(6 * time.Hour), Ceiling: 5000, Visibility: 9999},
			{From: eta.Add(-10 * time.Minute), To: eta.Add(10 * time.Minute), Ceiling: 5000, Visibility: 1600}}, true},
	} {
		// A long flight is no reason in a domestic operation.
		got, why := Domestic.Alternate(Destination{ETA: eta, Flight: 9 * time.Hour, Forecast: c.forecast})
		if got != c.required || why == "" {
			t.Errorf("%s: required %v (%s), want %v", c.name, got, why, c.required)
		}
	}
}

// 14 CFR 121.621(a)(1): no alternate when the flight is not more than 6
// hours and the ceiling and the visibility are above limits that follow
// the minima of the airport.
func TestAFlagFlightNeedsAnAlternateByTheMinimaOfTheAirport(t *testing.T) {
	for _, c := range []struct {
		name     string
		d        Destination
		required bool
	}{
		{"6 hours, 2,000 feet, 3 miles", Destination{Flight: 6 * time.Hour, Forecast: sky(2000, Miles(3)), Minimum: 200, MinimumVisibility: 800}, false},
		{"6 hours and 1 minute", Destination{Flight: 6*time.Hour + time.Minute, Forecast: sky(NoCeiling, 9999), Minimum: 200}, true},
		{"1,999 feet", Destination{Flight: time.Hour, Forecast: sky(1999, 9999), Minimum: 200}, true},
		// 1,500 feet above a minimum of 700 feet is 2,200 feet.
		{"a minimum of 700 feet and a ceiling of 2,199", Destination{Flight: time.Hour, Forecast: sky(2199, 9999), Minimum: 700}, true},
		{"a minimum of 700 feet and a ceiling of 2,200", Destination{Flight: time.Hour, Forecast: sky(2200, 9999), Minimum: 700}, false},
		// A circling approach: 1,500 feet above its MDA, and the 2,000 feet
		// of the other case do not apply.
		{"circling at 300 feet and a ceiling of 1,800", Destination{Flight: time.Hour, Forecast: sky(1800, 9999), Circling: true, CirclingMDA: 300, Minimum: 700}, false},
		{"circling at 300 feet and a ceiling of 1,799", Destination{Flight: time.Hour, Forecast: sky(1799, 9999), Circling: true, CirclingMDA: 300}, true},
		{"circling at 900 feet and a ceiling of 2,300", Destination{Flight: time.Hour, Forecast: sky(2300, 9999), Circling: true, CirclingMDA: 900}, true},
		// 2 miles more than a minimum of 1 mile is the 3 miles.
		{"a minimum of 1 mile and 3 miles", Destination{Flight: time.Hour, Forecast: sky(5000, Miles(3)), MinimumVisibility: Miles(1)}, false},
		{"a visibility of 1 metre under 3 miles", Destination{Flight: time.Hour, Forecast: sky(5000, Miles(3)-1)}, true},
		// 2 miles more than a minimum of 2,400 metres is 5,618 metres.
		{"a minimum of 2,400 m and 5,617 m", Destination{Flight: time.Hour, Forecast: sky(5000, 5617), MinimumVisibility: 2400}, true},
		{"a minimum of 2,400 m and 5,618 m", Destination{Flight: time.Hour, Forecast: sky(5000, 5618), MinimumVisibility: 2400}, false},
		{"no forecast", Destination{Flight: time.Hour}, true},
	} {
		c.d.ETA = eta
		for _, rules := range []Rules{Flag, FlagPropeller} {
			got, why := rules.Alternate(c.d)
			if got != c.required || why == "" {
				t.Errorf("%s, %s: required %v (%s), want %v", rules.Name, c.name, got, why, c.required)
			}
		}
	}
}

// Point CAT.OP.MPA.180(b): no destination alternate when the flight is not
// more than 6 hours, the destination has 2 separate runways, and the
// ceiling is at least 2,000 feet or the circling height and 500 feet, with
// a visibility of at least 5 kilometres. An isolated aerodrome has none.
func TestAEuropeanFlightNeedsAnAlternateWithout2RunwaysAndTheWeather(t *testing.T) {
	for _, c := range []struct {
		name     string
		d        Destination
		required bool
	}{
		{"6 hours, 2 runways, 2,000 feet, 5 km", Destination{Flight: 6 * time.Hour, Runways: 2, Forecast: sky(2000, 5000)}, false},
		{"6 hours and 1 minute", Destination{Flight: 6*time.Hour + time.Minute, Runways: 2, Forecast: sky(NoCeiling, 9999)}, true},
		{"1 runway", Destination{Flight: time.Hour, Runways: 1, Forecast: sky(NoCeiling, 9999)}, true},
		{"1,999 feet", Destination{Flight: time.Hour, Runways: 2, Forecast: sky(1999, 9999)}, true},
		{"4,999 m", Destination{Flight: time.Hour, Runways: 2, Forecast: sky(5000, 4999)}, true},
		// A circling height of 1,600 feet and 500 feet are 2,100 feet.
		{"a circling height of 1,600 feet and a ceiling of 2,099", Destination{Flight: time.Hour, Runways: 2, CirclingHeight: 1600, Forecast: sky(2099, 9999)}, true},
		{"a circling height of 1,600 feet and a ceiling of 2,100", Destination{Flight: time.Hour, Runways: 2, CirclingHeight: 1600, Forecast: sky(2100, 9999)}, false},
		{"a circling height of 900 feet and a ceiling of 1,999", Destination{Flight: time.Hour, Runways: 2, CirclingHeight: 900, Forecast: sky(1999, 9999)}, true},
		{"no forecast", Destination{Flight: time.Hour, Runways: 2}, true},
		{"an isolated aerodrome", Destination{Flight: 9 * time.Hour, Isolated: true}, false},
	} {
		c.d.ETA = eta
		got, why := EASA.Alternate(c.d)
		if got != c.required || why == "" {
			t.Errorf("%s: required %v (%s), want %v", c.name, got, why, c.required)
		}
	}
}

// A plan says whether its rules require an alternate, and refuses a
// release that has none when they do.
func TestAPlanWithAForecast(t *testing.T) {
	good := &Destination{ETA: eta, Flight: 2 * time.Hour, Forecast: sky(5000, 9999)}
	bad := &Destination{ETA: eta, Flight: 2 * time.Hour, Forecast: sky(800, 3000)}
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Destination: good})
	if p.AlternateRequired || p.AlternateWhy == "" {
		t.Errorf("good weather: required %v (%q)", p.AlternateRequired, p.AlternateWhy)
	}
	if _, err := Build(Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Destination: bad}); err == nil || !strings.Contains(err.Error(), "ceiling 800 ft") {
		t.Errorf("a release with no alternate under a ceiling of 800 feet: %v", err)
	}
	p = build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, Destination: bad,
		Alternates: []Alternate{{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}}})
	if !p.AlternateRequired || !strings.Contains(p.AlternateWhy, "ceiling 800 ft") {
		t.Errorf("bad weather: required %v (%q)", p.AlternateRequired, p.AlternateWhy)
	}
	// A destination with no available alternate has none to name.
	heavy := Performance{Cruise: 6000, Hold: 5000}
	if p = build(t, Request{Rules: Flag, Performance: heavy, Trip: Leg{Minutes: 480}, Isolated: true, Destination: bad}); !p.AlternateRequired {
		t.Error("the plan does not say that the weather requires an alternate")
	}
	// A plan with no destination says nothing.
	if p = build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}}); p.AlternateRequired || p.AlternateWhy != "" {
		t.Errorf("no destination: required %v (%q)", p.AlternateRequired, p.AlternateWhy)
	}
}

// Fuel for the next leg: 2,000 kg on a trip of 2 hours at 0.03 cost 120 kg
// to carry. At 0.80 here and 1.00 there the carrier saves 2,000 less
// 2,120 x 0.80 = 304. At 0.84 there it loses 16. The prices are level at
// 1.06 for each 1.00 here.
func TestTheMoneyOfFuelForTheNextLeg(t *testing.T) {
	got := Tanker(2000, 120, 0.03, 0.80, 1.00)
	if got.Kg != 2000 || got.Burn != 120 || round2(got.Saving) != 304 || round2(got.BreakEven) != 1.06 {
		t.Errorf("%+v; want 2000 kg, 120 kg to carry, a saving of 304 and level prices at 1.06", got)
	}
	if got = Tanker(2000, 120, 0.03, 0.80, 0.84); round2(got.Saving) != -16 {
		t.Errorf("a saving of %v, want -16", got.Saving)
	}
	// At the level price the fuel saves nothing.
	if got = Tanker(2000, 120, 0.03, 1.00, 1.06); round2(got.Saving) != 0 {
		t.Errorf("a saving of %v at the level price", got.Saving)
	}
}

func round2(v float64) float64 { return float64(int64(v*100+0.5*sign(v))) / 100 }

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// The plan in the flight plan message: at most 2 alternates in field 16,
// and the endurance in item 19.
func TestThePlanFillsTheFlightPlanMessage(t *testing.T) {
	p := build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}, TaxiMinutes: 10, Alternates: []Alternate{
		{Aerodrome: "KBWI", Leg: Leg{Minutes: 30}}, {Aerodrome: "KRIC", Leg: Leg{Minutes: 30}}, {Aerodrome: "KPHL", Leg: Leg{Minutes: 30}}}})
	m := &ats.Message{Type: ats.TypeFPL, AircraftID: "UAL1447", Rules: "I", FlightType: "S", AircraftType: "A320", Wake: "M",
		Equipment: "SDGIRWZ/S", Departure: "KORD", EOBT: "2130", Route: "N0450F350 DCT", Destination: "KIAD", EET: "0200",
		Other:         []ats.Item{{Key: "DOF", Value: "270124"}},
		Supplementary: []ats.Item{{Key: "P", Value: "150"}, {Key: "E", Value: "0100"}}}
	p.File(m)
	if want := []string{"KBWI", "KRIC"}; !reflect.DeepEqual(m.Alternates, want) {
		t.Errorf("alternates %v, want %v", m.Alternates, want)
	}
	if want := []ats.Item{{Key: "P", Value: "150"}, {Key: "E", Value: "0315"}}; !reflect.DeepEqual(m.Supplementary, want) {
		t.Errorf("item 19 %v, want %v", m.Supplementary, want)
	}
	text, err := ats.Build(m)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-KIAD0200 KBWI KRIC\n-DOF/270124\n-P/150 E/0315)"; !strings.HasSuffix(text, want) {
		t.Errorf("the message ends %q, want %q", text[len(text)-len(want):], want)
	}
	// The endurance is the first element of an item 19 that had none.
	m.Supplementary = []ats.Item{{Key: "P", Value: "150"}}
	p.File(m)
	if want := []ats.Item{{Key: "E", Value: "0315"}, {Key: "P", Value: "150"}}; !reflect.DeepEqual(m.Supplementary, want) {
		t.Errorf("item 19 %v, want %v", m.Supplementary, want)
	}
	// A message with no item 19 gets the endurance.
	m.Supplementary = nil
	p.File(m)
	if want := []ats.Item{{Key: "E", Value: "0315"}}; !reflect.DeepEqual(m.Supplementary, want) {
		t.Errorf("item 19 %v, want %v", m.Supplementary, want)
	}
	// A plan with no alternate leaves none in the message.
	build(t, Request{Rules: Domestic, Performance: plain, Trip: Leg{Minutes: 120}}).File(m)
	if len(m.Alternates) != 0 {
		t.Errorf("alternates %v from a plan with none", m.Alternates)
	}
}
