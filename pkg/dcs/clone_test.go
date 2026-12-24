package dcs

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnl"
)

// fill gives each part of a value something that is not its zero value: 2
// elements in each slice, a value behind each pointer. n counts, so no 2
// values are the same.
func fill(v reflect.Value, n *int) {
	*n++
	if v.Type() == reflect.TypeOf(time.Time{}) {
		v.Set(reflect.ValueOf(time.Date(2026, 12, 24, 0, 0, *n, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanSet() {
				fill(f, n)
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := 0; i < 2; i++ {
			fill(s.Index(i), n)
		}
		v.Set(s)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem(), n)
		v.Set(p)
	case reflect.Map:
		panic("a passenger has a map: fill and shared do not know maps yet")
	case reflect.String:
		v.SetString(fmt.Sprintf("X%d", *n))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Bool:
		v.SetBool(true)
	}
}

// shared is the parts of a and b that are the same memory: a slice with the
// same first element, a pointer to the same value. A time is left out: the
// pointer in it is to its zone, which nothing changes.
func shared(a, b reflect.Value, path string) []string {
	if a.Type() == reflect.TypeOf(time.Time{}) {
		return nil
	}
	var out []string
	switch a.Kind() {
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			out = append(out, shared(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name)...)
		}
	case reflect.Slice:
		if a.Len() > 0 && b.Len() > 0 && a.Pointer() == b.Pointer() {
			out = append(out, path)
		}
		for i := 0; i < a.Len() && i < b.Len(); i++ {
			out = append(out, shared(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", path, i))...)
		}
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
		}
		out = append(out, shared(a.Elem(), b.Elem(), path)...)
	}
	return out
}

// A copy of a passenger is equal to the passenger, part for part, and has
// no slice or pointer that is the passenger's. The passenger has something
// in each of its parts, so the test covers a part that is added later.
func TestACopyOfAPassengerSharesNothingWithIt(t *testing.T) {
	p := &Passenger{}
	n := 0
	fill(reflect.ValueOf(p).Elem(), &n)
	if len(p.Bags) != 2 || len(p.SSRs) != 2 || len(p.Elements) != 2 || len(p.HeldBags) != 2 || p.Onward == nil || p.Inbound == nil || p.AcceptedAt == nil || p.BoardedAt == nil || p.WaitingSince == nil {
		t.Fatalf("the passenger was not filled: %+v", p)
	}
	c := p.clone()
	if !reflect.DeepEqual(p, c) {
		t.Errorf("the copy is not equal to the passenger:\n%+v\n%+v", c, p)
	}
	if both := shared(reflect.ValueOf(p).Elem(), reflect.ValueOf(c).Elem(), "Passenger"); len(both) != 0 || c == p {
		t.Errorf("the copy shares memory with the passenger: %v", both)
	}
	// A passenger with nothing in a list has a copy with no list there.
	if e := (&Passenger{}).clone(); e.Bags != nil || e.SSRs != nil || e.Elements != nil || e.HeldBags != nil {
		t.Errorf("the copy of a passenger with no lists has lists: %+v", e)
	}
	if clones(nil) != nil {
		t.Error("the copies of no list are a list")
	}
}

// own fails the test when a passenger of a result is the station's own
// record or shares memory with it, or is not as the station has the
// passenger when the operation returns.
func own(t *testing.T, s *Station, what string, ps ...*Passenger) {
	t.Helper()
	n := 0
	for _, p := range ps {
		if p == nil {
			continue
		}
		n++
		live := s.flights[testKey].passenger(p.ID)
		if live == nil {
			t.Fatalf("%s: the station has no passenger %d", what, p.ID)
		}
		if p == live {
			t.Errorf("%s: %s is the station's own record", what, p.Display())
			continue
		}
		if !reflect.DeepEqual(p, live) {
			t.Errorf("%s: %s is not as the station has the passenger:\n%+v\n%+v", what, p.Display(), p, live)
		}
		if both := shared(reflect.ValueOf(p).Elem(), reflect.ValueOf(live).Elem(), "Passenger"); len(both) != 0 {
			t.Errorf("%s: %s shares memory with the station: %v", what, p.Display(), both)
		}
	}
	if n == 0 {
		t.Fatalf("%s: the result has no passenger, and the test shows nothing", what)
	}
}

// An acceptance is the passenger as accepted. Until v0.1.123 it was the
// station's own record: when the flight was then cancelled, the caller's
// acceptance had a passenger who was offloaded, with the bag pulled. A
// carrier that read the acceptance for its bag message while another
// worker cancelled the flight read memory that the station was writing.
func TestAnAcceptanceIsThePassengerAsAccepted(t *testing.T) {
	ctx := context.Background()
	s := station(t, "320")
	if _, err := s.ApplyNameList(ctx, listOf(t)); err != nil {
		t.Fatal(err)
	}
	acc, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "BBB222", Bags: []int{20}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.CancelFlight(ctx, testKey, "weather")
	if err != nil {
		t.Fatal(err)
	}
	p := acc.Passengers[0]
	if p.Status != StatusAccepted || p.OffloadReason != "" || len(p.Bags) != 1 || p.Bags[0].Offloaded {
		t.Errorf("the acceptance after the flight was cancelled: %+v; want the passenger as accepted, with the bag on", p)
	}
	if len(c.Offloaded) != 1 || c.Offloaded[0].Status != StatusOffloaded || !c.Offloaded[0].Bags[0].Offloaded {
		t.Errorf("the cancellation: %+v; want the passenger offloaded with the bag pulled", c.Offloaded)
	}
	own(t, s, "CancelFlight, the passenger who was accepted", c.Offloaded...)
	if len(c.Listed) != 4 {
		t.Fatalf("%d passengers still listed, want the 4 who never checked in", len(c.Listed))
	}
	own(t, s, "CancelFlight, the passengers who were listed", c.Listed...)
	// A caller that writes to a result does not write to the station.
	c.Offloaded[0].Surname, c.Offloaded[0].Bags[0].Tag = "WRITTEN", "WRITTEN"
	f := mustFlight(t, s)
	if q := named(f, "SMITH"); q == nil || q.Bags[0].Tag == "WRITTEN" {
		t.Errorf("what a caller wrote to a result is in the station: %+v", f.Passengers)
	}
}

// Each result of the station has passengers of its own. The flight is the
// small one of the oversold cabin: 1 seat in business, 4 in economy, 8
// confirmed bookings in economy.
//
//   - ALFA, BRAVO, CHARLIE and DELTA take the 4 seats. ALFA has a bag, a
//     flight in and a flight onward, and boards.
//   - ECHO, FOXTROT, HOTEL and INDIA come to a full cabin and wait. ECHO
//     has a bag. The clock of the test stands still, so they are served
//     in the order of the name list.
//   - GOLF comes with no booking and stands by.
//   - Check-in closes: ECHO takes the free seat in business.
//   - BRAVO volunteers, and FOXTROT takes the seat.
//   - CHARLIE is offloaded by the agent, and HOTEL takes the seat.
//   - The flight closes. DELTA, ECHO, FOXTROT and HOTEL did not board and
//     are offloaded. INDIA, who still waited, takes a seat that they
//     leave. BRAVO is the denied boarding, by agreement.
func TestEachResultOfTheStationHasPassengersOfItsOwn(t *testing.T) {
	ctx := context.Background()
	s := small(t)
	m, err := pnl.Parse(strings.Join([]string{
		"PNL",
		"BA0117/16DEC LHR PART1",
		"-JFK001C",
		"1FRONT/FAYMS .L/FFF000",
		"-JFK008Y",
		"1ALFA/ANNMS .L/AAA001 .R/VGML HK1",
		"1BRAVO/BOBMR .L/BBB002",
		"1CHARLIE/CYMR .L/CCC003",
		"1DELTA/DEEMS .L/DDD004",
		"1ECHO/EDMR .L/EEE005",
		"1FOXTROT/FLOMS .L/FFF006",
		"1HOTEL/HALMR .L/HHH008",
		"1INDIA/IDAMS .L/III009",
		"ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyNameList(ctx, m); err != nil {
		t.Fatal(err)
	}
	alfa, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "AAA001", Bags: []int{18},
		Onward: &Connection{Flight: "BA0001", Date: "16DEC", Dest: "BOS"}, Inbound: &Connection{Flight: "BA0002", Date: "16DEC", Station: "LHR"}})
	if err != nil {
		t.Fatal(err)
	}
	if p := alfa.Passengers[0]; len(p.Bags) != 1 || len(p.SSRs) != 1 || p.Onward == nil || p.Inbound == nil || p.AcceptedAt == nil {
		t.Fatalf("ALFA has a bag, a meal, 2 connections and a time: %+v", p)
	}
	own(t, s, "Accept", alfa.Passengers...)
	ids := map[string]int{"ALFA": alfa.Passengers[0].ID}
	for _, loc := range []string{"BBB002", "CCC003", "DDD004"} {
		acc, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc})
		if err != nil {
			t.Fatal(err)
		}
		ids[acc.Passengers[0].Surname] = acc.Passengers[0].ID
	}
	echo, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "EEE005", Bags: []int{20}})
	if err != nil {
		t.Fatal(err)
	}
	if p := echo.Passengers[0]; len(p.HeldBags) != 1 || p.WaitingSince == nil {
		t.Fatalf("ECHO waits with a bag that is held: %+v", p)
	}
	own(t, s, "Accept of a passenger who waits", echo.Passengers...)
	for _, loc := range []string{"HHH008", "III009", "FFF006"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatal(err)
		}
	}
	golf, err := s.AcceptGoShow(ctx, testKey, GoShow{Surname: "GOLF", Given: "GUSMR", Bags: []int{11}})
	if err != nil {
		t.Fatal(err)
	}
	own(t, s, "AcceptGoShow", golf.Passengers...)
	boarded, err := s.Board(ctx, testKey, ids["ALFA"])
	if err != nil {
		t.Fatal(err)
	}
	own(t, s, "Board", boarded)
	waiting, err := s.Waiting(testKey)
	if err != nil || len(waiting) != 4 {
		t.Fatalf("waiting: %v %+v", err, waiting)
	}
	own(t, s, "Waiting", waiting...)
	_, cleared, err := s.CloseCheckIn(ctx, testKey)
	if err != nil || len(cleared) != 1 || cleared[0].Surname != "ECHO" || len(cleared[0].Bags) != 1 {
		t.Fatalf("cleared at check-in close: %v %+v; want ECHO with the bag tagged", err, cleared)
	}
	own(t, s, "CloseCheckIn", cleared...)
	v, err := s.Volunteer(ctx, testKey, ids["BRAVO"])
	if err != nil || v.Seated == nil || v.Seated.Surname != "FOXTROT" {
		t.Fatalf("the volunteer: %v %+v", err, v)
	}
	own(t, s, "Volunteer, the passenger who gave up the seat", v.Volunteer)
	own(t, s, "Volunteer, the passenger who took the seat", v.Seated)
	off, err := s.Offload(ctx, testKey, ids["CHARLIE"], "ill")
	if err != nil {
		t.Fatal(err)
	}
	own(t, s, "Offload", off)
	cl, err := s.CloseFlight(ctx, testKey, CloseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cl.Offloaded) != 4 || len(cl.Onloaded) < 1 || cl.Onloaded[0].Surname != "INDIA" || len(cl.Denied) != 1 || cl.Denied[0].Surname != "BRAVO" {
		t.Fatalf("the close: %d offloaded, %d onloaded, %d denied; want 4 offloaded, INDIA onloaded and BRAVO denied", len(cl.Offloaded), len(cl.Onloaded), len(cl.Denied))
	}
	own(t, s, "CloseFlight, the passengers who did not board", cl.Offloaded...)
	own(t, s, "CloseFlight, the passengers who took their seats", cl.Onloaded...)
	own(t, s, "CloseFlight, the passengers who were denied", cl.Denied...)
}

// A volunteer's infant comes off with the volunteer, and the result has
// the infant as a passenger of its own. A father with an infant and 3
// others have the 4 seats, and 2 booked passengers wait.
func TestTheInfantOfAVolunteerIsAPassengerOfTheResult(t *testing.T) {
	ctx := context.Background()
	s := small(t)
	kingsFlight(t, s)
	for _, loc := range []string{"KKK001", "AAA001", "BBB002", "CCC003", "DDD004", "EEE005"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
	}
	father := given(mustFlight(t, s), "JOEMR")
	v, err := s.Volunteer(ctx, testKey, father.ID)
	if err != nil || len(v.With) != 1 || v.With[0].Given != "TOMINF" {
		t.Fatalf("the father's seat: %v %+v; want the infant to come off with him", err, v)
	}
	own(t, s, "Volunteer, the infant who came off", v.With...)
}

// An aircraft change gives each passenger whom it moved or displaced as a
// passenger of the result.
func TestAnAircraftChangeHasPassengersOfItsOwn(t *testing.T) {
	ctx := context.Background()
	s := station(t, "789")
	if _, err := s.ApplyNameList(ctx, listOf(t)); err != nil {
		t.Fatal(err)
	}
	fl := mustFlight(t, s)
	for _, p := range fl.Passengers {
		s.Accept(ctx, testKey, AcceptRequest{PassengerID: p.ID}) //nolint:errcheck
	}
	smallest, fewest := "", fl.Cabin.Seats()
	for code, at := range s.fleet().Types {
		if n := at.Cabin.Seats(); n < fewest {
			smallest, fewest = code, n
		}
	}
	if smallest == "" {
		t.Skip("the fleet has no smaller type")
	}
	ch, err := s.ChangeEquipment(ctx, testKey, Equipment{Type: smallest, Registration: "G-SUBS"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Reseated) > 0 {
		own(t, s, "ChangeEquipment, the passengers with a new seat", ch.Reseated...)
	}
	if len(ch.Displaced) > 0 {
		own(t, s, "ChangeEquipment, the passengers with no seat", ch.Displaced...)
	}
	if len(ch.Reseated)+len(ch.Displaced) == 0 {
		t.Fatal("the change moved nobody: the test shows nothing")
	}
}

// A smaller aircraft has no seat for 1 of 6 accepted passengers, and the
// result has that passenger as one of its own.
func TestAPassengerWhomAnAircraftChangeLeavesWithNoSeatIsOfTheResult(t *testing.T) {
	ctx := context.Background()
	s := small(t)
	big := *s.Fleet.Types["SMALL"]
	big.Code = "BIG"
	big.Cabin = CabinLayout{Sections: []Section{{Compartment: "Y", FromRow: 1, ToRow: 3, Letters: "AC"}}}
	s.Fleet.Types["BIG"] = &big
	s.Equipment = func(k Key) (Equipment, bool) { return Equipment{Type: "BIG", Dest: "JFK"}, true }
	m, err := pnl.Parse(strings.Join([]string{
		"PNL", "BA0117/16DEC LHR PART1", "-JFK006Y",
		"1ALFA/ANNMS .L/AAA001", "1BRAVO/BOBMR .L/BBB002", "1CHARLIE/CYMR .L/CCC003", "1DELTA/DEEMS .L/DDD004", "1ECHO/EDMR .L/EEE005", "1FOXTROT/FLOMS .L/FFF006",
		"ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyNameList(ctx, m); err != nil {
		t.Fatal(err)
	}
	for _, loc := range []string{"AAA001", "BBB002", "CCC003", "DDD004", "EEE005", "FFF006"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
	}
	ch, err := s.ChangeEquipment(ctx, testKey, Equipment{Type: "SMALL"})
	if err != nil || len(ch.Displaced) != 1 {
		t.Fatalf("the change: %v, displaced %+v; want 1", err, ch)
	}
	own(t, s, "ChangeEquipment, the passenger with no seat", ch.Displaced...)
}
