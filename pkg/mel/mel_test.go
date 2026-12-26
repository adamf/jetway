package mel

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("no zone %s on this machine: %v", name, err)
	}
	return loc
}

var (
	apu      = Item{Number: "49-11-01", Title: "Auxiliary power unit", Category: C, Installed: 1, Limits: Limits{MaxDiversion: 60}}
	autoland = Item{Number: "22-11-02", Title: "Automatic landing system", Category: C, Limits: Limits{MinRVR: 550}}
	light    = Item{Number: "33-21-05", Title: "Reading light", Category: D}
	pack     = Item{Number: "21-52-01", Title: "Air conditioning pack", Category: B, Installed: 2, Required: 1, Limits: Limits{MaxLevel: 250}}
)

func TestTheDaysOfEachCategory(t *testing.T) {
	for cat, want := range map[Category]int{A: 0, B: 3, C: 10, D: 120, "E": 0, "": 0} {
		if got := cat.Days(); got != want {
			t.Errorf("category %q has %d days, want %d", cat, got, want)
		}
	}
}

// The master minimum equipment list of the FAA gives the example of a
// defect that was recorded at 10 a.m. on 26 January. The 3 days of category
// B begin at midnight the 26th and end at midnight the 29th. The 10 days
// of category C end at midnight the 5th of February.
func TestTheIntervalEndsAtTheMidnightOfTheRegulatorsExample(t *testing.T) {
	found := at(t, "2027-01-26 10:00")
	for _, c := range []struct {
		cat  Category
		want string
	}{
		// The 27th, the 28th and the 29th.
		{B, "2027-01-30 00:00"},
		// The 27th to the 31st are 5 days, and the 1st to the 5th of February
		// are 5 more.
		{C, "2027-02-06 00:00"},
		// 5 days of January, 28 of February, 31 of March and 30 of April are
		// 94 days. 26 days of May make 120, and the 26th of May is the last.
		{D, "2027-05-27 00:00"},
	} {
		d, err := Defer("N101", Item{Number: "25-01", Category: c.cat}, found)
		if err != nil {
			t.Fatal(err)
		}
		if want := at(t, c.want); !d.Due.Equal(want) {
			t.Errorf("category %s recorded at %s is due %s, want %s", c.cat, found.Format("2 Jan 15:04"), d.Due.Format("2 Jan 2006 15:04"), want.Format("2 Jan 2006 15:04"))
		}
	}
	// 2028 has a 29th of February: the 120 days end 1 day sooner in May.
	d, _ := Defer("N101", light, at(t, "2028-01-26 10:00"))
	if want := at(t, "2028-05-26 00:00"); !d.Due.Equal(want) {
		t.Errorf("category D in a leap year is due %s, want %s", d.Due.Format("2 Jan 2006 15:04"), want.Format("2 Jan 2006 15:04"))
	}
}

func TestTheDayOfTheRecordIsNotCounted(t *testing.T) {
	// The first and the last minute of 1 day have the same interval.
	first, _ := Defer("N101", pack, at(t, "2027-01-26 00:00"))
	last, _ := Defer("N101", pack, at(t, "2027-01-26 23:59"))
	if !first.Due.Equal(last.Due) || !first.Due.Equal(at(t, "2027-01-30 00:00")) {
		t.Errorf("recorded at 00:00 it is due %s and at 23:59 %s, want both 30 January 00:00", first.Due, last.Due)
	}
	// 1 minute later is the next day, and the interval ends 1 day later.
	next, _ := Defer("N101", pack, at(t, "2027-01-27 00:00"))
	if want := at(t, "2027-01-31 00:00"); !next.Due.Equal(want) {
		t.Errorf("recorded at 00:00 on the 27th it is due %s, want %s", next.Due, want)
	}
}

func TestTheDaysAreOfTheZoneOfTheRecord(t *testing.T) {
	ny := zone(t, "America/New_York")
	// 22:00 on 26 January in New York is 03:00 on the 27th in UTC.
	local := time.Date(2027, 1, 26, 22, 0, 0, 0, ny)
	d, _ := Defer("N101", pack, local)
	if want := time.Date(2027, 1, 30, 0, 0, 0, 0, ny); !d.Due.Equal(want) {
		t.Errorf("recorded on the 26th in New York it is due %s, want %s", d.Due, want)
	}
	u, _ := Defer("N101", pack, local.UTC())
	if want := at(t, "2027-01-31 00:00"); !u.Due.Equal(want) {
		t.Errorf("the same moment in UTC is the 27th, and it is due %s, want %s", u.Due, want)
	}
	// The clocks of New York go forward on 14 March 2027. The 10 days of
	// category C from the 10th are the 11th to the 20th, and they have 239
	// hours.
	c, _ := Defer("N101", apu, time.Date(2027, 3, 10, 9, 0, 0, 0, ny))
	want := time.Date(2027, 3, 21, 0, 0, 0, 0, ny)
	if !c.Due.Equal(want) {
		t.Errorf("over the change of the clocks it is due %s, want %s", c.Due, want)
	}
	if h := c.Due.Sub(time.Date(2027, 3, 11, 0, 0, 0, 0, ny)); h != 239*time.Hour {
		t.Errorf("the 10 days have %v, want 239 hours", h)
	}
	if n, ok := c.DaysLeft(time.Date(2027, 3, 13, 12, 0, 0, 0, ny)); !ok || n != 7 {
		t.Errorf("on the 13th it has %d days left, want 7: the 14th to the 20th", n)
	}
	// 22:00 on the 13th in New York is the 14th in UTC, and it is the 13th
	// that counts.
	if n, ok := c.DaysLeft(time.Date(2027, 3, 13, 22, 0, 0, 0, ny).UTC()); !ok || n != 7 {
		t.Errorf("at 22:00 on the 13th, given in UTC, it has %d days left, want 7", n)
	}
}

func TestADeferralIsOverWhenTheFlightLeavesAtTheEndOrAfter(t *testing.T) {
	d, _ := Defer("N101", pack, at(t, "2027-01-26 10:00"))
	if d.Over(at(t, "2027-01-29 23:59"), time.Time{}) {
		t.Error("a flight that leaves in the last minute of the 29th is over the interval")
	}
	if !d.Over(at(t, "2027-01-30 00:00"), time.Time{}) {
		t.Error("a flight that leaves at midnight the 29th is not over the interval")
	}
	d.Closed = at(t, "2027-01-28 03:00")
	if d.Over(at(t, "2027-02-20 00:00"), time.Time{}) {
		t.Error("a deferral that is closed is over its interval")
	}
}

func TestTheDaysLeft(t *testing.T) {
	d, _ := Defer("N101", pack, at(t, "2027-01-26 10:00"))
	for day, want := range map[string]int{"2027-01-26 10:00": 3, "2027-01-27 00:00": 2, "2027-01-28 23:59": 1, "2027-01-29 12:00": 0, "2027-01-30 00:00": -1, "2027-02-01 08:00": -3} {
		if n, ok := d.DaysLeft(at(t, day)); !ok || n != want {
			t.Errorf("at %s it has %d days left, want %d", day, n, want)
		}
	}
	a, _ := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{Flights: 2}}, at(t, "2027-01-26 10:00"))
	if _, ok := a.DaysLeft(at(t, "2027-01-26 10:00")); ok {
		t.Error("an interval in flights has days left")
	}
}

func TestCategoryAHasTheIntervalOfItsItem(t *testing.T) {
	found := at(t, "2027-01-26 10:00")
	leg := func(dep string, minutes int) (time.Time, time.Time) {
		d := at(t, dep)
		return d, d.Add(time.Duration(minutes) * time.Minute)
	}
	t.Run("calendar days", func(t *testing.T) {
		d, err := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{Days: 1}}, found)
		if err != nil {
			t.Fatal(err)
		}
		if want := at(t, "2027-01-28 00:00"); !d.Due.Equal(want) {
			t.Errorf("1 day from the 26th is due %s, want %s", d.Due, want)
		}
	})
	t.Run("flights", func(t *testing.T) {
		d, _ := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{Flights: 2}}, found)
		if !d.Due.IsZero() {
			t.Errorf("an interval in flights has the time %s", d.Due)
		}
		// A flight before the record is not counted.
		d.Flew(leg("2027-01-26 08:00", 60))
		d.Flew(leg("2027-01-26 11:00", 60))
		if dep, arr := leg("2027-01-26 13:00", 60); d.Over(dep, arr) {
			t.Error("the second flight of 2 is over the interval")
		}
		d.Flew(leg("2027-01-26 13:00", 60))
		if dep, arr := leg("2027-01-26 15:00", 60); !d.Over(dep, arr) {
			t.Error("the third flight of 2 is not over the interval")
		}
	})
	t.Run("flight hours", func(t *testing.T) {
		d, _ := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{FlightHours: 10}}, found)
		d.Flew(leg("2027-01-26 11:00", 8*60))
		if dep, arr := leg("2027-01-27 08:00", 120); d.Over(dep, arr) {
			t.Error("8 hours and a flight of 2 are over 10 hours")
		}
		if dep, arr := leg("2027-01-27 08:00", 121); !d.Over(dep, arr) {
			t.Error("8 hours and a flight of 2 hours 1 minute are not over 10 hours")
		}
		// With no time of landing the aircraft must have hours left.
		if d.Over(at(t, "2027-01-27 08:00"), time.Time{}) {
			t.Error("8 of 10 hours are over")
		}
		d.Flew(leg("2027-01-27 08:00", 120))
		if !d.Over(at(t, "2027-01-27 12:00"), time.Time{}) {
			t.Error("10 of 10 hours are not over")
		}
	})
	t.Run("flight days", func(t *testing.T) {
		d, _ := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{FlightDays: 2}}, found)
		// The day of the record is not a flight day of the interval.
		d.Flew(leg("2027-01-26 12:00", 60))
		if d.FlightDays != 0 {
			t.Fatalf("a flight on the day of the record made %d flight days", d.FlightDays)
		}
		// The aircraft does not fly on the 27th. The 28th and the 30th are
		// its 2 days.
		d.Flew(leg("2027-01-28 07:00", 60))
		d.Flew(leg("2027-01-28 10:00", 60))
		d.Flew(leg("2027-01-30 07:00", 60))
		if d.FlightDays != 2 {
			t.Fatalf("flights on 2 days made %d flight days", d.FlightDays)
		}
		if dep, arr := leg("2027-01-30 20:00", 60); d.Over(dep, arr) {
			t.Error("a second flight on the second day is over the interval")
		}
		if dep, arr := leg("2027-01-31 07:00", 60); !d.Over(dep, arr) {
			t.Error("a flight on a third day is not over the interval")
		}
	})
}

func TestALimitAgainstTheNeedsOfALeg(t *testing.T) {
	dep := at(t, "2027-01-26 10:00")
	leg := func(change func(*Leg)) Leg {
		l := Leg{From: "ORD", To: "LHR", Depart: dep, Arrive: dep.Add(180 * time.Minute)}
		change(&l)
		return l
	}
	for _, c := range []struct {
		name   string
		limits Limits
		leg    Leg
		kind   string
	}{
		{"the range is at the limit", Limits{MinRVR: 550}, leg(func(l *Leg) { l.RVR = 550 }), ""},
		{"the range is under the limit", Limits{MinRVR: 550}, leg(func(l *Leg) { l.RVR = 549 }), KindRVR},
		{"the range is not known", Limits{MinRVR: 550}, leg(func(l *Leg) {}), ""},
		{"60 minutes from an airport", Limits{MaxDiversion: 60}, leg(func(l *Leg) { l.Diversion = 60 }), ""},
		{"61 minutes from an airport", Limits{MaxDiversion: 60}, leg(func(l *Leg) { l.Diversion = 61 }), KindDiversion},
		{"a flight of 180 minutes", Limits{MaxFlight: 180}, leg(func(l *Leg) {}), ""},
		{"a flight of 181 minutes", Limits{MaxFlight: 180}, leg(func(l *Leg) { l.Arrive = l.Arrive.Add(time.Minute) }), KindFlight},
		{"a flight with no times", Limits{MaxFlight: 180}, Leg{To: "LHR"}, ""},
		{"flight level 250", Limits{MaxLevel: 250}, leg(func(l *Leg) { l.Level = 250 }), ""},
		{"flight level 260", Limits{MaxLevel: 250}, leg(func(l *Leg) { l.Level = 260 }), KindLevel},
		{"a need that the aircraft has not", Limits{Without: []string{"Contaminated runway"}}, leg(func(l *Leg) { l.Needs = []string{"RVSM", "contaminated runway"} }), KindWithout},
		{"a need that the aircraft has", Limits{Without: []string{"contaminated runway"}}, leg(func(l *Leg) { l.Needs = []string{"RVSM"} }), ""},
		{"no limit", Limits{}, leg(func(l *Leg) { l.RVR, l.Diversion, l.Level, l.Needs = 75, 180, 410, []string{"RVSM"} }), ""},
	} {
		got := c.limits.Stops(c.leg)
		switch {
		case c.kind == "" && len(got) != 0:
			t.Errorf("%s: the leg is stopped: %+v", c.name, got)
		case c.kind != "" && (len(got) != 1 || got[0].Kind != c.kind || got[0].Text == ""):
			t.Errorf("%s: got %+v, want 1 reason of the kind %s", c.name, got, c.kind)
		}
	}
	if !(Limits{}).None() || (Limits{MaxLevel: 250}).None() || (Limits{Without: []string{"x"}}).None() {
		t.Error("None is wrong")
	}
}

func TestTheLimitsOf2ItemsTogether(t *testing.T) {
	got := Merge(Limits{MinRVR: 550, MaxDiversion: 120, MaxLevel: 250, Without: []string{"RVSM"}},
		Limits{MinRVR: 300, MaxDiversion: 60, MaxFlight: 240, Without: []string{"rvsm", "known icing"}})
	if got.MinRVR != 550 || got.MaxDiversion != 60 || got.MaxFlight != 240 || got.MaxLevel != 250 {
		t.Errorf("got %+v, want the range 550, 60 minutes, 240 minutes and level 250", got)
	}
	if strings.Join(got.Without, "|") != "RVSM|known icing" {
		t.Errorf("without %q, want each name 1 time", got.Without)
	}
}

func TestAnIntervalIsExtendedOnce(t *testing.T) {
	d, _ := Defer("N101", pack, at(t, "2027-01-26 10:00"))
	if err := d.Extend(); err != nil {
		t.Fatal(err)
	}
	// 3 days more: the 30th, the 31st and the 1st of February.
	if want := at(t, "2027-02-02 00:00"); !d.Due.Equal(want) || !d.Extended {
		t.Errorf("extended, it is due %s, want %s", d.Due, want)
	}
	if err := d.Extend(); err == nil {
		t.Error("an interval was extended 2 times")
	}
	a, _ := Defer("N101", Item{Number: "30-01", Category: A, Interval: Interval{Days: 1}}, at(t, "2027-01-26 10:00"))
	if err := a.Extend(); err == nil {
		t.Error("an interval of category A was extended")
	}
	c, _ := Defer("N101", apu, at(t, "2027-01-26 10:00"))
	c.Closed = at(t, "2027-01-27 10:00")
	if err := c.Extend(); err == nil {
		t.Error("the interval of a closed deferral was extended")
	}
}

func TestAnItemThatCannotBeDeferredUnder(t *testing.T) {
	found := at(t, "2027-01-26 10:00")
	for name, it := range map[string]Item{
		"no number":                  {Category: B},
		"no category":                {Number: "21-01"},
		"an unknown category":        {Number: "21-01", Category: "E"},
		"category A with no remarks": {Number: "21-01", Category: A},
		"category B with remarks":    {Number: "21-01", Category: B, Interval: Interval{Flights: 3}},
		"more needed than installed": {Number: "21-01", Category: B, Installed: 1, Required: 2},
	} {
		if _, err := Defer("N101", it, found); err == nil {
			t.Errorf("%s: the item was deferred under", name)
		}
	}
	if _, err := Defer("", pack, found); err == nil {
		t.Error("a deferral with no aircraft was made")
	}
	if _, err := Defer("N101", pack, time.Time{}); err == nil {
		t.Error("a deferral with no time was made")
	}
}

func TestTheChapterOfAnItem(t *testing.T) {
	for number, want := range map[string]int{"49-11-01": 49, "21-52": 21, " 78-30-01": 78, "APU": 0, "100-01": 0, "0-1": 0, "": 0} {
		if got := (Item{Number: number}).Chapter(); got != want {
			t.Errorf("item %q is in chapter %d, want %d", number, got, want)
		}
	}
}

func TestTheLogOfAFleet(t *testing.T) {
	var l Log
	jan26 := at(t, "2027-01-26 10:00")
	// N101 has 3 deferrals and N202 has 1.
	lamp, err := l.Defer("N101", light, jan26, "ORD")
	if err != nil {
		t.Fatal(err)
	}
	unit, _ := l.Defer("N101", apu, jan26.Add(24*time.Hour), "DEN")
	air, _ := l.Defer("N101", pack, jan26.Add(48*time.Hour), "DEN")
	land, _ := l.Defer("N202", autoland, jan26, "ORD")
	if lamp.ID != "D000001" || land.ID != "D000004" || unit.Station != "DEN" {
		t.Fatalf("the IDs and stations are %s %s %s", lamp.ID, land.ID, unit.Station)
	}
	// Due: the lamp on 27 May, the unit on 7 February, the pack on 1
	// February. The pack is due first.
	open := l.Open("N101")
	if len(open) != 3 || open[0].ID != air.ID || open[1].ID != unit.ID || open[2].ID != lamp.ID {
		t.Fatalf("the open deferrals of N101 are %v", ids(open))
	}
	if all := l.Open(""); len(all) != 4 || all[0].ID != air.ID || all[1].ID != land.ID {
		t.Errorf("the open deferrals of the fleet are %v", ids(all))
	}
	// What must be done by the midnight that ends 5 February: the pack (due
	// 1 February at 00:00) and the automatic landing (due 6 February at
	// 00:00). The unit is due 1 day later.
	if due := l.DueBy(at(t, "2027-02-06 00:00")); len(due) != 2 || due[0].ID != air.ID || due[1].ID != land.ID {
		t.Errorf("due by 6 February 00:00: %v", ids(due))
	}
	if due := l.DueBy(at(t, "2027-02-05 23:59")); len(due) != 1 || due[0].ID != air.ID {
		t.Errorf("due by 5 February 23:59: %v", ids(due))
	}
	// The limits of N101 together: 60 minutes and flight level 250.
	if got := l.Limits("N101"); got.MaxDiversion != 60 || got.MaxLevel != 250 || got.MinRVR != 0 {
		t.Errorf("the limits of N101 are %+v", got)
	}
	// N101 cannot fly a leg that is 150 minutes from an airport at level
	// 350, for 2 reasons. N202 can: its limit is on the visual range.
	dep := at(t, "2027-01-29 09:00")
	ocean := Leg{From: "ORD", To: "LHR", Depart: dep, Arrive: dep.Add(8 * time.Hour), Diversion: 150, Level: 350, RVR: 2000}
	ok, why := l.CanFly("N101", ocean)
	if ok || len(why) != 2 || why[0].Deferral != air.ID || why[0].Kind != KindLevel || why[0].Item != "21-52-01" || why[1].Deferral != unit.ID || why[1].Kind != KindDiversion {
		t.Errorf("N101 over the ocean: %v %+v", ok, why)
	}
	if ok, why := l.CanFly("N202", ocean); !ok {
		t.Errorf("N202 over the ocean is stopped: %+v", why)
	}
	fog := Leg{From: "ORD", To: "LHR", Depart: dep, Arrive: dep.Add(8 * time.Hour), RVR: 300}
	if ok, why := l.CanFly("N202", fog); ok || len(why) != 1 || why[0].Kind != KindRVR {
		t.Errorf("N202 into 300 m: %v %+v", ok, why)
	}
	// The pack is due at midnight the 31st of January. A leg at that time
	// is stopped for the interval and for nothing else when it is short and
	// low.
	short := Leg{From: "ORD", To: "DEN", Depart: at(t, "2027-02-01 00:00"), Arrive: at(t, "2027-02-01 02:30")}
	if ok, why := l.CanFly("N101", short); ok || len(why) != 1 || why[0].Kind != KindInterval || why[0].Deferral != air.ID || !strings.Contains(why[0].Text, "1 February 2027") {
		t.Errorf("N101 after the interval of the pack: %v %+v", ok, why)
	}
	// The pack is repaired, and the leg flies. The closed deferral stops no
	// leg: not for its interval, and not for its limit.
	done, err := l.Close(air.ID, at(t, "2027-01-31 03:00"), "pack valve replaced")
	if err != nil {
		t.Fatal(err)
	}
	if why := done.Stops(ocean); len(why) != 0 || done.Open() || done.Action != "pack valve replaced" {
		t.Errorf("the closed deferral %+v stops the leg over the ocean: %+v", done, why)
	}
	if ok, why := l.CanFly("N101", short); !ok {
		t.Errorf("N101 with the pack repaired is stopped: %+v", why)
	}
	if _, err := l.Close(air.ID, at(t, "2027-01-31 04:00"), ""); err == nil {
		t.Error("a deferral was closed 2 times")
	}
	if _, err := l.Close(unit.ID, jan26, ""); err == nil {
		t.Error("a deferral was closed before the defect was recorded")
	}
	if _, err := l.Close("D000099", jan26, ""); !errors.Is(err, ErrNoDeferral) {
		t.Errorf("an unknown ID gives %v", err)
	}
	if _, err := l.Extend("D000099"); !errors.Is(err, ErrNoDeferral) {
		t.Errorf("an unknown ID gives %v", err)
	}
	// The unit is extended once: 10 days more, to 17 February.
	if d, err := l.Extend(unit.ID); err != nil || !d.Due.Equal(at(t, "2027-02-17 00:00")) {
		t.Errorf("the unit extended is due %s (%v)", d.Due, err)
	}
	if _, err := l.Extend(unit.ID); err == nil {
		t.Error("the log extended an interval 2 times")
	}
	// A flight of N101 is counted on its open deferrals and on no other.
	l.Flew("N101", dep, dep.Add(time.Hour))
	for _, d := range l.Deferrals() {
		want := 0
		if d.Aircraft == "N101" && d.Open() {
			want = 1
		}
		if d.Flights != want {
			t.Errorf("%s of %s has %d flights, want %d", d.ID, d.Aircraft, d.Flights, want)
		}
	}
	// The log goes to a store as JSON and comes back.
	raw, err := json.Marshal(l.Deferrals())
	if err != nil {
		t.Fatal(err)
	}
	var list []Deferral
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	var back Log
	back.Load(list)
	if got, want := ids(back.Open("")), ids(l.Open("")); got != want {
		t.Errorf("the log that came back has %s open, want %s", got, want)
	}
	if got := back.Open("N101")[0]; !got.Due.Equal(at(t, "2027-02-17 00:00")) || !got.Extended || got.Item.Limits.MaxDiversion != 60 {
		t.Errorf("the unit came back as %+v", got)
	}
	if next, _ := back.Defer("N303", light, jan26, ""); next.ID != "D000005" {
		t.Errorf("the next ID is %s, want D000005", next.ID)
	}
	// A deferral with an interval in flights has no time at which it is
	// due: it is after the others in the list, and it is due by no time.
	wiper, err := l.Defer("N101", Item{Number: "30-42-01", Category: A, Interval: Interval{Flights: 3}}, jan26, "ORD")
	if err != nil {
		t.Fatal(err)
	}
	if open := l.Open("N101"); len(open) != 3 || open[2].ID != wiper.ID || open[0].ID != unit.ID {
		t.Errorf("the open deferrals of N101 with one in flights: %v", ids(open))
	}
	if due := l.DueBy(at(t, "2030-01-01 00:00")); len(due) != 3 || strings.Contains(ids(due), wiper.ID) {
		t.Errorf("due by 2030: %v", ids(due))
	}
	// A deferral that was closed before February is forgotten. The pack was
	// closed on 31 January.
	if n := l.Forget(at(t, "2027-01-31 03:00")); n != 0 {
		t.Errorf("%d deferrals closed before their time of closing", n)
	}
	if n := l.Forget(at(t, "2027-02-01 00:00")); n != 1 || len(l.Deferrals()) != 4 {
		t.Errorf("forgot %d, and %d are left", n, len(l.Deferrals()))
	}
}

func ids(list []Deferral) string {
	var out []string
	for _, d := range list {
		out = append(out, d.ID)
	}
	return strings.Join(out, " ")
}

func TestTheLogWithManyWriters(t *testing.T) {
	var l Log
	found := at(t, "2027-01-26 10:00")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				d, err := l.Defer("N101", light, found, "ORD")
				if err != nil {
					t.Error(err)
					return
				}
				l.CanFly("N101", Leg{Depart: found})
				l.Flew("N101", found, found.Add(time.Hour))
				if j%2 == 0 {
					l.Close(d.ID, found.Add(time.Hour), "lamp replaced") //nolint:errcheck
				}
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, d := range l.Deferrals() {
		if seen[d.ID] {
			t.Fatalf("2 deferrals have the ID %s", d.ID)
		}
		seen[d.ID] = true
	}
	if len(seen) != 400 || len(l.Open("N101")) != 200 {
		t.Errorf("%d deferrals, %d open; want 400 and 200", len(seen), len(l.Open("N101")))
	}
}
