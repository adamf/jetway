package dcs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/pnl"
	"github.com/adamf/jetway/pkg/pnr"
)

// The airport reads a member's number from the name list. The forms are
// those of the data element directory for passenger messages, as a public
// reproduction of it gives them: a request with the programme's airline
// and the number, a request that names 1 passenger of the item after a
// hyphen, and the frequent traveller element. A request for an award,
// FQTR, carries the number too.
func TestTheAirportReadsAFrequentFlyerNumber(t *testing.T) {
	ctx := context.Background()
	m, err := pnl.Parse(strings.Join([]string{
		"PNL",
		"BA0117/16DEC LHR PART1",
		"-JFK006Y",
		"1FOX/ABEMR .L/AAA111 .R/FQTV AI 43211",
		"2BAKER/JOHNMR/JANEMRS .L/BBB222 .R/FQTV JD 98765432-1BAKER/JANEMRS .R/VGML HK1 BAKER/JOHNMR",
		"1KLM/PIETMR .L/CCC333 .F/KL 123456789",
		"1AWARD/ANNMS .L/EEE555 .R/FQTR JD 12345678",
		"1NONE/ADAMR .L/DDD444",
		"ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := station(t, "320").ApplyNameList(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Passengers) != 6 {
		t.Fatalf("%d passengers, want 6", len(f.Passengers))
	}
	for name, want := range map[string]pnr.FrequentFlyer{
		"FOX/ABEMR": {Carrier: "AI", Number: "43211"}, "BAKER/JANEMRS": {Carrier: "JD", Number: "98765432"}, "KLM/PIETMR": {Carrier: "KL", Number: "123456789"},
		"AWARD/ANNMS": {Carrier: "JD", Number: "12345678"}, "BAKER/JOHNMR": {}, "NONE/ADAMR": {},
	} {
		var p *Passenger
		for _, q := range f.Passengers {
			if q.Surname+"/"+q.Given == name {
				p = q
			}
		}
		if p == nil {
			t.Errorf("no passenger %s", name)
			continue
		}
		got, ok := p.FrequentFlyer()
		if got != want || ok != (want.Number != "") {
			t.Errorf("%s has the number %+v (%v), want %+v", name, got, ok, want)
		}
	}
	// JOHN BAKER keeps his meal, and the request for an award keeps its
	// code.
	for _, p := range f.Passengers {
		codes := ""
		for _, s := range p.SSRs {
			codes += s.Code + " "
		}
		if want := map[string]string{"BAKER/JOHNMR": "VGML ", "AWARD/ANNMS": "FQTR ", "BAKER/JANEMRS": "FQTV "}[p.Surname+"/"+p.Given]; want != "" && codes != want {
			t.Errorf("%s/%s has the requests %q, want %q", p.Surname, p.Given, codes, want)
		}
	}
}

// A carrier's boarding priority can use a passenger's standing. The
// economy cabin has 4 seats and 7 bookings, and business has 1 seat and
// no booking.
//
// ALFA, BRAVO, CHARLIE and DELTA take the 4 seats. ECHO, HOTEL and INDIA
// come to a full cabin in that order, and each waits. INDIA is a member
// with standing: the station ranks INDIA 3, HOTEL 1 and ECHO 0. INDIA is
// first of those who wait, then HOTEL, then ECHO, who has waited longest.
// When check-in closes the free business seat goes to INDIA. With no
// priority it goes to ECHO.
func TestAMemberWhoWaitsIsSeatedFirst(t *testing.T) {
	ctx := context.Background()
	list := func() *pnl.Message {
		m, err := pnl.Parse(strings.Join([]string{
			"PNL", "BA0117/16DEC LHR PART1", "-JFK007Y",
			"1ALFA/ANNMS .L/AAA001", "1BRAVO/BOBMR .L/BBB002", "1CHARLIE/CYMR .L/CCC003", "1DELTA/DEEMS .L/DDD004",
			"1ECHO/EDMR .L/EEE005", "1HOTEL/HALMR .L/HHH008 .R/FQTV BA 111", "1INDIA/IDAMS .L/III009 .R/FQTV BA 333",
			"ENDPNL",
		}, "\n"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	run := func(rank func(f *Flight, p *Passenger) int) (order []string, seated string) {
		s := small(t)
		s.Priority = rank
		if _, err := s.ApplyNameList(ctx, list()); err != nil {
			t.Fatal(err)
		}
		for _, loc := range []string{"AAA001", "BBB002", "CCC003", "DDD004", "EEE005", "HHH008", "III009"} {
			if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
				t.Fatalf("%s: %v", loc, err)
			}
		}
		waiting, err := s.Waiting(testKey)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range waiting {
			order = append(order, p.Surname)
		}
		_, cleared, err := s.CloseCheckIn(ctx, testKey)
		if err != nil || len(cleared) != 1 {
			t.Fatalf("cleared at check-in close: %v %+v", err, cleared)
		}
		return order, cleared[0].Surname
	}
	byNumber := func(f *Flight, p *Passenger) int {
		if f.Key != testKey {
			t.Errorf("the rank was asked for the flight %+v", f.Key)
		}
		ff, _ := p.FrequentFlyer()
		return map[string]int{"333": 3, "111": 1}[ff.Number]
	}
	if order, seated := run(byNumber); strings.Join(order, " ") != "INDIA HOTEL ECHO" || seated != "INDIA" {
		t.Errorf("with the priority the order is %v and %s has the seat; want INDIA HOTEL ECHO, and INDIA", order, seated)
	}
	if order, seated := run(nil); strings.Join(order, " ") != "ECHO HOTEL INDIA" || seated != "ECHO" {
		t.Errorf("with no priority the order is %v and %s has the seat; want ECHO HOTEL INDIA, and ECHO", order, seated)
	}
	same := func(*Flight, *Passenger) int { return 5 }
	if order, _ := run(same); strings.Join(order, " ") != "ECHO HOTEL INDIA" {
		t.Errorf("with 1 rank for each the order is %v; want the one who waited longest first", order)
	}
}

// The airport moves a passenger into a higher cabin. The aircraft has 1
// seat in business and 4 in economy. FRONT is booked in business, and
// ALFA and BRAVO in economy.
//
// ALFA checks in and has seat 2A. While check-in is open the business
// seat is owed to FRONT, who has not come: ALFA is not moved. FRONT never
// comes. When check-in has closed ALFA is moved to 1A: ALFA is in
// business, was booked in economy, and seat 2A is free again. BRAVO then
// has no seat to move to. A passenger who has not checked in is not
// moved, nor is one who is in the cabin already, nor one on a flight that
// has closed.
func TestAnUpgradeAtTheAirport(t *testing.T) {
	ctx := context.Background()
	s := small(t)
	m, err := pnl.Parse(strings.Join([]string{
		"PNL", "BA0117/16DEC LHR PART1", "-JFK001C", "1FRONT/FAYMS .L/FFF000", "-JFK003Y",
		"1ALFA/ANNMS .L/AAA001", "1BRAVO/BOBMR .L/BBB002", "1LATE/LEOMR .L/LLL003", "ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyNameList(ctx, m); err != nil {
		t.Fatal(err)
	}
	for _, loc := range []string{"AAA001", "BBB002"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatal(err)
		}
	}
	f := mustFlight(t, s)
	alfa, bravo, late := named(f, "ALFA"), named(f, "BRAVO"), named(f, "LATE")
	if alfa.Seat != "2A" {
		t.Fatalf("ALFA has seat %q, want 2A", alfa.Seat)
	}
	if _, err := s.Upgrade(ctx, testKey, alfa.ID, "C"); !errors.Is(err, ErrNoSeat) {
		t.Fatalf("an upgrade into a seat that is owed to a passenger who has not come: %v", err)
	}
	if _, err := s.Upgrade(ctx, testKey, late.ID, "C"); !errors.Is(err, ErrNotAccepted) {
		t.Errorf("an upgrade of a passenger who has not checked in: %v", err)
	}
	if _, err := s.Upgrade(ctx, testKey, alfa.ID, "y"); !errors.Is(err, ErrSameCabin) {
		t.Errorf("an upgrade into the passenger's own cabin: %v", err)
	}
	if _, err := s.Upgrade(ctx, testKey, 999, "C"); !errors.Is(err, ErrPassengerNotFound) {
		t.Errorf("an upgrade of nobody: %v", err)
	}
	if _, err := s.Upgrade(ctx, Key{Flight: "BA0999", Date: "16DEC", Board: "LHR"}, alfa.ID, "C"); !errors.Is(err, ErrFlightNotFound) {
		t.Errorf("an upgrade on no flight: %v", err)
	}
	if _, _, err := s.CloseCheckIn(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	up, err := s.Upgrade(ctx, testKey, alfa.ID, "c")
	if err != nil {
		t.Fatal(err)
	}
	if up.Seat != "1A" || up.Compartment != "C" || up.UpgradedFrom != "Y" || up.Status != StatusAccepted {
		t.Errorf("ALFA after the upgrade: seat %s in %s, booked in %q; want 1A in C, booked in Y", up.Seat, up.Compartment, up.UpgradedFrom)
	}
	f = mustFlight(t, s)
	if holder, taken := f.Cabin.Occupied["2A"]; taken {
		t.Errorf("seat 2A is still held by passenger %d", holder)
	}
	if f.Cabin.Occupied["1A"] != alfa.ID || f.Cabin.Free("C") != 0 || f.Cabin.Free("Y") != 3 {
		t.Errorf("1A is held by %d; %d seats are free in business and %d in economy; want ALFA, 0 and 3", f.Cabin.Occupied["1A"], f.Cabin.Free("C"), f.Cabin.Free("Y"))
	}
	// The station's own flight has the seat free too: a copy of a flight
	// counts its seats again from its passengers.
	if holder, taken := s.flights[testKey].Cabin.Occupied["2A"]; taken {
		t.Errorf("the station still has seat 2A held by passenger %d", holder)
	}
	alerted := false
	for _, a := range f.Alerts {
		alerted = alerted || a.Code == "upgraded"
	}
	if !alerted {
		t.Error("the move is not recorded on the flight")
	}
	if _, err := s.Upgrade(ctx, testKey, bravo.ID, "C"); !errors.Is(err, ErrNoSeat) {
		t.Errorf("a second upgrade into a cabin of 1 seat: %v", err)
	}
	if _, err := s.Upgrade(ctx, testKey, bravo.ID, "F"); !errors.Is(err, ErrNoSeat) {
		t.Errorf("an upgrade into a cabin that the aircraft does not have: %v", err)
	}
	// ALFA boards in the business seat, and the flight closes.
	if p, err := s.Board(ctx, testKey, alfa.ID); err != nil || p.Seat != "1A" {
		t.Fatalf("ALFA boards: %v", err)
	}
	if _, err := s.Upgrade(ctx, testKey, alfa.ID, "Y"); !errors.Is(err, ErrNotAccepted) {
		t.Errorf("a passenger who has boarded was moved: %v", err)
	}
	if _, err := s.CloseFlight(ctx, testKey, CloseOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upgrade(ctx, testKey, bravo.ID, "C"); !errors.Is(err, ErrFlightClosed) {
		t.Errorf("an upgrade on a closed flight: %v", err)
	}
}
