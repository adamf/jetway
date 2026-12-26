// Package dispatch is the arithmetic of a dispatch release: the fuel that a
// flight must carry under a set of rules, part by part, the weights of the
// flight against its limits, and whether the rules require a destination
// alternate with a given forecast.
//
// The package has no aircraft data. Each figure of the aircraft is an
// input: the burn by the hour in the cruise and in a hold, the burn of the
// taxi, the speed, and the weights. A carrier gives its own performance
// figures, or gives the fuel of a leg from its own flight planning system
// (Leg.Fuel).
//
// Four sets of rules are shipped. Three are 14 CFR Part 121, read at
// law.cornell.edu: Domestic is §121.639, Flag is §121.645(b) and (c) for a
// turbine-engine aeroplane that is not a turbo-propeller, and
// FlagPropeller is §121.641 for the others. EASA is the basic fuel scheme
// of point CAT.OP.MPA.181 of Regulation (EU) No 965/2012 with AMC1 to that
// point, read on the copy of that regulation in the regulatory library of
// the Civil Aviation Authority of the United Kingdom. Each Rules value
// says which paragraph gives each of its numbers. Another regime is a
// Rules value that the caller writes.
//
// The names of the parts are those of the European scheme: taxi, trip,
// contingency, alternate, final reserve, additional, extra, discretionary.
// Part 121 gives its parts no names. Its fuel to the airport of dispatch
// is the trip, its 10 per cent of the time of the flight is the
// contingency, and its 45 minutes or 30 minutes after the alternate is
// the final reserve. Fuel that a carrier loads for a later leg has the
// name tanker.
//
// These parts of the rules are not here. §121.619 asks for a second
// alternate when the weather at the destination and at the first alternate
// is marginal, and does not say what marginal is. §121.647 lists the
// factors of the fuel to the destination: the caller gives the wind in the
// leg, the traffic delays in the extra minutes, and the approach in the
// performance figures. The European scheme has variations (a reduced
// contingency, an isolated aerodrome) that this package does not have.
package dispatch

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/adamf/jetway/pkg/ats"
)

// Rules is the fuel rules of 1 regime. A share is a fraction: 0.10 is 10
// per cent. A time is in minutes.
type Rules struct {
	Name string
	// ContingencyTime is the share of the time of the trip for which the
	// flight carries fuel at the cruise burn.
	ContingencyTime float64
	// ContingencyFuel is the share of the trip fuel that the flight carries
	// as contingency. ContingencyHold is the least contingency, as minutes
	// at the hold burn.
	ContingencyFuel float64
	ContingencyHold float64
	// The final reserve is ReserveMinutes, and ReserveShare of the time of
	// the trip and of the alternate. It is at most ReserveMost minutes when
	// ReserveMost is set. ReserveHold says that it is at the hold burn, and
	// not at the cruise burn.
	ReserveMinutes float64
	ReserveShare   float64
	ReserveMost    float64
	ReserveHold    bool
	// NoAlternateHold is the minutes at the hold burn that a plan with no
	// alternate carries in place of the fuel to an alternate.
	NoAlternateHold float64
	// Isolated is the minutes at the cruise burn that a flight carries
	// after its trip when no alternate is available for its destination.
	// They are in place of each other reserve of the rules. Rules with no
	// such figure refuse the flight.
	Isolated float64
	// Alternate says whether the rules require a destination alternate,
	// and why.
	Alternate func(Destination) (required bool, why string)
}

// Domestic is 14 CFR 121.639, "Fuel supply: All domestic operations": fuel
// to fly to the airport of dispatch (a), then to fly to and land at the
// most distant alternate where one is required (b), then to fly for 45
// minutes at normal cruising fuel consumption (c). An alternate is
// required by §121.619.
var Domestic = Rules{Name: "14 CFR 121.639", ReserveMinutes: 45, Alternate: alternate619}

// Flag is 14 CFR 121.645(b), for a turbine-engine aeroplane that is not a
// turbo-propeller in a flag operation outside the 48 contiguous states:
// fuel to fly to and land at the airport of release (1), then for 10 per
// cent of the time of that flight (2), then to the most distant alternate
// if one is required (3), then for 30 minutes at holding speed at 1,500
// feet above the alternate, or above the destination with no alternate
// (4). The rule gives no burn for the 10 per cent: this package uses the
// cruise burn. Paragraph (c) gives a destination with no available
// alternate 2 hours at normal cruising fuel consumption. An alternate is
// required by §121.621.
var Flag = Rules{Name: "14 CFR 121.645", ContingencyTime: 0.10, ReserveMinutes: 30, ReserveHold: true,
	Isolated: 120, Alternate: alternate621}

// FlagPropeller is 14 CFR 121.641, for a nonturbine or turbo-propeller
// aeroplane in a flag operation: fuel to the airport of dispatch (a)(1),
// then to the most distant alternate (2), then for 30 minutes and 15 per
// cent of the time to those airports, or for 90 minutes, whichever is
// less, at normal cruising fuel consumption (3). Paragraph (b) gives a
// destination with no available alternate 3 hours.
var FlagPropeller = Rules{Name: "14 CFR 121.641", ReserveMinutes: 30, ReserveShare: 0.15, ReserveMost: 90,
	Isolated: 180, Alternate: alternate621}

// EASA is the basic fuel scheme of point CAT.OP.MPA.181(c) for a
// turbine-engined aeroplane: taxi (1), trip (2), contingency (3),
// destination alternate (4), final reserve (5), additional (6), extra (7)
// and discretionary (8). AMC1 to the point gives the contingency: 5 per
// cent of the planned trip fuel, or 5 minutes at holding speed at 1,500
// feet above the destination, whichever is higher. Point (c)(5) gives the
// final reserve: 30 minutes at holding speed at 1,500 feet. Point
// (c)(4)(ii) gives a flight with no alternate 15 minutes at holding speed
// at the destination. An alternate is required as point CAT.OP.MPA.180(b)
// of the regulation had it before the fuel schemes.
var EASA = Rules{Name: "CAT.OP.MPA.181", ContingencyFuel: 0.05, ContingencyHold: 5, ReserveMinutes: 30,
	ReserveHold: true, NoAlternateHold: 15, Alternate: alternate180}

// Performance is the figures of the aircraft. The carrier gives them.
// Fuel is in kilograms.
type Performance struct {
	// Cruise is the burn at normal cruising fuel consumption, and Hold the
	// burn at holding speed at 1,500 feet above an aerodrome in standard
	// conditions. Both are for 1 hour. Taxi is the burn on the ground for
	// 1 minute.
	Cruise, Hold, Taxi float64
	// Speed is the true airspeed of the cruise in knots. A leg that gives
	// a distance needs it.
	Speed float64
	// Climb is the fuel that a take-off and a climb take more than the
	// same time in the cruise. Approach is the fuel of 1 approach and
	// landing. Missed is the fuel of a missed approach at the destination,
	// which is the first part of the flight to an alternate.
	Climb, Approach, Missed float64
	// Carry is the fuel that 1 kilogram more of landing weight costs for
	// each hour of the trip. Weight is the landing weight at which the
	// other figures hold. With Carry at 0 the weight does not change the
	// burn.
	Carry, Weight float64
}

// Leg is a flight from one aerodrome to another.
type Leg struct {
	// Minutes is the time in the air. A leg with no Minutes gives its
	// Distance in nautical miles and the Wind along its track in knots: a
	// wind on the tail is positive and a wind on the nose is negative.
	Minutes  float64
	Distance float64
	Wind     float64
	// Fuel is the fuel of the leg from the carrier's own figures. When it
	// is set the plan does not work the fuel out.
	Fuel float64
}

// minutes is the time of the leg in the air.
func (l Leg) minutes(p Performance) (float64, error) {
	if l.Minutes > 0 {
		return l.Minutes, nil
	}
	if l.Distance <= 0 {
		return 0, fmt.Errorf("dispatch: a leg needs its minutes or its distance")
	}
	if p.Speed <= 0 {
		return 0, fmt.Errorf("dispatch: a leg with a distance needs the speed of the aircraft")
	}
	ground := p.Speed + l.Wind
	if ground <= 0 {
		return 0, fmt.Errorf("dispatch: a wind of %.0f knots on the nose leaves no ground speed", -l.Wind)
	}
	return l.Distance / ground * 60, nil
}

// Alternate is an alternate aerodrome of the release and the flight to it
// from the destination.
type Alternate struct {
	// Aerodrome is the location indicator.
	Aerodrome string
	Leg
}

// Weights is the weights of the flight and the limits of the aircraft, in
// kilograms. A limit of 0 is a limit that the caller did not give.
type Weights struct {
	// DryOperating is the aircraft with its crew and its catering, with no
	// fuel and no payload. Payload is the passengers, the bags, the cargo
	// and the mail.
	DryOperating, Payload int
	MaxZeroFuel           int
	MaxTakeOff            int
	MaxLanding            int
	// MaxFuel is the usable fuel that the tanks hold.
	MaxFuel int
}

// Request is the inputs of a plan.
type Request struct {
	Rules       Rules
	Performance Performance
	// Trip is the flight to the destination.
	Trip Leg
	// TaxiMinutes is the time from the gate to the take-off.
	TaxiMinutes float64
	// Alternates is the alternates of the release. The plan carries the
	// fuel of the one that needs the most. With none, the plan has no
	// alternate.
	Alternates []Alternate
	// Isolated says that no alternate is available for the destination.
	Isolated bool
	// ExtraMinutes is minutes at the hold burn that the carrier adds: its
	// own policy, and the traffic delays that it expects. Extra, Additional
	// and Discretionary are fuel that the caller gives in kilograms.
	// Tanker is fuel for a later leg.
	ExtraMinutes  float64
	Extra         float64
	Additional    float64
	Discretionary float64
	Tanker        float64
	// Weights is the weights of the flight. A plan with none checks no
	// limit.
	Weights *Weights
	// Destination is the forecast and the minima of the destination. A
	// plan with none does not say whether an alternate is required.
	Destination *Destination
}

// Part is 1 part of the fuel.
type Part struct {
	// Name is taxi, trip, contingency, alternate, final reserve,
	// additional, extra, discretionary or tanker.
	Name string
	Kg   int
	// Minutes is the time that the part is for. It is 0 for a part that
	// the caller gave as a weight.
	Minutes float64
}

// The names of the parts.
const (
	PartTaxi          = "taxi"
	PartTrip          = "trip"
	PartContingency   = "contingency"
	PartAlternate     = "alternate"
	PartReserve       = "final reserve"
	PartAdditional    = "additional"
	PartExtra         = "extra"
	PartDiscretionary = "discretionary"
	PartTanker        = "tanker"
)

// Excess is a limit that the flight is over.
type Excess struct {
	// Limit is LimitZeroFuel, LimitTakeOff, LimitLanding or LimitFuel.
	Limit string
	Kg    int
}

// The names of the limits.
const (
	LimitZeroFuel = "zero fuel weight"
	LimitTakeOff  = "take-off weight"
	LimitLanding  = "landing weight"
	LimitFuel     = "fuel capacity"
)

// Plan is the fuel plan of a flight. Fuel and weights are in kilograms.
type Plan struct {
	// Rules is the name of the rules.
	Rules string
	// Parts is each part of the fuel that the plan has, in the order of the
	// scheme. The fields below have the same figures by name.
	Parts                          []Part
	Taxi, Trip, Contingency        int
	Alternate, Reserve, Additional int
	Extra, Discretionary, Tanker   int
	// Carry is the part of the trip fuel that the weight of the flight
	// over the weight of the performance figures costs. It is negative for
	// a lighter flight.
	Carry int
	// Block is the fuel at the gate: the total. TakeOff is the fuel at the
	// take-off, and Landing the fuel that the plan has at the destination.
	Block, TakeOff, Landing int
	// TripMinutes is the time of the trip in the air, and
	// AlternateMinutes the time to the alternate whose fuel the plan
	// carries. AlternateFor is that alternate.
	TripMinutes      float64
	AlternateMinutes float64
	AlternateFor     string
	// Alternates is the alternates of the release, as the request gave
	// them.
	Alternates []string
	// Endurance is the time that the fuel at the take-off lasts: the time
	// of the trip, and the fuel that is left after it at the cruise burn.
	Endurance time.Duration
	// HoldMinutes is the time that the flight can hold at its destination
	// before it must leave for its alternate with its final reserve: the
	// fuel at the destination less the alternate and the final reserve,
	// at the hold burn. It is 0 when the request gave no hold burn.
	HoldMinutes float64
	// AlternateRequired says that the rules require a destination
	// alternate with the forecast of the request, and AlternateWhy the
	// reason. Both are empty when the request gave no destination.
	AlternateRequired bool
	AlternateWhy      string
	// The weights of the flight, when the request gave them. Over is each
	// limit that the flight is over. Underload is the payload that the
	// flight can still take, and it is negative when a weight is over its
	// limit. FuelRoom is the fuel that the flight can still take.
	ZeroFuelWeight, TakeOffWeight, LandingWeight int
	Over                                         []Excess
	Underload, FuelRoom                          int
}

// kg rounds a weight of fuel up to a whole kilogram.
func kg(v float64) int { return int(math.Ceil(v - 1e-6)) }

// Build works out the fuel plan of a flight.
func Build(r Request) (*Plan, error) {
	perf, rules := r.Performance, r.Rules
	if perf.Cruise <= 0 {
		return nil, fmt.Errorf("dispatch: the performance figures need the burn of the cruise")
	}
	needHold := rules.ContingencyHold > 0 || rules.ReserveHold || r.ExtraMinutes > 0 ||
		(rules.NoAlternateHold > 0 && len(r.Alternates) == 0)
	if needHold && perf.Hold <= 0 {
		return nil, fmt.Errorf("dispatch: %s needs the burn of a hold", rules.Name)
	}
	if perf.Carry != 0 && r.Weights == nil {
		return nil, fmt.Errorf("dispatch: a burn that changes with the weight needs the weights of the flight")
	}
	if r.Isolated && len(r.Alternates) > 0 {
		return nil, fmt.Errorf("dispatch: a destination with no available alternate has alternates")
	}
	if r.Isolated && rules.Isolated <= 0 {
		return nil, fmt.Errorf("dispatch: %s has no figure for a destination with no available alternate", rules.Name)
	}
	tripMin, err := r.Trip.minutes(perf)
	if err != nil {
		return nil, err
	}
	p := &Plan{Rules: rules.Name, TripMinutes: tripMin}
	if d := r.Destination; d != nil && rules.Alternate != nil {
		p.AlternateRequired, p.AlternateWhy = rules.Alternate(*d)
		if p.AlternateRequired && len(r.Alternates) == 0 && !r.Isolated {
			return nil, fmt.Errorf("dispatch: %s requires an alternate (%s) and the release has none", rules.Name, p.AlternateWhy)
		}
	}
	// The trip at the weight of the performance figures.
	base := r.Trip.Fuel
	if base <= 0 {
		base = perf.Climb + perf.Cruise*tripMin/60 + perf.Approach
	}
	// The alternate that needs the most fuel.
	var alternate, altMin float64
	for _, a := range r.Alternates {
		p.Alternates = append(p.Alternates, a.Aerodrome)
		m, err := a.minutes(perf)
		if err != nil {
			return nil, err
		}
		fuel := a.Fuel
		if fuel <= 0 {
			fuel = perf.Missed + perf.Climb + perf.Cruise*m/60 + perf.Approach
		}
		if fuel > alternate {
			alternate, altMin, p.AlternateFor = fuel, m, a.Aerodrome
		}
	}
	if len(r.Alternates) == 0 && !r.Isolated && rules.NoAlternateHold > 0 {
		alternate, altMin = perf.Hold*rules.NoAlternateHold/60, rules.NoAlternateHold
	}
	// The final reserve.
	var reserve, reserveMin float64
	switch {
	case r.Isolated:
		reserveMin = rules.Isolated
		reserve = perf.Cruise * reserveMin / 60
	default:
		reserveMin = rules.ReserveMinutes + rules.ReserveShare*(tripMin+altMin)
		if rules.ReserveMost > 0 && reserveMin > rules.ReserveMost {
			reserveMin = rules.ReserveMost
		}
		burn := perf.Cruise
		if rules.ReserveHold {
			burn = perf.Hold
		}
		reserve = burn * reserveMin / 60
	}
	extra := r.Extra + perf.Hold*r.ExtraMinutes/60
	// The contingency is a share of the trip fuel, and the trip fuel has
	// the cost of the weight at the landing, which has the contingency. A
	// few turns settle the 2.
	contingency := func(trip float64) (float64, float64) {
		if r.Isolated {
			return 0, 0
		}
		c := perf.Cruise*rules.ContingencyTime*tripMin/60 + rules.ContingencyFuel*trip
		if least := perf.Hold * rules.ContingencyHold / 60; c < least {
			return least, rules.ContingencyHold
		}
		return c, rules.ContingencyTime * tripMin
	}
	trip, carry := base, 0.0
	cont, contMin := contingency(trip)
	if perf.Carry != 0 {
		zero := float64(r.Weights.DryOperating + r.Weights.Payload)
		for i := 0; i < 50; i++ {
			landing := zero + cont + alternate + reserve + r.Additional + extra + r.Discretionary + r.Tanker
			next := perf.Carry * tripMin / 60 * (landing - perf.Weight)
			settled := math.Abs(next-carry) < 1e-6
			carry = next
			trip = base + carry
			cont, contMin = contingency(trip)
			if settled {
				break
			}
		}
	}
	p.Taxi = kg(perf.Taxi * r.TaxiMinutes)
	p.Trip, p.Carry = kg(trip), int(math.Round(carry))
	p.Contingency, p.Alternate, p.Reserve = kg(cont), kg(alternate), kg(reserve)
	p.Additional, p.Extra, p.Discretionary, p.Tanker = kg(r.Additional), kg(extra), kg(r.Discretionary), kg(r.Tanker)
	p.AlternateMinutes = altMin
	for _, part := range []Part{
		{PartTaxi, p.Taxi, r.TaxiMinutes}, {PartTrip, p.Trip, tripMin}, {PartContingency, p.Contingency, contMin},
		{PartAlternate, p.Alternate, altMin}, {PartReserve, p.Reserve, reserveMin}, {PartAdditional, p.Additional, 0},
		{PartExtra, p.Extra, r.ExtraMinutes}, {PartDiscretionary, p.Discretionary, 0}, {PartTanker, p.Tanker, 0},
	} {
		if part.Kg > 0 || part.Name == PartTaxi || part.Name == PartTrip {
			p.Parts = append(p.Parts, part)
			p.Block += part.Kg
		}
	}
	p.TakeOff = p.Block - p.Taxi
	p.Landing = p.TakeOff - p.Trip
	p.Endurance = time.Duration(math.Floor(tripMin+float64(p.Landing)/perf.Cruise*60)) * time.Minute
	if perf.Hold > 0 {
		// With no alternate the flight holds at its destination on all
		// that it has over its final reserve.
		spare := p.Landing - p.Reserve
		if len(r.Alternates) > 0 {
			spare -= p.Alternate
		}
		p.HoldMinutes = float64(spare) / perf.Hold * 60
	}
	if w := r.Weights; w != nil {
		p.weigh(*w)
	}
	return p, nil
}

// weigh sets the weights of the plan against the limits.
func (p *Plan) weigh(w Weights) {
	p.ZeroFuelWeight = w.DryOperating + w.Payload
	p.TakeOffWeight = p.ZeroFuelWeight + p.TakeOff
	p.LandingWeight = p.TakeOffWeight - p.Trip
	const none = math.MaxInt32
	p.Underload, p.FuelRoom = none, none
	limit := func(name string, have, most int, payload, fuel bool) {
		if most <= 0 {
			return
		}
		if have > most {
			p.Over = append(p.Over, Excess{Limit: name, Kg: have - most})
		}
		if payload {
			p.Underload = min(p.Underload, most-have)
		}
		if fuel {
			p.FuelRoom = min(p.FuelRoom, most-have)
		}
	}
	limit(LimitZeroFuel, p.ZeroFuelWeight, w.MaxZeroFuel, true, false)
	limit(LimitTakeOff, p.TakeOffWeight, w.MaxTakeOff, true, true)
	limit(LimitLanding, p.LandingWeight, w.MaxLanding, true, true)
	limit(LimitFuel, p.Block, w.MaxFuel, false, true)
	if p.Underload == none {
		p.Underload = 0
	}
	if p.FuelRoom == none {
		p.FuelRoom = 0
	}
}

// File puts the plan in a flight plan message: the alternates of the
// release in field 16, and the endurance in item 19. EUROCONTROL's IFPS
// Users Manual (item 77) takes at most 2 alternates in field 16, so the
// message has the first 2. An endurance that the message has is replaced.
func (p *Plan) File(m *ats.Message) {
	m.Alternates = append([]string(nil), p.Alternates[:min(len(p.Alternates), 2)]...)
	e := ats.Endurance(p.Endurance)
	for i, it := range m.Supplementary {
		if it.Key == e.Key {
			m.Supplementary[i] = e
			return
		}
	}
	m.Supplementary = append([]ats.Item{e}, m.Supplementary...)
}

// Tankering is the money of fuel that a flight carries for a later leg.
type Tankering struct {
	// Kg is the fuel that the flight carries, and Burn the fuel that it
	// burns to carry it.
	Kg, Burn float64
	// Saving is the money that the carrier saves: the price of Kg at the
	// next airport, less the price of Kg and of Burn at this one. It is
	// negative when the fuel costs more to carry than it saves.
	Saving float64
	// BreakEven is the price at the next airport from which the fuel is
	// cheaper to carry, for a price of 1 at this airport.
	BreakEven float64
}

// Tanker works out the money of carrying kg of fuel for a later leg on a
// trip of the given minutes. carry is the fuel that 1 kilogram of landing
// weight costs for each hour (Performance.Carry). here and there are the
// prices of 1 kilogram at this airport and at the next one.
func Tanker(kg, minutes, carry, here, there float64) Tankering {
	burn := kg * carry * minutes / 60
	return Tankering{Kg: kg, Burn: burn, Saving: kg*there - (kg+burn)*here, BreakEven: 1 + carry*minutes/60}
}

// Forecast is the weather that the reports or the forecasts give for an
// aerodrome in a period.
type Forecast struct {
	From, To time.Time
	// Ceiling is the height of the ceiling above the aerodrome in feet,
	// and NoCeiling when the sky has none. Visibility is in metres.
	Ceiling    int
	Visibility int
}

// NoCeiling is the ceiling of a sky that has none.
const NoCeiling = math.MaxInt32

// Miles is a visibility in statute miles as metres.
func Miles(n float64) int { return int(n * 1609.344) }

// Destination is what the rules ask about a destination to say whether
// the flight needs an alternate. A height is in feet above the aerodrome,
// and a visibility is in metres.
type Destination struct {
	// ETA is the estimated time of arrival. Flight is the time of the
	// flight as scheduled.
	ETA    time.Time
	Flight time.Duration
	// Forecast is the reports and forecasts for the aerodrome.
	Forecast []Forecast
	// Circling says that a circling approach is required and authorized
	// for the aerodrome, and CirclingMDA is its lowest minimum descent
	// altitude as a height. Minimum is the lowest published minimum of an
	// instrument approach as a height, and MinimumVisibility the lowest
	// visibility minimum of the approach that the flight uses.
	Circling          bool
	CirclingMDA       int
	Minimum           int
	MinimumVisibility int
	// CirclingHeight is the circling height of the European rule.
	// Runways is the separate runways that are available and usable.
	CirclingHeight int
	Runways        int
	// Isolated says that the aerodrome is an isolated aerodrome.
	Isolated bool
}

// worst is the lowest ceiling and the lowest visibility that the
// forecasts give from 1 hour before the estimated time of arrival to 1
// hour after it. ok is false when the forecasts do not cover that time.
func (d Destination) worst() (ceiling, visibility int, ok bool) {
	from, to := d.ETA.Add(-time.Hour), d.ETA.Add(time.Hour)
	var in []Forecast
	for _, f := range d.Forecast {
		if f.To.After(from) && f.From.Before(to) {
			in = append(in, f)
		}
	}
	sort.Slice(in, func(i, j int) bool { return in[i].From.Before(in[j].From) })
	ceiling, visibility = NoCeiling, math.MaxInt32
	covered := from
	for _, f := range in {
		if f.From.After(covered) {
			return 0, 0, false
		}
		if f.To.After(covered) {
			covered = f.To
		}
		ceiling, visibility = min(ceiling, f.Ceiling), min(visibility, f.Visibility)
	}
	if covered.Before(to) {
		return 0, 0, false
	}
	return ceiling, visibility, true
}

// alternate619 is 14 CFR 121.619(a) for a domestic operation: no
// alternate is required when, for at least 1 hour before and 1 hour after
// the estimated time of arrival, the reports or forecasts give a ceiling
// of at least 2,000 feet above the airport and a visibility of at least 3
// miles.
func alternate619(d Destination) (bool, string) {
	ceiling, vis, ok := d.worst()
	switch {
	case !ok:
		return true, "no report or forecast covers 1 hour before and after the arrival"
	case ceiling < 2000:
		return true, fmt.Sprintf("ceiling %d ft is under 2,000 ft", ceiling)
	case vis < Miles(3):
		return true, fmt.Sprintf("visibility %d m is under 3 miles", vis)
	}
	return false, "ceiling and visibility are at or above 2,000 ft and 3 miles"
}

// alternate621 is 14 CFR 121.621(a)(1) for a flag operation: no alternate
// is required when the flight is scheduled for not more than 6 hours and,
// for at least 1 hour before and 1 hour after the estimated time of
// arrival, the ceiling is at least 1,500 feet above the lowest circling
// MDA where a circling approach is required and authorized, or else at
// least 1,500 feet above the lowest published instrument approach minimum
// or 2,000 feet above the airport, whichever is greater, and the
// visibility is at least 3 miles, or 2 miles more than the lowest
// applicable visibility minimum, whichever is greater.
func alternate621(d Destination) (bool, string) {
	if d.Flight > 6*time.Hour {
		return true, "the flight is scheduled for more than 6 hours"
	}
	ceiling, vis, ok := d.worst()
	if !ok {
		return true, "no report or forecast covers 1 hour before and after the arrival"
	}
	need := max(d.Minimum+1500, 2000)
	if d.Circling {
		need = d.CirclingMDA + 1500
	}
	if ceiling < need {
		return true, fmt.Sprintf("ceiling %d ft is under %d ft", ceiling, need)
	}
	if needVis := max(Miles(3), d.MinimumVisibility+Miles(2)); vis < needVis {
		return true, fmt.Sprintf("visibility %d m is under %d m", vis, needVis)
	}
	return false, "the flight is not more than 6 hours and the weather is above the limits of 121.621"
}

// alternate180 is point CAT.OP.MPA.180(b) of Regulation (EU) No 965/2012
// as it stood before the fuel schemes: no destination alternate is
// required for an isolated aerodrome, or when the flight is not more than
// 6 hours, 2 separate runways are available and usable, and from 1 hour
// before to 1 hour after the expected time of arrival the ceiling is at
// least 2,000 feet or the circling height and 500 feet, whichever is
// greater, and the ground visibility is at least 5 kilometres.
func alternate180(d Destination) (bool, string) {
	if d.Isolated {
		return false, "the destination is an isolated aerodrome"
	}
	if d.Flight > 6*time.Hour {
		return true, "the flight is more than 6 hours"
	}
	if d.Runways < 2 {
		return true, "the destination does not have 2 separate runways"
	}
	ceiling, vis, ok := d.worst()
	if !ok {
		return true, "no report or forecast covers 1 hour before and after the arrival"
	}
	if need := max(2000, d.CirclingHeight+500); ceiling < need {
		return true, fmt.Sprintf("ceiling %d ft is under %d ft", ceiling, need)
	}
	if vis < 5000 {
		return true, fmt.Sprintf("visibility %d m is under 5 km", vis)
	}
	return false, "the flight is not more than 6 hours, with 2 runways and the weather above 2,000 ft and 5 km"
}
