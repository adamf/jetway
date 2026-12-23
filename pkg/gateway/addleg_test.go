package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// A leg that is added to a booking the carrier already holds is filed on
// the carrier's record of that booking. The passenger holds BA0175, is
// moved to BA0179, and BA0175 is cancelled.
//
// Until 23 December 2026 the request for the added leg carried the
// sender's locator and not the carrier's, which the sender had from the
// first reply. A request may create a record, so the carrier opened a
// second record for BA0179 and answered with its locator. The sender
// filed that as the carrier's locator. The cancellation of BA0175 then
// named the second record, which never held BA0175: the carrier logged
// an unknown segment and the seat on BA0175 stayed sold. A distribution
// system that moved a passenger off a cancelled flight left that
// passenger counted on the flight at the airline.
//
// The carrier has 1 record at the end, with BA0175 cancelled and BA0179
// held, the sender knows it by the locator it had from the start, and
// the inventory is given the seat on BA0175 back. In both dialects.
func TestAnAddedLegIsFiledOnTheCarriersOwnRecord(t *testing.T) {
	for _, format := range []store.Format{store.FormatTypeB, store.FormatEDIFACT} {
		ctx := context.Background()
		gds, air := wire(t, "BA", format)
		inv := &releasing{Inventory: air.gw.Responder.(*Inventory)}
		air.gw.Responder = inv
		res, err := gds.gw.Book(ctx, booking("Y", 1))
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		loc := res.PNR.RecordLocator
		rec, _ := gds.st.GetPNR(ctx, loc)
		first, ok := rec.LocatorFor("BA")
		if !ok || rec.Segments[0].Status != "HK" {
			t.Fatalf("%s: the booking is not confirmed with the carrier's locator: %+v", format, rec)
		}
		date := pnr.FormatDate(time.Now().UTC().AddDate(0, 0, 30))
		if _, err := gds.gw.AddSegment(ctx, loc, BookingSegment{Carrier: "BA", FlightNum: "0179", Class: "Y", Date: date, Board: "LHR", Off: "JFK", Seats: 1}, "test", "rebooked"); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		rec, _ = gds.st.GetPNR(ctx, loc)
		if now, _ := rec.LocatorFor("BA"); now != first {
			t.Errorf("%s: the sender knows the carrier's record as %s after the leg was added, and knew it as %s", format, now, first)
		}
		// The carrier's answer is about the leg that was asked for. Its
		// record holds BA0175 too, and the answer must not speak of it:
		// the EDIFACT response once answered every segment of the record,
		// NO for each that nobody had decided, and the sender then read
		// its confirmed seat on BA0175 as refused.
		for _, s := range rec.Segments {
			if s.Status != "HK" {
				t.Errorf("%s: after the leg was added the sender holds %s, want both legs confirmed", format, s.Describe())
			}
		}
		if _, err := gds.gw.Cancel(ctx, loc, CancelOptions{Segments: []int{1}, By: "test"}); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		recs, _ := air.st.ListPNRs(ctx, 10)
		if len(recs) != 1 {
			t.Fatalf("%s: the carrier holds %d records for 1 booking", format, len(recs))
		}
		got := map[string]string{}
		for _, s := range recs[0].Segments {
			got[s.FlightNum] = s.Status
		}
		if len(got) != 2 || got["0175"] != "XX" || got["0179"] != "HK" {
			t.Errorf("%s: the carrier's record holds %v, want BA0175 cancelled and BA0179 held", format, got)
		}
		if len(inv.back) != 1 || inv.back[0].FlightNum != "0175" {
			t.Errorf("%s: the inventory was given back %+v, want the seat on BA0175", format, inv.back)
		}
		// The sender's record says the same.
		rec, _ = gds.st.GetPNR(ctx, loc)
		theirs := map[string]string{}
		for _, s := range rec.Segments {
			theirs[s.FlightNum] = s.Status
		}
		if len(theirs) != 2 || theirs["0175"] != "XX" || theirs["0179"] != "HK" {
			t.Errorf("%s: the sender's record holds %v, want BA0175 cancelled and BA0179 held", format, theirs)
		}
	}
}
