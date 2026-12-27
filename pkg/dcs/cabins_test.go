package dcs

import (
	"context"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/cabin"
	"github.com/adamf/jetway/pkg/pnl"
)

// four is a departure control whose aircraft has 4 cabins: 1 seat in
// first (1A), 1 in business (2A), 2 in premium economy (3A, 3C) and 2 in
// the main cabin (4A, 4C). PAIR is an aircraft of 2 cabins: 1 seat in
// business (1A) and 4 in the main cabin (2A, 2C, 3A, 3C).
func four(t *testing.T) *Station {
	t.Helper()
	s := station(t, "FOUR")
	base := AircraftType{DOW: 1000, MZFW: 5000, MTOW: 6000, MLW: 5500, RefArm: 5, C: 100, K: 50, LEMAC: 4, MAC: 2, FwdMAC: 10, AftMAC: 90, FuelArm: 5,
		Compartments: []Compartment{{Name: "1", Max: 500, Arm: 4}}, Zones: []Zone{{Name: "OA", FromRow: 1, ToRow: 4, Arm: 5}}}
	big, pair := base, base
	big.Code = "FOUR"
	big.Cabin = CabinLayout{Sections: []Section{
		{Compartment: "F", FromRow: 1, ToRow: 1, Letters: "A"},
		{Compartment: "C", FromRow: 2, ToRow: 2, Letters: "A"},
		{Compartment: "W", FromRow: 3, ToRow: 3, Letters: "AC"},
		{Compartment: "Y", FromRow: 4, ToRow: 4, Letters: "AC"},
	}}
	pair.Code = "PAIR"
	pair.Cabin = CabinLayout{Sections: []Section{
		{Compartment: "C", FromRow: 1, ToRow: 1, Letters: "A"},
		{Compartment: "Y", FromRow: 2, ToRow: 3, Letters: "AC"},
	}}
	s.Fleet = &FleetData{DefaultType: "FOUR", Types: map[string]*AircraftType{"FOUR": &big, "PAIR": &pair}}
	s.Equipment = func(k Key) (Equipment, bool) { return Equipment{Type: "FOUR", Dest: "JFK"}, true }
	return s
}

// fourList is the name list of the tests of 4 cabins: 1 booking in
// first, 2 in business, 1 in premium economy and 3 in the main cabin.
// Business has 1 seat and the main cabin 2, so each is oversold by 1.
func fourList(t *testing.T, s *Station) {
	t.Helper()
	m, err := pnl.Parse(strings.Join([]string{
		"PNL", "BA0117/16DEC LHR PART1",
		"-JFK001F", "1FAYE/FAYMS .L/FFF000",
		"-JFK002J", "1CARL/CARLMR .L/CCC001", "1CORA/CORAMS .L/CCC002",
		"-JFK001W", "1WALT/WALTMR .L/WWW001",
		"-JFK003Y", "1YANN/YANNMR .L/YYY001", "1YVES/YVESMR .L/YYY002", "1YOKO/YOKOMS .L/YYY003",
		"ENDPNL",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyNameList(context.Background(), m); err != nil {
		t.Fatal(err)
	}
}

func TestAnAircraftOfFourCabinsSeatsEachClassInItsCabin(t *testing.T) {
	s := four(t)
	fourList(t, s)
	f := mustFlight(t, s)
	if f.Version != "F1C1W2Y2" {
		t.Errorf("the version is %q, want F1C1W2Y2", f.Version)
	}
	for name, want := range map[string]string{"FAYE": "F", "CARL": "C", "WALT": "W", "YANN": "Y"} {
		if got := named(f, name).Compartment; got != want {
			t.Errorf("%s is booked in cabin %q, want %q", name, got, want)
		}
	}
	// A carrier's own table of classes: T is premium economy.
	own := CabinLayout{Sections: f.Cabin.Layout.Sections, Classes: cabin.Standard().With(cabin.PremiumEconomy, "T")}
	if got := own.instance().CompartmentFor("T"); got != "W" {
		t.Errorf("class T under the carrier's own table sits in %q, want W", got)
	}
	if got := f.Cabin.CompartmentFor("T"); got != "Y" {
		t.Errorf("class T under the standard table sits in %q, want Y", got)
	}
}

// FAYE in first does not come. YANN, YVES, CARL and WALT take the seats
// of their cabins. YOKO comes to a full main cabin and waits, and then
// CORA comes to a full business cabin and waits.
//
// When check-in closes, YOKO has waited longest. The main cabin is full,
// and the nearest cabin in front is premium economy, which has 3C free:
// YOKO moves up to 3C. CORA's nearest cabin in front is first, where 1A
// is free: CORA moves up to 1A. Nobody is denied boarding and nobody
// moves down.
//
// The counts: the main cabin has 3 booked, 3 boarded and 1 of them up.
// Business has 2 booked, 2 boarded and 1 up. Premium economy has 1 and 1.
// First has 1 booked and 1 no-show.
func TestAnOversoldCabinMovesItsPassengerUp(t *testing.T) {
	ctx := context.Background()
	s := four(t)
	fourList(t, s)
	for _, loc := range []string{"YYY001", "YYY002", "CCC001", "WWW001", "YYY003", "CCC002"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
	}
	f := mustFlight(t, s)
	if yoko, cora := named(f, "YOKO"), named(f, "CORA"); !yoko.Claimant() || !cora.Claimant() {
		t.Fatalf("YOKO %+v and CORA %+v; want each to wait with a claim", yoko, cora)
	}
	if _, _, err := s.CloseCheckIn(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	f = mustFlight(t, s)
	yoko, cora := named(f, "YOKO"), named(f, "CORA")
	if yoko.Seat != "3C" || yoko.Compartment != "W" || yoko.UpgradedFrom != "Y" || yoko.DowngradedFrom != "" || yoko.Moved != MoveOversold {
		t.Errorf("YOKO: seat %s in %s, up from %q, down from %q, moved %q; want 3C in W, up from Y, oversold",
			yoko.Seat, yoko.Compartment, yoko.UpgradedFrom, yoko.DowngradedFrom, yoko.Moved)
	}
	if cora.Seat != "1A" || cora.Compartment != "F" || cora.UpgradedFrom != "C" || cora.Moved != MoveOversold || cora.Booked() != "C" {
		t.Errorf("CORA: seat %s in %s, up from %q, moved %q, booked %q; want 1A in F, up from C, oversold",
			cora.Seat, cora.Compartment, cora.UpgradedFrom, cora.Moved, cora.Booked())
	}
	for _, name := range []string{"YANN", "YVES", "YOKO", "CARL", "CORA", "WALT"} {
		if _, err := s.Board(ctx, testKey, named(f, name).ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	cl, err := s.CloseFlight(ctx, testKey, CloseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cl.Denied) != 0 {
		t.Errorf("%d passengers were denied boarding, want 0", len(cl.Denied))
	}
	tally := cl.Flight.Tally()
	for comp, want := range map[string]Tally{
		"Y": {Seats: 2, Booked: 3, Boarded: 3, Up: 1},
		"C": {Seats: 1, Booked: 2, Boarded: 2, Up: 1},
		"W": {Seats: 2, Booked: 1, Boarded: 1},
		"F": {Seats: 1, Booked: 1, NoShows: 1},
	} {
		if got := tally[comp]; got != want {
			t.Errorf("cabin %s: %+v, want %+v", comp, got, want)
		}
	}
	// The load message has the passengers of each cabin as they sit: 1 in
	// first, 1 in business, 2 in premium economy and 2 in the main cabin.
	if ldm := cl.LDM; !strings.Contains(ldm, ".PAX/1/1/2/2.PAD/0/0/0/0") {
		t.Errorf("the load message has no .PAX/1/1/2/2 for the 4 cabins:\n%s", ldm)
	}
}

// FAYE comes, so first is full. CORA comes to a full business cabin and
// waits, and then YOKO comes to a full main cabin and waits.
//
// When check-in closes, CORA has waited longest. Business and first are
// full. The nearest cabin behind is premium economy, which has 3C free:
// CORA moves down to 3C, and the record keeps business as the booked
// cabin. YOKO then finds no free seat in any cabin and is denied
// boarding at the door.
func TestAPassengerMovesDownWhenNoCabinInFrontHasASeat(t *testing.T) {
	ctx := context.Background()
	s := four(t)
	fourList(t, s)
	for _, loc := range []string{"FFF000", "YYY001", "YYY002", "CCC001", "WWW001", "CCC002", "YYY003"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
	}
	if _, _, err := s.CloseCheckIn(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	f := mustFlight(t, s)
	cora, yoko := named(f, "CORA"), named(f, "YOKO")
	if cora.Seat != "3C" || cora.Compartment != "W" || cora.DowngradedFrom != "C" || cora.UpgradedFrom != "" || cora.Moved != MoveOversold || cora.Booked() != "C" {
		t.Errorf("CORA: seat %s in %s, down from %q, up from %q, moved %q; want 3C in W, down from C, oversold",
			cora.Seat, cora.Compartment, cora.DowngradedFrom, cora.UpgradedFrom, cora.Moved)
	}
	if !yoko.Claimant() || yoko.Seat != "" {
		t.Errorf("YOKO: %+v; want still to wait with no seat", yoko)
	}
	for _, name := range []string{"FAYE", "YANN", "YVES", "CARL", "CORA", "WALT"} {
		if _, err := s.Board(ctx, testKey, named(f, name).ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	cl, err := s.CloseFlight(ctx, testKey, CloseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tally := cl.Flight.Tally()
	if got, want := tally["C"], (Tally{Seats: 1, Booked: 2, Boarded: 2, Down: 1}); got != want {
		t.Errorf("business: %+v, want %+v", got, want)
	}
	if got, want := tally["Y"], (Tally{Seats: 2, Booked: 3, Boarded: 2, Denied: 1}); got != want {
		t.Errorf("the main cabin: %+v, want %+v", got, want)
	}
}

// A carrier that moves no passenger down: the station tries the cabins
// in front alone. FAYE comes, so first is full. CORA waits for a seat in
// a full business cabin and has none in front. CORA is not seated in
// premium economy, which has a free seat, and is denied boarding at the
// door.
func TestACarrierThatMovesNoPassengerDown(t *testing.T) {
	ctx := context.Background()
	s := four(t)
	s.OtherCabins = func(_ *Flight, p *Passenger) []string {
		var out []string
		for _, c := range cabin.Others(p.Compartment) {
			if cabin.Higher(c, p.Compartment) {
				out = append(out, c)
			}
		}
		return out
	}
	fourList(t, s)
	for _, loc := range []string{"FFF000", "CCC001", "WWW001", "CCC002"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
	}
	if _, _, err := s.CloseCheckIn(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	f := mustFlight(t, s)
	if cora := named(f, "CORA"); !cora.Claimant() || cora.Seat != "" || cora.DowngradedFrom != "" {
		t.Fatalf("CORA: %+v; want still to wait with no seat", cora)
	}
	for _, name := range []string{"FAYE", "CARL", "WALT"} {
		if _, err := s.Board(ctx, testKey, named(f, name).ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	cl, err := s.CloseFlight(ctx, testKey, CloseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cl.Flight.Tally()["C"], (Tally{Seats: 1, Booked: 2, Boarded: 1, Denied: 1}); got != want {
		t.Errorf("business: %+v, want %+v", got, want)
	}
}

// An upgrade has its cause on the record. WALT in premium economy buys
// the free seat in business after check-in closes: the record has the
// booked cabin and "paid". A second move, back to premium economy,
// clears the record of the move.
func TestAnUpgradeHasItsCause(t *testing.T) {
	ctx := context.Background()
	s := four(t)
	fourList(t, s)
	for _, loc := range []string{"WWW001", "YYY001"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.CloseCheckIn(ctx, testKey); err != nil {
		t.Fatal(err)
	}
	f := mustFlight(t, s)
	walt, yann := named(f, "WALT"), named(f, "YANN")
	up, err := s.UpgradeFor(ctx, testKey, walt.ID, "C", MovePaid)
	if err != nil {
		t.Fatal(err)
	}
	if up.Seat != "2A" || up.Compartment != "C" || up.UpgradedFrom != "W" || up.Moved != MovePaid {
		t.Errorf("WALT: seat %s in %s, up from %q, moved %q; want 2A in C, up from W, paid", up.Seat, up.Compartment, up.UpgradedFrom, up.Moved)
	}
	given, err := s.UpgradeFor(ctx, testKey, yann.ID, "W", MoveStanding)
	if err != nil {
		t.Fatal(err)
	}
	if given.Compartment != "W" || given.UpgradedFrom != "Y" || given.Moved != MoveStanding {
		t.Errorf("YANN: in %s, up from %q, moved %q; want W, up from Y, standing", given.Compartment, given.UpgradedFrom, given.Moved)
	}
	back, err := s.Upgrade(ctx, testKey, walt.ID, "W")
	if err != nil {
		t.Fatal(err)
	}
	if back.Compartment != "W" || back.UpgradedFrom != "" || back.DowngradedFrom != "" || back.Moved != "" {
		t.Errorf("WALT back in the booked cabin: in %s, up from %q, down from %q, moved %q; want no record of a move",
			back.Compartment, back.UpgradedFrom, back.DowngradedFrom, back.Moved)
	}
}

// An aircraft of 2 cabins takes the flight of the aircraft of 4. FAYE in
// first, WALT in premium economy and YANN in the main cabin are accepted.
// The new aircraft has business and the main cabin. FAYE sits in
// business, the nearest cabin behind first. WALT sits in the main cabin,
// the nearest behind premium economy, and not in business. Each record
// keeps the booked cabin and the cause.
func TestASmallerAircraftSeatsACabinThatItHasNot(t *testing.T) {
	ctx := context.Background()
	s := four(t)
	fourList(t, s)
	for _, loc := range []string{"FFF000", "WWW001", "YYY001"} {
		if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: loc}); err != nil {
			t.Fatal(err)
		}
	}
	ch, err := s.ChangeEquipment(ctx, testKey, Equipment{Type: "PAIR"})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Flight.Version != "C1Y4" || len(ch.Displaced) != 0 {
		t.Fatalf("the change: version %q, %d displaced; want C1Y4 and 0", ch.Flight.Version, len(ch.Displaced))
	}
	faye, walt, yann := named(ch.Flight, "FAYE"), named(ch.Flight, "WALT"), named(ch.Flight, "YANN")
	if faye.Seat != "1A" || faye.Compartment != "C" || faye.DowngradedFrom != "F" || faye.Moved != MoveEquipment {
		t.Errorf("FAYE: seat %s in %s, down from %q, moved %q; want 1A in C, down from F, equipment", faye.Seat, faye.Compartment, faye.DowngradedFrom, faye.Moved)
	}
	if walt.Compartment != "Y" || walt.DowngradedFrom != "W" || walt.Moved != MoveEquipment {
		t.Errorf("WALT: in %s, down from %q, moved %q; want Y, down from W, equipment", walt.Compartment, walt.DowngradedFrom, walt.Moved)
	}
	if yann.Compartment != "Y" || yann.DowngradedFrom != "" || yann.UpgradedFrom != "" || yann.Moved != "" {
		t.Errorf("YANN: in %s, down from %q, up from %q, moved %q; want Y and no move", yann.Compartment, yann.DowngradedFrom, yann.UpgradedFrom, yann.Moved)
	}
	// WALT alone is accepted, and business on the new aircraft has a free
	// seat. WALT still sits in the main cabin: a passenger of a cabin
	// that the aircraft has not is seated behind that cabin, and not in
	// front of it.
	s = four(t)
	fourList(t, s)
	if _, err := s.Accept(ctx, testKey, AcceptRequest{Locator: "WWW001"}); err != nil {
		t.Fatal(err)
	}
	if ch, err = s.ChangeEquipment(ctx, testKey, Equipment{Type: "PAIR"}); err != nil {
		t.Fatal(err)
	}
	if walt = named(ch.Flight, "WALT"); walt.Compartment != "Y" || walt.DowngradedFrom != "W" || ch.Flight.Cabin.Free("C") != 1 {
		t.Errorf("WALT alone: in %s, down from %q, with %d free seats in business; want Y, down from W, and 1", walt.Compartment, walt.DowngradedFrom, ch.Flight.Cabin.Free("C"))
	}
}
