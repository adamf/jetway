package dcs

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/cabin"
)

// The tests in this file hold the snapshot of a flight to the copy that
// it was before: the flight written as JSON and read back. Each snapshot
// that a test of this package makes is checked, through snapshotCheck.

// viaJSON is the snapshot as it was made before.
func (f *Flight) viaJSON() *Flight {
	b, _ := json.Marshal(f)
	var c Flight
	_ = json.Unmarshal(b, &c)
	c.restoreCounters()
	return &c
}

var timeType = reflect.TypeOf(time.Time{})

// differs says where 2 values are not the same, and "" when they are. 2
// times are the same when they are 1 moment. No list is not a list with
// nothing in it, and a field that JSON does not carry counts.
func differs(a, b reflect.Value, at string) string {
	if a.Type() == timeType {
		if !a.Interface().(time.Time).Equal(b.Interface().(time.Time)) {
			return fmt.Sprintf("%s: %v and %v", at, a.Interface(), b.Interface())
		}
		return ""
	}
	switch a.Kind() {
	case reflect.Ptr:
		if a.IsNil() != b.IsNil() {
			return fmt.Sprintf("%s: 1 of the 2 is absent", at)
		}
		if a.IsNil() {
			return ""
		}
		return differs(a.Elem(), b.Elem(), at)
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if d := differs(a.Field(i), b.Field(i), at+"."+a.Type().Field(i).Name); d != "" {
				return d
			}
		}
		return ""
	case reflect.Slice:
		if a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return fmt.Sprintf("%s: a list of %d (none: %v) and a list of %d (none: %v)", at, a.Len(), a.IsNil(), b.Len(), b.IsNil())
		}
		for i := 0; i < a.Len(); i++ {
			if d := differs(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", at, i)); d != "" {
				return d
			}
		}
		return ""
	case reflect.Map:
		if a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return fmt.Sprintf("%s: a table of %d (none: %v) and a table of %d (none: %v)", at, a.Len(), a.IsNil(), b.Len(), b.IsNil())
		}
		for _, k := range a.MapKeys() {
			bv := b.MapIndex(k)
			if !bv.IsValid() {
				return fmt.Sprintf("%s: the key %v is in 1 of the 2", at, k)
			}
			if d := differs(a.MapIndex(k), bv, fmt.Sprintf("%s[%v]", at, k)); d != "" {
				return d
			}
		}
		return ""
	case reflect.String:
		if a.String() != b.String() {
			return fmt.Sprintf("%s: %q and %q", at, a.String(), b.String())
		}
	case reflect.Bool:
		if a.Bool() != b.Bool() {
			return fmt.Sprintf("%s: %v and %v", at, a.Bool(), b.Bool())
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if a.Int() != b.Int() {
			return fmt.Sprintf("%s: %d and %d", at, a.Int(), b.Int())
		}
	case reflect.Float32, reflect.Float64:
		if a.Float() != b.Float() {
			return fmt.Sprintf("%s: %v and %v", at, a.Float(), b.Float())
		}
	default:
		return fmt.Sprintf("%s: the test cannot compare a %s", at, a.Kind())
	}
	return ""
}

// shares says where a copy has a part of the flight that it was made from:
// 1 pointer, 1 table or the store of 1 list. "" when it has none.
func shares(a, b reflect.Value, at string) string {
	switch a.Kind() {
	case reflect.Ptr:
		if a.IsNil() || b.IsNil() {
			return ""
		}
		if a.Pointer() == b.Pointer() {
			return at + " is 1 pointer in the 2"
		}
		return shares(a.Elem(), b.Elem(), at)
	case reflect.Struct:
		if a.Type() == timeType {
			return ""
		}
		for i := 0; i < a.NumField(); i++ {
			if d := shares(a.Field(i), b.Field(i), at+"."+a.Type().Field(i).Name); d != "" {
				return d
			}
		}
	case reflect.Slice:
		if a.Len() > 0 && b.Len() > 0 && a.Pointer() == b.Pointer() {
			return at + " is 1 list in the 2"
		}
		for i := 0; i < a.Len() && i < b.Len(); i++ {
			if d := shares(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", at, i)); d != "" {
				return d
			}
		}
	case reflect.Map:
		if !a.IsNil() && !b.IsNil() && a.Pointer() == b.Pointer() {
			return at + " is 1 table in the 2"
		}
	}
	return ""
}

func init() {
	snapshotCheck = func(f, c *Flight) {
		if d := differs(reflect.ValueOf(c).Elem(), reflect.ValueOf(f.viaJSON()).Elem(), "flight"); d != "" {
			panic("dcs: a snapshot is not the flight that JSON gives: " + d)
		}
		if d := shares(reflect.ValueOf(c).Elem(), reflect.ValueOf(f).Elem(), "flight"); d != "" {
			panic("dcs: a snapshot has a part of its flight: " + d)
		}
	}
}

// fullFlight is a flight with each field set: passengers with bags,
// requests and connections, a load, a reconciliation, alerts, and lists
// and tables that are there with nothing in them.
func fullFlight(passengers int) *Flight {
	at := time.Date(2027, 1, 24, 9, 30, 0, 0, time.UTC)
	later := at.Add(40 * time.Minute)
	f := &Flight{Key: Key{Flight: "UA0100", Date: "24JAN", Board: "ORD"}, Carrier: "UA", Dest: "DEN", Equipment: "738", Registration: "N01", Version: "F16Y150", Crew: "2/4",
		Cabin: &Cabin{Layout: CabinLayout{Sections: []Section{{Compartment: "F", FromRow: 1, ToRow: 4, Letters: "AB EF"}, {Compartment: "Y", FromRow: 7, ToRow: 31, Letters: "ABC DEF"}},
			Classes: cabin.Table{"Q": "Y", "P": "F"}}, Occupied: map[string]int{"99Z": 4242}},
		State: "open", OpenedAt: at, CheckInClosedAt: &later, ClosedAt: &later,
		PartsSeen: map[int]bool{1: true, 2: true}, Complete: true, ADLs: 3,
		Alerts: []Alert{{At: at, Code: "list", Detail: "part 2 came before part 1"}},
		Load: &Load{Adults: 120, Children: 6, Infants: 2, ByCompartment: map[string]int{"F": 12, "Y": 116}, Bags: 90, BagKilos: 1400, Holds: map[string]int{},
			ULDs: []ULD{{Position: "11L", ID: "AKE12345UA", Weight: 700, Contents: "BY", Bags: 40}}, ZFW: 51000, MACTOW: 24.5, Violations: []string{"zero fuel weight"}},
		Loadsheet:      "LOADSHEET",
		Reconciliation: &Reconciliation{Loaded: 88, Boarded: 86, Unaccompanied: []BagRef{{Tag: "0016123456", PassengerID: 3, Surname: "PAX", Status: "accepted", Position: "11L"}}, NotLoaded: []BagRef{}},
		Cancelled:      true, CancelReason: "weather", Revision: 77, nextID: 5000, nextSeq: 400}
	for i := 1; i <= passengers; i++ {
		p := &Passenger{ID: i, Surname: fmt.Sprintf("PAX%03d", i), Given: "TMR", Locator: fmt.Sprintf("LOC%03d", i), Party: fmt.Sprintf("P%d", i/2), Class: "Y", Compartment: "Y", Dest: "DEN", Type: PaxAdult,
			Ticket: fmt.Sprintf("016%010d", i), Status: "listed", SSRs: []SSR{}, Elements: []string{}}
		switch i % 4 {
		case 0:
			p.Status, p.Seat, p.Sequence, p.AcceptedAt = "accepted", fmt.Sprintf("%d%c", 7+i/6, "ABCDEF"[i%6]), i, &at
			p.SSRs = []SSR{{Code: "VGML"}, {Code: "DOCS", Text: "P/US"}}
			p.Bags = []Bag{{Tag: fmt.Sprintf("0016%06d", i), Weight: 18, Loaded: true, Position: "11L"}}
		case 1:
			p.Status, p.Seat, p.Sequence, p.AcceptedAt, p.BoardedAt = "boarded", fmt.Sprintf("%d%c", 7+i/6, "ABCDEF"[i%6]), i, &at, &later
			p.Onward = &Connection{Flight: "UA0300", Date: "24JAN", Station: "DEN", Dest: "SFO", Class: "Y", Bags: 1, Seat: "12A", Sequence: 9}
			p.Elements = []string{".R/XYZ"}
		case 2:
			p.Inbound = &Connection{Flight: "UA0044", Date: "24JAN", Station: "ORD"}
			p.WaitingSince, p.HeldBags, p.UpgradedFrom, p.Moved = &later, []int{1, 2}, "Y", "paid"
		}
		f.Passengers = append(f.Passengers, p)
	}
	return f
}

// A snapshot is the flight that JSON gives, for a flight with each field
// set and for flights with nothing in them, and it has no part of the
// flight that it was made from. By hand, for the flight of 40 passengers:
// the next passenger is 41 and not the 5000 of the flight, the next
// boarding sequence is 41 and not 400 (passenger 40 has the sequence 40),
// and the seats that are occupied are those of the 20 passengers who are
// accepted or boarded, not the seat 99Z of the flight's own table.
func TestASnapshotIsTheFlightThatJSONGives(t *testing.T) {
	empty := &Flight{Key: Key{Flight: "UA1", Date: "24JAN", Board: "ORD"}}
	bare := &Flight{Cabin: &Cabin{Layout: CabinLayout{Sections: []Section{}, Classes: cabin.Table{}}}, Passengers: []*Passenger{}, PartsSeen: map[int]bool{}, Alerts: []Alert{}, Load: &Load{}, Reconciliation: &Reconciliation{}}
	for name, f := range map[string]*Flight{"each field set": fullFlight(40), "nothing set": empty, "lists with nothing in them": bare} {
		// snapshot checks itself through snapshotCheck, and panics.
		c := f.snapshot()
		if d := differs(reflect.ValueOf(c).Elem(), reflect.ValueOf(f.viaJSON()).Elem(), "flight"); d != "" {
			t.Errorf("%s: %s", name, d)
		}
		if d := shares(reflect.ValueOf(c).Elem(), reflect.ValueOf(f).Elem(), "flight"); d != "" {
			t.Errorf("%s: %s", name, d)
		}
	}
	c := fullFlight(40).snapshot()
	if c.nextID != 41 || c.nextSeq != 41 || len(c.Cabin.Occupied) != 20 || c.Cabin.Occupied["99Z"] != 0 {
		t.Errorf("the snapshot has the next passenger %d, the next sequence %d and %d seats occupied, want 41, 41 and 20", c.nextID, c.nextSeq, len(c.Cabin.Occupied))
	}
	if len(c.Passengers) != 40 || c.Passengers[0].Onward == nil || c.Passengers[0].Onward.Seat != "12A" || len(c.Load.ULDs) != 1 || c.Load.ByCompartment["Y"] != 116 || c.Reconciliation.Unaccompanied[0].Tag != "0016123456" {
		t.Errorf("the snapshot does not have the passengers, the load and the reconciliation of the flight")
	}
	// A caller that writes to its snapshot does not write to the flight.
	f := fullFlight(8)
	c = f.snapshot()
	c.Passengers[0].Surname, c.Load.ByCompartment["Y"], c.Cabin.Layout.Sections[0].Letters, c.PartsSeen[9], c.Alerts[0].Code = "CHANGED", 1, "X", true, "changed"
	*c.ClosedAt = time.Time{}
	if f.Passengers[0].Surname != "PAX001" || f.Load.ByCompartment["Y"] != 116 || f.Cabin.Layout.Sections[0].Letters != "AB EF" || f.PartsSeen[9] || f.Alerts[0].Code != "list" || f.ClosedAt.IsZero() {
		t.Errorf("a write to a snapshot changed the flight")
	}
}

// The check of the tests sees a snapshot that is not the copy by JSON.
func TestTheCheckOfASnapshotSeesADifference(t *testing.T) {
	f := fullFlight(4)
	for name, change := range map[string]func(c *Flight){
		"the next passenger":           func(c *Flight) { c.nextID = 5000 },
		"a seat that nobody has":       func(c *Flight) { c.Cabin.Occupied["99Z"] = 4242 },
		"a list where JSON has none":   func(c *Flight) { c.Passengers[0].SSRs = []SSR{} },
		"a moment":                     func(c *Flight) { c.OpenedAt = c.OpenedAt.Add(time.Second) },
		"a table where JSON has none":  func(c *Flight) { c.Load.Holds = nil },
		"the count of a compartment":   func(c *Flight) { c.Load.ByCompartment["Y"]++ },
		"a passenger who is not there": func(c *Flight) { c.Passengers = c.Passengers[:3] },
	} {
		c := f.viaJSON()
		change(c)
		if d := differs(reflect.ValueOf(c).Elem(), reflect.ValueOf(f.viaJSON()).Elem(), "flight"); d == "" {
			t.Errorf("the check does not see %s", name)
		}
	}
	if d := shares(reflect.ValueOf(f).Elem(), reflect.ValueOf(f).Elem(), "flight"); d == "" {
		t.Errorf("the check does not see that a flight has its own parts")
	}
}

// The snapshot of a flight of 300 passengers, field by field and by JSON.
func BenchmarkSnapshot(b *testing.B) {
	f := fullFlight(300)
	check := snapshotCheck
	snapshotCheck = nil
	defer func() { snapshotCheck = check }()
	b.Run("field by field", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if len(f.snapshot().Passengers) != 300 {
				b.Fatal("a snapshot with other passengers")
			}
		}
	})
	b.Run("JSON", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if len(f.viaJSON().Passengers) != 300 {
				b.Fatal("a snapshot with other passengers")
			}
		}
	})
}
