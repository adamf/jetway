// Package recovery solves a carrier's disrupted day: it takes the state
// that an operations control centre has and gives a plan for the rest of
// the day, for the aircraft, the crews and the passengers together.
//
// The state is a Problem: the flights with their times, the aircraft with
// where each is and what it may not fly, the crews with their duties so
// far, the passengers as parties with their whole trips, the airports
// with what each cannot take, and the costs. The plan is made of the
// moves that an airline has: delay a flight, cancel it, give 2 aircraft
// each other's legs, fly an aircraft empty, use a spare, give legs to
// another crew, call a reserve, position a crew on a flight, and carry
// each party on the flights that are left.
//
// # What it optimises
//
// The sum of the costs of the day, in the unit of Costs: the minutes of
// delay of each flight, each cancelled flight, each passenger by the
// minutes and the hours that the trip ends late, each missed connection,
// each passenger who is moved, each passenger with no seat today and the
// fare that the carrier then loses, each ferry, each reserve crew, each
// positioned crew, each spare, each swap, and each aircraft and each crew
// that ends the day out of place. Bill has 1 line for each.
//
// # The algorithm
//
// The solver is a local search with a look-ahead of 2 moves over an exact
// simulation of the day. It has 3 parts.
//
//  1. A plan is a set of decisions: the aircraft and the crew of each
//     flight, the flights that are cancelled, the minutes that a flight is
//     held, the ferries and the rides of the crews. The simulation flies
//     the flights in the order of their scheduled times. A flight leaves
//     when its aircraft and its crew are at its airport and ready, when
//     the airports take it, and when the crew may fly it. A flight whose
//     aircraft or crew is at another airport does not fly, and the
//     aircraft stays where it is. The parties then take their flights. A
//     party whose flight does not fly, or that misses a connection, or
//     that a smaller cabin leaves, is carried on the earliest flights to
//     its destination that have seats, the party with the highest fare by
//     passenger first.
//  2. The descent. The search starts from the day with no move. It lists
//     the flights in trouble: those that do not fly, those that are late,
//     and those where a trip breaks. For each it builds the moves of an
//     operations desk and has the cost of the day after each move from the
//     simulation. It makes the move that lowers the cost most, and goes
//     on until no move lowers the cost.
//  3. The look-ahead. A plan that needs 2 moves, of which the first alone
//     makes the day worse, is not found by the descent. For each flight in
//     trouble the search makes each move that does not lower the cost,
//     descends among the flights that the move touched, and keeps the
//     result when the day then costs less than the best plan.
//
// A limit of time stops the search, and the plan is then the best that was
// found. The search draws no random number: 1 problem has 1 plan.
//
// # What it does not consider
//
//   - Times are whole minutes of 1 day. The plan is of the day: a flight
//     that cannot land before Problem.End does not fly.
//   - An aircraft and a crew fly their flights in the order of the
//     scheduled times of the flights.
//   - A party is not divided. A party that loses a leg flies the legs
//     before it and is carried on from that airport, on 1 or 2 flights of
//     the carrier. No other carrier's flight is in the problem.
//   - A ferry has pilots of its own, in its cost. The problem says when
//     those pilots are with an aircraft where it stands, or that none can
//     come (Aircraft.FerryFrom), and the flight of the problem that they
//     ride to it (Aircraft.FerryRide). After the aircraft has flown a flight,
//     the solver has pilots for a ferry at each airport. A crew rides a
//     flight of the carrier and takes no seat from a passenger.
//   - A rate of an airport gives the hours' places to the flights in the
//     order of their scheduled times.
//   - The times of the flights have no uncertainty, and the day after is
//     in the plan only as the cost of an aircraft or a crew that ends the
//     day out of place.
//
// # How far from the best plan it can be
//
// The search proves nothing about its plan. 2 measures stand in for a
// proof. The tests of the package find the best plan of small days by
// trying every plan, and hold the search against it: docs/protocols.md
// has the figures. For each problem the solver gives a bound, the cost
// that the airports alone force on the day with every aircraft and every
// crew where it is needed. No plan costs less than the bound, so the
// plan is at most Plan.Cost.Total() less Plan.Bound from the best plan.
// The bound has no aircraft, no crew and no seat in it, and the distance
// to it is large on a day that has few aircraft.
package recovery

import (
	"sort"
	"time"

	jc "github.com/adamf/jetway/pkg/crew"
)

// Window is the minutes from From to To of the day. From is in the
// window and To is not.
type Window struct{ From, To int }

func (w Window) has(t int32) bool { return int(t) >= w.From && int(t) < w.To }

// Rate is the flights that an airport takes in each hour of a window: a
// rate of arrivals of flow management, or of departures.
type Rate struct {
	From, To int
	PerHour  int
}

// Airport is what an airport cannot take today.
type Airport struct {
	// Closed are the windows in which no flight leaves and none lands.
	Closed []Window
	// NoLanding and NoTakeoff are the windows of a night rule.
	NoLanding, NoTakeoff []Window
	// Arrivals and Departures are the rates in force.
	Arrivals, Departures []Rate
	// Connect is the least minutes that a passenger needs between 2
	// flights here. 0 is Problem.Connect.
	Connect int
}

// Flight is 1 flight of the carrier that has not landed.
type Flight struct {
	ID       string
	From, To string
	// Dep and Arr are the scheduled times, in minutes of the day.
	Dep, Arr int
	// Earliest is the earliest minute at which the flight can leave, when
	// that is later than Dep: a slot of flow management, or a delay that
	// the day has for it already.
	Earliest int
	// Held is the minute to which the day holds the flight already, when
	// that is later than Dep: a hold of a plan that was carried out. The
	// plan begins with that hold. It flies the flight at the place of that
	// minute among the others, and it can take the hold back. 0 is no
	// hold. A flight that has left has none.
	Held int
	// Aircraft and Crew are the tail and the crew that the day has for the
	// flight. Type is the type of aircraft that the flight was sold on,
	// and "" is the type of Aircraft.
	Aircraft, Crew string
	Type           string
	// Left says the flight has left. The plan does not change it. It left
	// at Earliest, or at Dep when Earliest is 0.
	Left bool
	// Turn is the least minutes that the flight's aircraft is on the
	// ground before it. 0 is Problem.Turn.
	Turn int
	// DelayMinute and Cancel are the flight's own costs in place of
	// Costs.DelayMinute and Costs.Cancel, when they are not 0.
	DelayMinute, Cancel int64
}

// Aircraft is 1 aircraft of the carrier.
type Aircraft struct {
	Tail, Type string
	// Cabins is the seats of each cabin, the first cabin first.
	Cabins []int
	// At is the airport where the aircraft is before the first of its
	// flights in the problem, and Free the minute from which it can leave.
	At   string
	Free int
	// FerryFrom is the first minute at which the aircraft can leave At as
	// a ferry, because its pilots are with it then: a crew that is at the
	// aircraft, reserve pilots after their callout, or pilots who ride a
	// flight to At. 0 is Problem.Now and Problem.FerryNotice. A value under
	// 0 says no pilots can come to the aircraft at At: it flies no ferry
	// from there, before a flight and at the end of the day. A ferry from
	// At leaves at FerryFrom or later, and not before Problem.Now.
	//
	// The field is of the aircraft where it stands. When the aircraft has
	// flown a flight of the problem, the field holds no more: a ferry then
	// leaves after Problem.Turn and Problem.FerryNotice, at each airport.
	// The solver does not know the pilots of an aircraft after a flight.
	// A crew of Crews is of its flights and not of an aircraft, and it
	// goes on with its duty on another aircraft.
	FerryFrom int
	// FerryRide is the ID of the flight of the problem that brings the
	// pilots of a ferry to At, and "" when they ride no flight of the
	// problem. A ferry from At then leaves Problem.Sit minutes after that
	// flight lands in the plan, or later, and no earlier than FerryFrom
	// gives. It does not fly when that flight does not fly, or when that
	// flight is not flown before the flight that the ferry is for. The
	// plan can cancel the flight, hold it, or give it to the aircraft that
	// waits for the pilots: a minute alone cannot say that. A name that is
	// no flight of the problem says no pilots come.
	FerryRide string
	// Must is the airport where the aircraft must be when the day ends: a
	// maintenance station for a check that is due, or the airport where
	// its line begins tomorrow. An aircraft that ends at another airport
	// costs MustCost, or Costs.AircraftOut when MustCost is 0.
	Must     string
	MustCost int64
	// Until is the minute after which the aircraft may not be in the air:
	// the limit of a defect or of a check. 0 is no limit.
	Until int
	// Bars says why the aircraft may not fly a flight, and "" when it
	// may: a defect that limits the route, the airport or the time.
	Bars func(f Flight) string
	// Spare says the aircraft has no flights of its own today. The use of
	// it costs Costs.Spare.
	Spare bool
}

// Leg is 1 leg of a crew's duty, at the times of the plan. Ride says the
// crew does not fly it: the crew rides the flight to another airport.
type Leg struct {
	Flight   string
	Dep, Arr int
	Ride     bool
}

// Crew is 1 crew of the carrier: the pilots and the cabin crew who fly
// together today.
type Crew struct {
	ID string
	// At is the airport where the crew is before the first of its flights
	// in the problem, and Free the minute from which it can leave.
	At   string
	Free int
	// Must is the airport where the crew must be when the day ends. A
	// crew that ends at another airport costs Costs.CrewOut.
	Must string
	// Types is the types of aircraft that the crew may fly. With none,
	// the crew may fly each type.
	Types []string
	// Report is the minute at which the duty began, and Flown the legs
	// that the crew has flown in it. A crew with no leg flown begins its
	// duty Problem.ReportLead minutes before its first leg.
	Report int
	Flown  []Leg
	// Reserve says the crew is on call and has no flights of its own.
	// The use of it costs Costs.Reserve. Free is then the minute from
	// which it can be at an aircraft at At.
	Reserve bool
}

// Legal says whether a crew may fly a duty: the legs that it has flown
// and the legs that the plan gives it, in order, at the plan's times. A
// caller gives the rules of its own regulator. Limits and Rules make a
// Legal from numbers and from the tables of pkg/crew.
type Legal func(c *Crew, report int, legs []Leg) bool

// Party is passengers who travel together on 1 booking today.
type Party struct {
	ID    string
	Count int
	// Fare is what the party paid for the legs of today, in the unit of
	// Costs.
	Fare int64
	// Cabin is the cabin of the booking: 0 is the first cabin of an
	// aircraft. On an aircraft with fewer cabins the party has a seat in
	// the last one.
	Cabin int
	// Legs is the flights of the trip that have not landed, in order.
	Legs []string
}

// Step is a cost that begins at a number of minutes: a passenger who
// arrives Minutes late or more costs Cost.
type Step struct {
	Minutes int
	Cost    int64
}

// Costs is what each thing costs the carrier, in 1 unit of money. A cost
// of 0 says the carrier does not count the thing.
type Costs struct {
	// DelayMinute is a minute of a flight's delay at its gate of
	// departure, past Grace minutes. Cancel is a cancelled flight, with
	// no passenger counted: the passengers are counted below.
	DelayMinute int64
	Grace       int
	Cancel      int64
	// PaxMinute is a minute by which 1 passenger ends the trip late. Late
	// is the costs by hours: a passenger pays the cost of the last step
	// that the lateness reaches.
	PaxMinute int64
	Late      []Step
	// Misconnect is a passenger who misses a connection. Moved is a
	// passenger whom the carrier moves from a flight that does not fly or
	// has no seat. NoSeat is a passenger who does not end the trip today,
	// and FareLost the share of the party's fare that the carrier then
	// loses, from 0 to 1.
	Misconnect, Moved, NoSeat int64
	FareLost                  float64
	// Ferry is a ferry flight and FerryMinute each minute of it. Spare is
	// the use of a spare aircraft and Swap a change of aircraft for 1
	// flight.
	Ferry, FerryMinute, Spare, Swap int64
	// Reserve is a reserve crew that is called, Position a crew that
	// rides a flight, and CrewSwap a change of crew for 1 flight.
	Reserve, Position, CrewSwap int64
	// AircraftOut and CrewOut are an aircraft and a crew that end the day
	// at another airport than they must.
	AircraftOut, CrewOut int64
}

// Weigh gives the costs with 3 weights: pax on what the passengers have,
// ops on what the day's flying costs the carrier, and morning on what the
// day leaves for the next one.
func (c Costs) Weigh(pax, ops, morning float64) Costs {
	w := func(v int64, by float64) int64 { return int64(float64(v)*by + 0.5) }
	out := c
	out.PaxMinute, out.Misconnect, out.Moved, out.NoSeat = w(c.PaxMinute, pax), w(c.Misconnect, pax), w(c.Moved, pax), w(c.NoSeat, pax)
	out.Late = make([]Step, len(c.Late))
	for i, s := range c.Late {
		out.Late[i] = Step{s.Minutes, w(s.Cost, pax)}
	}
	out.FareLost = c.FareLost * pax
	out.DelayMinute, out.Cancel = w(c.DelayMinute, ops), w(c.Cancel, ops)
	out.Ferry, out.FerryMinute, out.Spare, out.Swap = w(c.Ferry, ops), w(c.FerryMinute, ops), w(c.Spare, ops), w(c.Swap, ops)
	out.Reserve, out.Position, out.CrewSwap = w(c.Reserve, ops), w(c.Position, ops), w(c.CrewSwap, ops)
	out.AircraftOut, out.CrewOut = w(c.AircraftOut, morning), w(c.CrewOut, morning)
	return out
}

// Problem is the state of 1 carrier's day.
type Problem struct {
	// Now is the present minute: nothing in the plan happens before it.
	// End is the last minute of the day at which a flight may land.
	Now, End int
	Flights  []Flight
	Aircraft []Aircraft
	// Crews is the crews. With none, the plan has no crews in it: each
	// flight has a crew. FixedCrews says each crew keeps its flights: the
	// plan gives no flight to another crew, calls no reserve and
	// positions no crew. A flight still waits for its crew, and does not
	// fly when its crew is at another airport or may not fly it. It is
	// for a carrier whose desk has no means to move a crew.
	Crews      []Crew
	FixedCrews bool
	Parties    []Party
	// Airports is what each airport cannot take, by its code.
	Airports map[string]Airport
	Costs    Costs
	// Block is the minutes that a ferry takes between 2 airports, and 0
	// when no ferry can fly between them. With nil, the plan has no ferry.
	Block func(from, to string) int
	// Legal says whether a crew may fly a duty. With nil, a crew may fly
	// each duty.
	Legal Legal
	// Substitute says an aircraft of a type may fly a flight that was
	// sold on another type. With nil, a flight has an aircraft of its own
	// type only.
	Substitute func(aircraft, sold string) bool
	// Turn is the least minutes of an aircraft on the ground, Sit of a
	// crew between 2 flights, and Connect of a passenger between 2
	// flights. ReportLead is the minutes before its first leg at which a
	// crew begins its duty. FerryNotice is the minutes from Now before a
	// ferry can leave, where Aircraft.FerryFrom gives no minute of its
	// own. MaxHold is the most minutes that the plan holds a
	// flight for passengers who connect.
	Turn, Sit, Connect, ReportLead, FerryNotice, MaxHold int
}

// Options is how long the solver may work.
type Options struct {
	// Limit is the time after which the solver gives the best plan that
	// it has. 0 is no limit.
	Limit time.Duration
	// NoLookAhead stops the search after the descent.
	NoLookAhead bool
	// MaxLookAhead is the most moves that the look-ahead tries. 0 is no
	// limit but Limit.
	MaxLookAhead int
}

// Bill is the cost of a day, line by line.
type Bill struct {
	Delay, Cancel                                          int64
	PaxDelay, PaxLate, Misconnect, Moved, NoSeat, FareLost int64
	Ferry, Spare, Swap                                     int64
	Reserve, Position, CrewSwap                            int64
	AircraftOut, CrewOut                                   int64
}

// Total is the sum of the lines.
func (b Bill) Total() int64 {
	return b.Delay + b.Cancel + b.Passengers() + b.Ferry + b.Spare + b.Swap + b.Reserve + b.Position + b.CrewSwap + b.AircraftOut + b.CrewOut
}

// Passengers is the lines that the passengers have.
func (b Bill) Passengers() int64 {
	return b.PaxDelay + b.PaxLate + b.Misconnect + b.Moved + b.NoSeat + b.FareLost
}

// Morning is the lines that the day leaves for the next one.
func (b Bill) Morning() int64 { return b.AircraftOut + b.CrewOut }

// Lines is the lines that are not 0, by name, in the order of Bill.
func (b Bill) Lines() []Line {
	all := []Line{{"delay", b.Delay}, {"cancelled flights", b.Cancel}, {"passenger delay", b.PaxDelay}, {"passengers late by hours", b.PaxLate},
		{"missed connections", b.Misconnect}, {"passengers moved", b.Moved}, {"passengers with no seat", b.NoSeat}, {"fares lost", b.FareLost},
		{"ferries", b.Ferry}, {"spares", b.Spare}, {"swaps", b.Swap}, {"reserves", b.Reserve}, {"positioned crews", b.Position},
		{"crew changes", b.CrewSwap}, {"aircraft out of place", b.AircraftOut}, {"crews out of place", b.CrewOut}}
	var out []Line
	for _, l := range all {
		if l.Cost != 0 {
			out = append(out, l)
		}
	}
	return out
}

// Line is 1 line of a bill.
type Line struct {
	Name string
	Cost int64
}

func (b *Bill) add(o Bill) {
	b.Delay += o.Delay
	b.Cancel += o.Cancel
	b.PaxDelay += o.PaxDelay
	b.PaxLate += o.PaxLate
	b.Misconnect += o.Misconnect
	b.Moved += o.Moved
	b.NoSeat += o.NoSeat
	b.FareLost += o.FareLost
	b.Ferry += o.Ferry
	b.Spare += o.Spare
	b.Swap += o.Swap
	b.Reserve += o.Reserve
	b.Position += o.Position
	b.CrewSwap += o.CrewSwap
	b.AircraftOut += o.AircraftOut
	b.CrewOut += o.CrewOut
}

// Counts is a day in numbers.
type Counts struct {
	// Cancelled is the flights that do not fly, Late those that leave
	// more than Costs.Grace minutes late, and DelayMin the minutes of
	// delay of the flights that fly.
	Cancelled, Late, DelayMin int
	// NoSeat is the passengers who do not end their trip today, Missed
	// those who miss a connection, Moved those whom the carrier carries
	// on other flights than they had, and PaxDelayMin the minutes by
	// which the passengers who arrive are late.
	NoSeat, Missed, Moved, PaxDelayMin int
	// Passengers is the passengers of the parties that the day has, and
	// Kept those who fly the flights that they had. Each passenger is
	// kept, moved or has no seat: Passengers is the sum of Kept, Moved and
	// NoSeat. A passenger who misses a connection is in Missed, and also
	// in Moved or in NoSeat.
	Passengers, Kept int
	// Ferries, Spares, Reserves and Rides are the ferry flights, the
	// spare aircraft and the reserve crews that are used, and the crews
	// that ride a flight. AircraftOut and CrewOut are those that end the
	// day out of place.
	Ferries, Spares, Reserves, Rides, AircraftOut, CrewOut int
}

// The kinds of a move.
const (
	MoveDelay    = "delay"
	MoveCancel   = "cancel"
	MoveSwap     = "swap"
	MoveFerry    = "ferry"
	MoveSpare    = "spare"
	MoveCrew     = "crew"
	MoveReserve  = "reserve"
	MovePosition = "position"
	MoveRebook   = "rebook"
)

// Move is 1 thing that the plan does to the day.
type Move struct {
	Kind string
	// Flight is the flight of the move. Aircraft and Was are the aircraft
	// that flies it and the one that the day had. Crew and WasCrew are
	// the same for a crew. Minutes is the minutes of a delay or of a
	// ferry. From and To are the airports of a ferry. On is the flight
	// that a positioned crew rides.
	Flight        string
	Aircraft, Was string
	Crew, WasCrew string
	Minutes       int
	From, To      string
	On            string
	// Forced says the plan did not choose the move: the day forces it,
	// and Why says how. A flight whose aircraft is at another airport is
	// cancelled so.
	Forced bool
	// Cost is what the move costs in the plan's bill: for a cancelled or
	// a late flight, with the costs of its passengers. Saves is the
	// amount by which the day's cost fell when the search made the step
	// that has this move. Why says in words what the step changed.
	Cost  int64
	Saves int64
	Why   string
	// Passengers is the passengers on the flight, and Connecting those of
	// them who have another flight in their trip today.
	Passengers, Connecting int
}

// FlightPlan is 1 flight in the plan.
type FlightPlan struct {
	ID        string
	Cancelled bool
	// Dep and Arr are the times of the plan, and Delay the minutes after
	// the scheduled departure.
	Dep, Arr, Delay int
	Aircraft, Crew  string
	// Held is the minute before which the plan does not let the flight
	// leave, and 0 when the plan does not hold it. The simulation flies a
	// flight that is held past its scheduled time at the place of that
	// minute among the flights, and not at the place of its scheduled
	// time: its aircraft and its crew can fly other flights before it. A
	// caller that carries the plan out works the flight at that place too.
	Held int
	// Why says why a flight does not fly.
	Why string
}

// PartyPlan is a party whose trip the plan changes.
type PartyPlan struct {
	ID    string
	Count int
	// Legs is the flights that the party is on in the plan. Arrives is
	// the minute at which it ends its trip, and -1 when it has no seat
	// today. Late is the minutes after its scheduled arrival.
	Legs          []string
	Arrives, Late int
	// Missed says it misses a connection, and At is the flight that it
	// lost.
	Missed bool
	At     string
	Cost   int64
}

// Plan is what the solver gives.
type Plan struct {
	Flights []FlightPlan
	Moves   []Move
	// Parties is the parties whose trips change or cost something.
	Parties []PartyPlan
	// Out is the parties of the problem that the day does not have, and
	// OutPassengers their passengers: a party with no flight in the
	// problem, or with no passenger. No cost and no count of the plan has
	// them. The passengers of the problem are Count.Passengers and
	// OutPassengers.
	Out, OutPassengers int
	// Cost and Count are the day under the plan. Before and BeforeCount
	// are the day with no move: each flight waits for its aircraft and
	// its crew, and does not fly when they do not come.
	Cost, Before       Bill
	Count, BeforeCount Counts
	// Bound is a cost that no plan can be under. See the package comment.
	Bound int64
	// Elapsed is the time that the solver took. Stopped says the limit of
	// time ended the search. Steps is the steps that the search kept, and
	// Evaluations the plans whose cost it worked out.
	Elapsed     time.Duration
	Stopped     bool
	Steps       int
	Evaluations int
}

// Solve gives a plan for the rest of the day.
func Solve(p Problem, o Options) *Plan {
	started := time.Now()
	m := build(&p)
	s := newSearch(m, o, started)
	s.run()
	plan := s.plan()
	plan.Elapsed = time.Since(started)
	return plan
}

// Evaluate gives the day with no move: the plan that Solve starts from.
// It is the cost of the problem as it stands.
func Evaluate(p Problem) *Plan {
	started := time.Now()
	m := build(&p)
	s := newSearch(m, Options{}, started)
	plan := s.plan()
	plan.Elapsed = time.Since(started)
	return plan
}

// Limits is the limits of a duty in numbers, for a Legal that needs no
// table: the most minutes from the report to the end of the last leg,
// the most minutes of flying, and the most legs flown. A limit of 0 is no
// limit.
type Limits struct{ Duty, Block, Legs int }

// Legal is the limits as a Legal.
func (l Limits) Legal() Legal {
	return func(_ *Crew, report int, legs []Leg) bool {
		block, flown, end := 0, 0, report
		for _, g := range legs {
			if g.Arr > end {
				end = g.Arr
			}
			if !g.Ride {
				block += g.Arr - g.Dep
				flown++
			}
		}
		return (l.Duty == 0 || end-report <= l.Duty) && (l.Block == 0 || block <= l.Block) && (l.Legs == 0 || flown <= l.Legs)
	}
}

// Rules is the tables of a regime of pkg/crew as a Legal. day is the
// date of minute 0, in the time that the tables read: the acclimated
// local time of the crews. release is the time after the last landing at
// which the duty ends. With extend, a duty may use the extension that the
// rules give for circumstances that were not foreseen. A flight that the
// crew rides before it flies is in the duty and is no flight segment, as
// 14 CFR 117.3 has a deadhead before a flight segment.
func Rules(r jc.Rules, day time.Time, release time.Duration, extend bool) Legal {
	at := func(min int) time.Time { return day.Add(time.Duration(min) * time.Minute) }
	return func(_ *Crew, report int, legs []Leg) bool {
		d := jc.Duty{Rules: r, Report: at(report), Release: release}
		for _, g := range legs {
			if !g.Ride {
				d.Legs = append(d.Legs, jc.Leg{Flight: g.Flight, Depart: at(g.Dep), Arrive: at(g.Arr)})
			}
		}
		v := d.Check()
		return v.Legal && (extend || !v.Extended)
	}
}

func sortedKeys(m map[string]Airport) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
