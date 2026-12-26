// Package mel is the deferred defects of a fleet under a minimum equipment
// list.
//
// An aircraft can fly with some items of its equipment inoperative. The
// operator's minimum equipment list (MEL) says which items, for how long,
// and under which conditions. A defect that the list lets the aircraft fly
// with is deferred: the operator records it, flies with the limits of the
// item, and repairs it inside the item's repair interval.
//
// An Item is 1 item of the operator's list: its number in the ATA
// numbering, its repair category, and the Limits that it puts on the
// aircraft while it is inoperative. The package has no list of its own.
// The operator supplies each item from its approved list, as data.
//
// A Deferral is 1 deferred defect of 1 aircraft. Defer makes one and
// works out the time at which its repair interval ends. A Log is the
// deferrals of a fleet. It answers the 2 questions of an operations
// system. CanFly says whether an aircraft can fly a leg: no open deferral
// is over its interval when the leg leaves, and no limit is against what
// the leg needs. DueBy says which deferrals come due, and when.
//
// # Standing
//
// The repair categories and their days are those of Policy Letter 25 of
// the FAA's master minimum equipment list: category B is 3 consecutive
// calendar days, category C is 10 and category D is 120, and none counts
// the day on which the defect was recorded. Category A has no interval of
// its own: the remarks of the item give it. An operator under Regulation
// (EU) No 965/2012 does not fly an aircraft after the interval unless the
// defect is repaired or the interval is extended (ORO.MLR.105).
// docs/protocols.md has the words of each rule with the page that it was
// read on, and what was not read.
//
// The limits of an item are the operator's. The package checks a limit
// that the operator gave against a need that the caller gave. It does not
// know why an item has a limit, and it works out no performance.
package mel

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Category is the repair interval category of an item.
type Category string

// The 4 categories.
const (
	A Category = "A"
	B Category = "B"
	C Category = "C"
	D Category = "D"
)

// Days is the calendar days of the repair interval of a category: 3 for B,
// 10 for C and 120 for D. The day on which the defect was recorded is not
// counted. Category A has no interval of its own, and Days is 0 for it.
func (c Category) Days() int {
	switch c {
	case B:
		return 3
	case C:
		return 10
	case D:
		return 120
	}
	return 0
}

// Interval is the repair interval of an item of category A, as the remarks
// of the item give it. An interval can have more than 1 part, and it ends
// when the first part ends.
type Interval struct {
	// Days is calendar days. The day on which the defect was recorded is
	// not counted.
	Days int `json:"days,omitempty"`
	// FlightDays is days on which the aircraft begins 1 flight or more. The
	// day on which the defect was recorded is not counted.
	FlightDays int `json:"flight_days,omitempty"`
	// Flights is flights, and FlightHours is hours in flight.
	Flights     int     `json:"flights,omitempty"`
	FlightHours float64 `json:"flight_hours,omitempty"`
}

func (iv Interval) zero() bool {
	return iv.Days == 0 && iv.FlightDays == 0 && iv.Flights == 0 && iv.FlightHours == 0
}

// Limits is what an inoperative item takes from the aircraft. The zero
// value takes nothing. The operator gives each limit from the remarks and
// the procedures of the item.
type Limits struct {
	// MinRVR is the lowest runway visual range in which the aircraft may
	// land, in metres. An aircraft with no automatic landing that may fly
	// a Category I approach and no lower has 550.
	MinRVR int `json:"min_rvr_m,omitempty"`
	// MaxDiversion is the longest time that the aircraft may be from an
	// adequate airport, in minutes. An aircraft that may not fly an
	// extended operation (ETOPS) has 60.
	MaxDiversion int `json:"max_diversion_min,omitempty"`
	// MaxFlight is the longest flight that the aircraft may fly, in
	// minutes from the take-off to the landing.
	MaxFlight int `json:"max_flight_min,omitempty"`
	// MaxLevel is the highest flight level that the aircraft may fly: 250
	// is 25,000 feet.
	MaxLevel int `json:"max_flight_level,omitempty"`
	// Without is the things that the aircraft cannot do, by the operator's
	// own names: "landing on a contaminated runway", "flight in known
	// icing". A leg that needs one of them is not flown (Leg.Needs).
	Without []string `json:"without,omitempty"`
}

// None says the limits take nothing from the aircraft.
func (l Limits) None() bool {
	return l.MinRVR == 0 && l.MaxDiversion == 0 && l.MaxFlight == 0 && l.MaxLevel == 0 && len(l.Without) == 0
}

// Merge is the limits of an aircraft that has the 2 sets of limits: of
// each number the one that takes more from the aircraft, and each name of
// the 2 lists.
func Merge(a, b Limits) Limits {
	least := func(x, y int) int {
		if x == 0 || (y != 0 && y < x) {
			return y
		}
		return x
	}
	out := Limits{MinRVR: max(a.MinRVR, b.MinRVR), MaxDiversion: least(a.MaxDiversion, b.MaxDiversion),
		MaxFlight: least(a.MaxFlight, b.MaxFlight), MaxLevel: least(a.MaxLevel, b.MaxLevel)}
	seen := map[string]bool{}
	for _, w := range append(append([]string(nil), a.Without...), b.Without...) {
		if k := strings.ToLower(strings.TrimSpace(w)); k != "" && !seen[k] {
			seen[k] = true
			out.Without = append(out.Without, w)
		}
	}
	return out
}

// Leg is what 1 flight needs of the aircraft that flies it. The caller
// gives what it knows. A field that is 0 or empty is a need that the leg
// does not have, or that the caller does not know, and no limit is against
// it.
type Leg struct {
	From, To string
	// Depart and Arrive are the times of the take-off and the landing as
	// they are planned.
	Depart, Arrive time.Time
	// RVR is the runway visual range that is forecast at the destination
	// for the landing, in metres.
	RVR int
	// Diversion is the time from the farthest point of the route to the
	// nearest adequate airport, in minutes at the speed with 1 engine
	// inoperative.
	Diversion int
	// Level is the lowest flight level at which the leg can be flown with
	// the fuel that it has.
	Level int
	// Needs is the things that the leg needs, by the operator's own names:
	// see Limits.Without.
	Needs []string
}

// Reason is 1 cause for which an aircraft cannot fly a leg.
type Reason struct {
	// Deferral is the deferral that stops the leg, and Item its item.
	Deferral string `json:"deferral,omitempty"`
	Item     string `json:"item,omitempty"`
	// Kind is the cause: KindInterval for a deferral that is over its
	// repair interval, and else the limit.
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// The kinds of a Reason.
const (
	KindInterval  = "interval"
	KindRVR       = "rvr"
	KindDiversion = "diversion"
	KindFlight    = "flight"
	KindLevel     = "level"
	KindWithout   = "without"
)

// Stops is the limits that are against what a leg needs: one Reason for
// each. It is empty when the aircraft can fly the leg with these limits.
func (l Limits) Stops(leg Leg) []Reason {
	var out []Reason
	if l.MinRVR > 0 && leg.RVR > 0 && leg.RVR < l.MinRVR {
		out = append(out, Reason{Kind: KindRVR, Text: fmt.Sprintf("the visual range at %s is %d m, and the aircraft may land in no less than %d m", place(leg.To), leg.RVR, l.MinRVR)})
	}
	if l.MaxDiversion > 0 && leg.Diversion > l.MaxDiversion {
		out = append(out, Reason{Kind: KindDiversion, Text: fmt.Sprintf("the route is %d minutes from an adequate airport, and the aircraft may be no more than %d", leg.Diversion, l.MaxDiversion)})
	}
	if flight := int(leg.Arrive.Sub(leg.Depart) / time.Minute); l.MaxFlight > 0 && !leg.Depart.IsZero() && flight > l.MaxFlight {
		out = append(out, Reason{Kind: KindFlight, Text: fmt.Sprintf("the flight is %d minutes, and the aircraft may fly no more than %d", flight, l.MaxFlight)})
	}
	if l.MaxLevel > 0 && leg.Level > l.MaxLevel {
		out = append(out, Reason{Kind: KindLevel, Text: fmt.Sprintf("the leg needs flight level %d, and the aircraft may fly no higher than %d", leg.Level, l.MaxLevel)})
	}
	for _, w := range l.Without {
		for _, n := range leg.Needs {
			if strings.EqualFold(strings.TrimSpace(w), strings.TrimSpace(n)) && strings.TrimSpace(w) != "" {
				out = append(out, Reason{Kind: KindWithout, Text: "the aircraft has no " + n + ", which the leg needs"})
			}
		}
	}
	return out
}

func place(code string) string {
	if code == "" {
		return "the destination"
	}
	return code
}

// Item is 1 item of an operator's minimum equipment list.
type Item struct {
	// Number is the item's number in the list. It begins with the chapter
	// of the ATA numbering: "49-11-01" is in chapter 49, airborne auxiliary
	// power.
	Number string `json:"number"`
	Title  string `json:"title,omitempty"`
	// Category is the repair category. Interval is the repair interval of
	// an item of category A, and is not set for another category.
	Category Category `json:"category"`
	Interval Interval `json:"interval,omitzero"`
	// Installed is the number of the item that the aircraft has, and
	// Required the number that must work for the aircraft to leave. Both
	// are 0 when the list does not give them.
	Installed int `json:"installed,omitempty"`
	Required  int `json:"required,omitempty"`
	// Maintenance says the item has a maintenance procedure, which the list
	// marks (M): a task that is done before the aircraft flies with the item
	// inoperative. Operations says it has an operational procedure, which
	// the list marks (O): a task of the crew or of the dispatcher on each
	// flight.
	Maintenance bool `json:"maintenance,omitempty"`
	Operations  bool `json:"operations,omitempty"`
	// Remarks is the remarks or exceptions of the item, as the list has
	// them.
	Remarks string `json:"remarks,omitempty"`
	// Limits is what the inoperative item takes from the aircraft.
	Limits Limits `json:"limits,omitzero"`
}

// Chapter is the chapter of the ATA numbering that the item is in: the
// digits before the first hyphen of its number. It is 0 for a number that
// does not begin with a chapter.
func (it Item) Chapter() int {
	head, _, _ := strings.Cut(strings.TrimSpace(it.Number), "-")
	n, err := strconv.Atoi(head)
	if err != nil || n > 99 {
		return 0
	}
	return n
}

// Check says whether the item can be deferred under: it has a number, a
// category, and an interval when its category is A and none when it is
// not.
func (it Item) Check() error {
	switch {
	case strings.TrimSpace(it.Number) == "":
		return errors.New("mel: the item has no number")
	case it.Installed > 0 && it.Required > it.Installed:
		return fmt.Errorf("mel: item %s needs %d and the aircraft has %d", it.Number, it.Required, it.Installed)
	case it.Category == A && it.Interval.zero():
		return fmt.Errorf("mel: item %s is of category A and has no repair interval", it.Number)
	case it.Category == A:
		return nil
	case it.Category.Days() == 0:
		return fmt.Errorf("mel: item %s has the category %q, which is none of A, B, C and D", it.Number, it.Category)
	case !it.Interval.zero():
		return fmt.Errorf("mel: item %s is of category %s, and only category A has a repair interval of its own", it.Number, it.Category)
	}
	return nil
}

// Deferral is 1 deferred defect of 1 aircraft.
type Deferral struct {
	// ID is the deferral's number in the log.
	ID       string `json:"id"`
	Aircraft string `json:"aircraft"`
	Item     Item   `json:"item"`
	// Found is when the defect was recorded in the technical log of the
	// aircraft, and Station where. The calendar days of the interval are
	// days of the zone of Found.
	Found   time.Time `json:"found"`
	Station string    `json:"station,omitempty"`
	// Due is the time at which the calendar days of the repair interval
	// end: the aircraft does not leave at that time or after it with the
	// defect open. It is the zero time for an interval of category A that
	// has no calendar days.
	Due time.Time `json:"due,omitzero"`
	// Extended says the interval was extended once (Extend).
	Extended bool `json:"extended,omitempty"`
	// Flights, Flown and FlightDays are what the aircraft has flown since
	// the defect was recorded: see Flew. LastDay is the last day on which
	// it began a flight, as the midnight that began that day.
	Flights    int           `json:"flights,omitempty"`
	Flown      time.Duration `json:"flown,omitempty"`
	FlightDays int           `json:"flight_days,omitempty"`
	LastDay    time.Time     `json:"last_day,omitzero"`
	// Closed is when the defect was repaired, and Action what was done. An
	// open deferral has the zero time.
	Closed time.Time `json:"closed,omitzero"`
	Action string    `json:"action,omitempty"`
}

// midnight is the midnight that begins the day of a time, in the zone of
// that time.
func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// DueAfter is the time at which an interval of calendar days ends for a
// defect that was recorded at found. The day of found is not counted: the
// interval begins at the midnight that ends that day, and ends days days
// later at midnight. A defect that was recorded at 10:00 on 26 January
// has, with 3 days, the 27th, the 28th and the 29th, and DueAfter is the
// midnight that ends the 29th.
func DueAfter(found time.Time, days int) time.Time {
	return midnight(found).AddDate(0, 0, 1+days)
}

// Defer makes the deferral of a defect of an aircraft under an item of the
// operator's list. found is when the defect was recorded in the technical
// log. The deferral has no ID: a Log gives it one.
func Defer(aircraft string, item Item, found time.Time) (Deferral, error) {
	if err := item.Check(); err != nil {
		return Deferral{}, err
	}
	if strings.TrimSpace(aircraft) == "" {
		return Deferral{}, errors.New("mel: the deferral names no aircraft")
	}
	if found.IsZero() {
		return Deferral{}, errors.New("mel: the deferral has no time at which the defect was recorded")
	}
	d := Deferral{Aircraft: aircraft, Item: item, Found: found}
	days := item.Category.Days()
	if item.Category == A {
		days = item.Interval.Days
	}
	if days > 0 {
		d.Due = DueAfter(found, days)
	}
	return d, nil
}

// Open says the defect is not repaired.
func (d Deferral) Open() bool { return d.Closed.IsZero() }

// Over says the deferral is over its repair interval for a flight that
// leaves at a time and lands at another: the aircraft does not fly it with
// the defect open. arrive may be the zero time when it is not known.
//
// The calendar days are over when the flight leaves at Due or after it. An
// interval in flights is over when the aircraft has flown them. An
// interval in flight hours is over when the hours of this flight take the
// aircraft past it. An interval in flight days is over when the flight
// leaves on a new day and the aircraft has had its days.
func (d Deferral) Over(depart, arrive time.Time) bool {
	if !d.Open() {
		return false
	}
	if !d.Due.IsZero() && !depart.Before(d.Due) {
		return true
	}
	// An item of another category than A has no interval of its own.
	iv := d.Item.Interval
	if iv.Flights > 0 && d.Flights >= iv.Flights {
		return true
	}
	if limit := time.Duration(iv.FlightHours * float64(time.Hour)); limit > 0 {
		// With the time of the landing the flight must end inside the
		// hours. With none, the aircraft must have some of them left.
		if arrive.After(depart) && d.Flown+arrive.Sub(depart) > limit {
			return true
		}
		if !arrive.After(depart) && d.Flown >= limit {
			return true
		}
	}
	if iv.FlightDays > 0 && d.FlightDays >= iv.FlightDays && d.newDay(depart) {
		return true
	}
	return false
}

// newDay says a flight that leaves at a time begins a flight day that the
// deferral has not counted. The day on which the defect was recorded is
// never counted.
func (d Deferral) newDay(depart time.Time) bool {
	day := midnight(depart.In(d.Found.Location()))
	return day.After(midnight(d.Found)) && !day.Equal(d.LastDay)
}

// Flew gives the deferral a flight that the aircraft made with the defect
// open, for an interval in flights, flight hours or flight days.
func (d *Deferral) Flew(depart, arrive time.Time) {
	if !d.Open() || depart.Before(d.Found) {
		return
	}
	d.Flights++
	if arrive.After(depart) {
		d.Flown += arrive.Sub(depart)
	}
	if d.newDay(depart) {
		d.FlightDays++
		d.LastDay = midnight(depart.In(d.Found.Location()))
	}
}

// DaysLeft is the whole calendar days after the day of a time on which the
// aircraft may still fly with the defect: with 0 the day of the time is
// the last, and below 0 the interval is over. ok is false for a deferral
// with no calendar days.
func (d Deferral) DaysLeft(at time.Time) (days int, ok bool) {
	if d.Due.IsZero() {
		return 0, false
	}
	// Due is the midnight that ends the last day. The days are counted by
	// the calendar of its zone, and an hour that a zone adds or drops does
	// not change them.
	return dayNumber(d.Due) - dayNumber(at.In(d.Due.Location())) - 1, true
}

// dayNumber numbers the calendar day of a time, in the zone of that time:
// 2 days that follow each other have numbers that differ by 1.
func dayNumber(t time.Time) int {
	y, m, d := t.Date()
	secs := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()
	n := secs / 86400
	if secs%86400 < 0 {
		n--
	}
	return int(n)
}

// Stops is the causes for which the aircraft cannot fly a leg with this
// deferral: the repair interval is over when the leg leaves, or a limit of
// the item is against what the leg needs. It is empty for a deferral that
// is closed.
func (d Deferral) Stops(leg Leg) []Reason {
	if !d.Open() {
		return nil
	}
	var out []Reason
	if d.Over(leg.Depart, leg.Arrive) {
		text := fmt.Sprintf("the repair interval of item %s is over", d.Item.Number)
		if !d.Due.IsZero() && !leg.Depart.Before(d.Due) {
			text = fmt.Sprintf("the repair interval of item %s ended at %s", d.Item.Number, d.Due.Format("15:04 on 2 January 2006"))
		}
		out = append(out, Reason{Kind: KindInterval, Text: text})
	}
	out = append(out, d.Item.Limits.Stops(leg)...)
	for i := range out {
		out[i].Deferral, out[i].Item = d.ID, d.Item.Number
	}
	return out
}

// Stops is the causes for which an aircraft with some deferrals cannot fly
// a leg, in the order of the deferrals.
func Stops(open []Deferral, leg Leg) []Reason {
	var out []Reason
	for _, d := range open {
		out = append(out, d.Stops(leg)...)
	}
	return out
}

// Extend extends the calendar days of the repair interval once, by the
// days of the category. An operator does this under the procedure that its
// authority has approved, and tells the authority. It is refused for
// category A, for a deferral that is closed, and for one that was extended
// before.
func (d *Deferral) Extend() error {
	switch {
	case !d.Open():
		return fmt.Errorf("mel: deferral %s is closed", d.ID)
	case d.Extended:
		return fmt.Errorf("mel: deferral %s was extended once, and an interval is extended 1 time", d.ID)
	case d.Item.Category.Days() == 0 || d.Due.IsZero():
		return fmt.Errorf("mel: deferral %s is of category %s, which has no extension", d.ID, d.Item.Category)
	}
	d.Due = d.Due.AddDate(0, 0, d.Item.Category.Days())
	d.Extended = true
	return nil
}

// Log is the deferrals of a fleet. It is safe for use by more than 1
// goroutine. The zero value is an empty log.
type Log struct {
	mu   sync.Mutex
	seq  int
	list []Deferral
}

// ErrNoDeferral is the error for an ID that the log does not have.
var ErrNoDeferral = errors.New("mel: no such deferral")

// Defer records the deferral of a defect and gives it an ID. station is
// where the defect was recorded.
func (l *Log) Defer(aircraft string, item Item, found time.Time, station string) (Deferral, error) {
	d, err := Defer(aircraft, item, found)
	if err != nil {
		return Deferral{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	d.ID, d.Station = fmt.Sprintf("D%06d", l.seq), station
	l.list = append(l.list, d)
	return d, nil
}

// find is the place of a deferral in the list, with the lock held.
func (l *Log) find(id string) (int, error) {
	for i := range l.list {
		if l.list[i].ID == id {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%w: %s", ErrNoDeferral, id)
}

// Close records the repair of a defect: when it was done and what was
// done.
func (l *Log) Close(id string, at time.Time, action string) (Deferral, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.find(id)
	if err != nil {
		return Deferral{}, err
	}
	d := &l.list[i]
	switch {
	case !d.Open():
		return *d, fmt.Errorf("mel: deferral %s was closed at %s", id, d.Closed.Format(time.RFC3339))
	case at.Before(d.Found):
		return *d, fmt.Errorf("mel: deferral %s was recorded at %s, and is not closed before that", id, d.Found.Format(time.RFC3339))
	}
	d.Closed, d.Action = at, action
	return *d, nil
}

// Extend extends the repair interval of a deferral once: see
// Deferral.Extend.
func (l *Log) Extend(id string) (Deferral, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	i, err := l.find(id)
	if err != nil {
		return Deferral{}, err
	}
	if err := l.list[i].Extend(); err != nil {
		return l.list[i], err
	}
	return l.list[i], nil
}

// Flew gives each open deferral of an aircraft a flight that the aircraft
// made: see Deferral.Flew.
func (l *Log) Flew(aircraft string, depart, arrive time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.list {
		if l.list[i].Aircraft == aircraft {
			l.list[i].Flew(depart, arrive)
		}
	}
}

// byDue orders deferrals by the end of their calendar days, the soonest
// first. A deferral with no calendar days comes after those that have
// them, and 2 that end together are in the order of their IDs.
func byDue(list []Deferral) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		switch {
		case a.Due.IsZero() != b.Due.IsZero():
			return b.Due.IsZero()
		case !a.Due.Equal(b.Due):
			return a.Due.Before(b.Due)
		}
		return a.ID < b.ID
	})
}

// Open is the open deferrals of an aircraft, the one that is due first
// first. With no aircraft it is the open deferrals of the fleet.
func (l *Log) Open(aircraft string) []Deferral {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Deferral
	for _, d := range l.list {
		if d.Open() && (aircraft == "" || d.Aircraft == aircraft) {
			out = append(out, d)
		}
	}
	byDue(out)
	return out
}

// DueBy is the open deferrals of the fleet whose calendar days end at a
// time or before it, the one that is due first first: the work that must
// be done by then.
func (l *Log) DueBy(by time.Time) []Deferral {
	var out []Deferral
	for _, d := range l.Open("") {
		if !d.Due.IsZero() && !d.Due.After(by) {
			out = append(out, d)
		}
	}
	return out
}

// Limits is the limits of an aircraft with its open deferrals: see Merge.
func (l *Log) Limits(aircraft string) Limits {
	var out Limits
	for _, d := range l.Open(aircraft) {
		out = Merge(out, d.Item.Limits)
	}
	return out
}

// CanFly says whether an aircraft can fly a leg with its open deferrals.
// When it cannot, the reasons say why: one for each deferral that is over
// its repair interval when the leg leaves, and one for each limit that is
// against what the leg needs.
func (l *Log) CanFly(aircraft string, leg Leg) (bool, []Reason) {
	why := Stops(l.Open(aircraft), leg)
	return len(why) == 0, why
}

// Deferrals is each deferral of the log, open and closed, in the order in
// which they were recorded. It is for an operator that keeps the log in a
// store of its own: Load puts the list back.
func (l *Log) Deferrals() []Deferral {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Deferral(nil), l.list...)
}

// Load puts a list of deferrals in the log, in place of what it has. The
// next deferral has the number after the highest that the list has.
func (l *Log) Load(list []Deferral) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list, l.seq = append([]Deferral(nil), list...), 0
	for _, d := range list {
		if n, err := strconv.Atoi(strings.TrimPrefix(d.ID, "D")); err == nil && n > l.seq {
			l.seq = n
		}
	}
}

// Forget takes out of the log each deferral that was closed before a time.
// It returns the count.
func (l *Log) Forget(before time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.list[:0]
	n := 0
	for _, d := range l.list {
		if !d.Open() && d.Closed.Before(before) {
			n++
			continue
		}
		kept = append(kept, d)
	}
	l.list = kept
	return n
}
