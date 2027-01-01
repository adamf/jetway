package gateway

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/queue"
	"github.com/adamf/jetway/pkg/store"
)

// dividedCarrier is the gateway of the carrier AA, with an EDIFACT link to the
// system 1J that sells its flights.
func dividedCarrier(t *testing.T) *Gateway {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := New(Identity{Designator: "AA", TTYAddress: "DFWRMAA", Name: "AA"}, st, NewBus(100), log, []byte("secret"))
	gw.Queues = &queue.Manager{Store: st, Log: log}
	gw.AddPeer(&Peer{Name: "1J", Carrier: "1J", Format: store.FormatEDIFACT, TTYAddress: "LONRM1J"})
	gw.Sender = newSentTo().sender()
	return gw
}

// seatsHeld is the seats that live segments of a book hold on a flight, and
// the records of the book.
func seatsHeld(t *testing.T, gw *Gateway, carrier, flight, wireDate string) (seats, records int) {
	t.Helper()
	ctx := context.Background()
	rows, err := gw.Store.SoldSeats(ctx, carrier, wireDate)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.FlightNum == strings.TrimLeft(flight, "0") && r.Status == "HK" {
			seats += r.Seats
		}
	}
	if err := gw.Store.(store.Exporter).ExportPNRs(ctx, func(*pnr.PNR) error { records++; return nil }); err != nil {
		t.Fatal(err)
	}
	return seats, records
}

// A carrier that hears of a division divides its own record, and each
// passenger keeps a seat in a booking.
//
// The system 1J holds SPL010: PAX/A, PAX/B and PAX/C on AA0050 of 15DEC
// from DFW, 3 seats. AA holds the same party as its record AA1234, with 3
// seats. 1J divides PAX/C off and advises AA. AA then has 2 records: AA1234
// with PAX/A and PAX/B and 2 seats, and a new record with PAX/C and 1 seat,
// which is divided from AA1234 and has the locator of 1J's new record. The
// book holds 3 seats on the flight, as before. The advisory a second time
// is a duplicate and changes nothing.
//
// Until v0.1.147 AA applied the advisory as a request: its 1 record had the
// segment with 1 seat, and 2 passengers had no seat in a booking.
func TestACarrierDividesItsRecordWhenASystemDividesIts(t *testing.T) {
	ctx := context.Background()
	seller, sent := cancelNode(t)
	partyRecord(t, seller, "SPL010", 3)
	aa := dividedCarrier(t)
	now := time.Now().UTC()
	own := &pnr.PNR{
		RecordLocator: "AA1234", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Origin: pnr.Origin{Party: "1J", Channel: "edifact"},
		Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "AA", FlightNum: "0050", Class: "Y",
			Board: "DFW", Off: "LHR", Status: "HK", Seats: 3, WireDate: "15DEC", Depart: now.AddDate(0, 1, 0)}},
		Locators: []pnr.ExternalLocator{{Owner: "1J", Value: "SPL010"}},
	}
	for i, given := range []string{"A", "B", "C"} {
		own.Passengers = append(own.Passengers, pnr.Passenger{Ref: i + 1, Surname: "PAX", Given: given})
	}
	if err := aa.Store.CreatePNR(ctx, own, nil); err != nil {
		t.Fatal(err)
	}
	if seats, records := seatsHeld(t, aa, "AA", "0050", "15DEC"); seats != 3 || records != 1 {
		t.Fatalf("before the division AA holds %d seats in %d records, want 3 in 1", seats, records)
	}

	res, err := seller.Split(ctx, SplitRequest{Locator: "SPL010", Passengers: []int{3}, By: "test"})
	if err != nil {
		t.Fatalf("Split: %v", err)
	}
	if len(sent.msgs["AA"]) == 0 {
		t.Fatal("1J sent AA no advisory")
	}
	advisory := sent.msgs["AA"][len(sent.msgs["AA"])-1]
	got, err := aa.Ingest(ctx, "1J", advisory)
	if err != nil || got.Status != store.StatusApplied {
		t.Fatalf("the advisory: %+v, %v; want it applied", got, err)
	}
	if seats, records := seatsHeld(t, aa, "AA", "0050", "15DEC"); seats != 3 || records != 2 {
		t.Fatalf("after the advisory AA holds %d seats in %d records, want 3 in 2", seats, records)
	}
	// The same interchange a second time is a duplicate.
	if again, err := aa.Ingest(ctx, "1J", advisory); err != nil || !again.Duplicate {
		t.Errorf("the advisory a second time: %+v, %v; want a duplicate", again, err)
	}
	if seats, records := seatsHeld(t, aa, "AA", "0050", "15DEC"); seats != 3 || records != 2 {
		t.Errorf("after the advisory a second time AA holds %d seats in %d records, want 3 in 2", seats, records)
	}
	parent, err := aa.Store.GetPNR(ctx, "AA1234")
	if err != nil {
		t.Fatal(err)
	}
	if len(parent.Passengers) != 2 || parent.Passengers[0].Given != "A" || parent.Passengers[1].Given != "B" || parent.Segments[0].Seats != 2 || parent.Segments[0].Status != "HK" {
		t.Errorf("AA1234 has the passengers %+v and the segment %+v; want PAX/A and PAX/B with 2 seats, HK", parent.Passengers, parent.Segments[0])
	}
	if loc, _ := parent.LocatorFor("1J"); loc != "SPL010" {
		t.Errorf("AA1234 has the locator %q of 1J, want SPL010", loc)
	}
	child, err := aa.Store.FindPNRByExternalLocator(ctx, "1J", res.Child.RecordLocator)
	if err != nil || child == nil {
		t.Fatalf("AA has no record with the locator %s of 1J's new record: %v", res.Child.RecordLocator, err)
	}
	if len(child.Passengers) != 1 || child.Passengers[0].Given != "C" || len(child.Segments) != 1 || child.Segments[0].Seats != 1 || child.Segments[0].Status != "HK" || child.SplitFrom != "AA1234" || child.RecordLocator == "AA1234" {
		t.Errorf("the new record %s, divided from %q, has the passengers %+v and the segments %+v; want PAX/C with 1 seat, HK, divided from AA1234", child.RecordLocator, child.SplitFrom, child.Passengers, child.Segments)
	}
}

// An advisory that names a passenger whom the record does not have is
// refused, and the record is as it was.
func TestADivisionOfAPassengerWhoIsNotInTheRecordIsRefused(t *testing.T) {
	ctx := context.Background()
	seller, sent := cancelNode(t)
	partyRecord(t, seller, "SPL011", 3)
	aa := dividedCarrier(t)
	now := time.Now().UTC()
	own := &pnr.PNR{
		RecordLocator: "AA1235", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Origin:     pnr.Origin{Party: "1J", Channel: "edifact"},
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "PAX", Given: "A"}, {Ref: 2, Surname: "PAX", Given: "B"}, {Ref: 3, Surname: "OTHER", Given: "C"}},
		Segments: []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "AA", FlightNum: "0050", Class: "Y",
			Board: "DFW", Off: "LHR", Status: "HK", Seats: 3, WireDate: "15DEC", Depart: now.AddDate(0, 1, 0)}},
		Locators: []pnr.ExternalLocator{{Owner: "1J", Value: "SPL011"}},
	}
	if err := aa.Store.CreatePNR(ctx, own, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := seller.Split(ctx, SplitRequest{Locator: "SPL011", Passengers: []int{3}, By: "test"}); err != nil {
		t.Fatalf("Split: %v", err)
	}
	advisory := sent.msgs["AA"][len(sent.msgs["AA"])-1]
	if got, err := aa.Ingest(ctx, "1J", advisory); err == nil && got.Status == store.StatusApplied {
		t.Errorf("an advisory about PAX/C was applied to a record with no such passenger: %+v", got)
	}
	if seats, records := seatsHeld(t, aa, "AA", "0050", "15DEC"); seats != 3 || records != 1 {
		t.Errorf("after the refused advisory AA holds %d seats in %d records, want 3 in 1", seats, records)
	}
}
