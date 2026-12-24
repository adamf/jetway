package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
)

// moveSecondLeg drops the record's second segment by a schedule change and
// sells BA0999 in its place as segment 3.
func moveSecondLeg(t *testing.T, gw *Gateway, locator string) {
	t.Helper()
	ctx := context.Background()
	rec, err := gw.Store.GetPNR(ctx, locator)
	if err != nil {
		t.Fatal(err)
	}
	gone := rec.Segments[1]
	rec.Segments[1].Status = "XX"
	gone.Ref, gone.FlightNum, gone.Status = 3, "0999", "HK"
	rec.Segments = append(rec.Segments, gone)
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
}

// covered is the segments of each document's coupons with their statuses,
// document by document: "1F 2E, 3O" is a document with a flown coupon for
// segment 1 and an exchanged coupon for segment 2, and a second document
// with an open coupon for segment 3.
func covered(t *testing.T, gw *Gateway, locator string) string {
	t.Helper()
	rec, err := gw.Store.GetPNR(context.Background(), locator)
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for i, tk := range rec.Tickets {
		if i > 0 {
			out += ", "
		}
		for j, c := range tk.Coupons {
			if j > 0 {
				out += " "
			}
			out += string(rune('0'+c.SegmentRef)) + string(c.Status)
		}
	}
	return out
}

// An exchange leaves a coupon that is not open, and gives its segment no
// coupon in the new document. The passenger has a ticket with coupon 1
// for AA0050 and coupon 2 for BA0117. AA reports that the passenger flew
// the first flight: coupon 1 is flown. The second flight is dropped and
// BA0999 is sold in its place.
//
// The exchange marks coupon 2 exchanged, and the new document has 1
// coupon, for BA0999: "1F 2E, 3O". Until v0.1.NEXT the new document had 2
// coupons, 1 of them an open coupon for the flight that the passenger had
// flown: "1F 2E, 1O 3O".
func TestAnExchangeLeavesAFlownLegOnTheOldDocument(t *testing.T) {
	gw, _ := ticketControlNode(t)
	ctx := context.Background()
	rec := ticketedInterline(t, gw, "EXC002")
	if _, err := gw.Ingest(ctx, "AA", tkcreq(t, rec.Tickets[0].Number, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	moveSecondLeg(t, gw, "EXC002")
	after, err := gw.Exchange(ctx, "EXC002", ExchangeOptions{By: "irops", Reason: "schedule change"})
	if err != nil {
		t.Fatal(err)
	}
	if got := covered(t, gw, "EXC002"); got != "1F 2E, 3O" {
		t.Errorf("after the exchange the documents cover %q, want %q", got, "1F 2E, 3O")
	}
	if n := after.Tickets[1]; n.ExchangedFrom == nil || *n.ExchangedFrom != rec.Tickets[0].Number || n.Coupons[0].Number != 1 {
		t.Errorf("the new document: %+v, want coupon 1 in exchange for %s", n, rec.Tickets[0].Number)
	}
	// With nothing new, a second exchange reissues the open coupon of the
	// new document, and the flown leg stays where it is.
	if _, err := gw.Exchange(ctx, "EXC002", ExchangeOptions{By: "adam"}); err != nil {
		t.Fatal(err)
	}
	if got := covered(t, gw, "EXC002"); got != "1F 2E, 3E, 3O" {
		t.Errorf("after the second exchange the documents cover %q, want %q", got, "1F 2E, 3E, 3O")
	}
}

// A passenger who has an open coupon and no segment to reissue it over is
// not exchanged. The passenger flew the first flight, the second flight is
// cancelled, and no flight is sold in its place. The open coupon of the
// cancelled flight stays open: it can be refunded.
func TestAnExchangeWithNoSegmentToReissueOverChangesNothing(t *testing.T) {
	gw, _ := ticketControlNode(t)
	ctx := context.Background()
	rec := ticketedInterline(t, gw, "EXC003")
	if _, err := gw.Ingest(ctx, "AA", tkcreq(t, rec.Tickets[0].Number, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	held, _ := gw.Store.GetPNR(ctx, "EXC003")
	held.Segments[1].Status = "XX"
	if err := gw.Store.UpdatePNR(ctx, held, held.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Exchange(ctx, "EXC003", ExchangeOptions{By: "irops"}); !errors.Is(err, ErrNothingToExchange) {
		t.Errorf("an exchange over no segment: %v, want nothing to exchange", err)
	}
	if got := covered(t, gw, "EXC003"); got != "1F 2O" {
		t.Errorf("the documents cover %q, want 1F 2O: the open coupon is not exchanged", got)
	}
}

// Each passenger's new document covers what that passenger has no standing
// coupon for. 2 passengers hold the 2 flights. ADAM flew the first and BETH
// did not: her coupon 1 is open. The second flight is moved.
//
// ADAM's old document is "1F 2E" and his new one "3O". BETH's old document
// is "1E 2E" and her new one "1O 3O".
//
// A refunded coupon stands too: CARL has the money back for the second
// flight, and his new document has no coupon for it. An EMD is no flight
// document: its refunded coupon for flight 1 does not stand for CARL's
// flight coupon, which is reissued.
func TestAnExchangeIsOfEachPassengersOwnCoupons(t *testing.T) {
	gw, _ := ticketControlNode(t)
	ctx := context.Background()
	rec := interlineRecord(t, gw, "EXC004")
	rec.Passengers = append(rec.Passengers, pnr.Passenger{Ref: 2, Surname: "FLETCHER", Given: "BETH"})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	issued, err := gw.IssueTickets(ctx, "EXC004", IssueOptions{AirlineCode: "125", IssuedBy: "adam"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Ingest(ctx, "AA", tkcreq(t, issued.Tickets[0].Number, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatal(err)
	}
	moveSecondLeg(t, gw, "EXC004")
	if _, err := gw.Exchange(ctx, "EXC004", ExchangeOptions{By: "irops"}); err != nil {
		t.Fatal(err)
	}
	if got := covered(t, gw, "EXC004"); got != "1F 2E, 1E 2E, 3O, 1O 3O" {
		t.Errorf("the documents cover %q, want %q", got, "1F 2E, 1E 2E, 3O, 1O 3O")
	}
	// A coupon that was exchanged before does not stand: a second
	// exchange reissues BETH's open coupon for flight 1 again.
	if _, err := gw.Exchange(ctx, "EXC004", ExchangeOptions{By: "adam"}); err != nil {
		t.Fatal(err)
	}
	if got, want := covered(t, gw, "EXC004"), "1F 2E, 1E 2E, 3E, 1E 3E, 3O, 1O 3O"; got != want {
		t.Errorf("after a second exchange the documents cover %q, want %q", got, want)
	}

	carl := interlineRecord(t, gw, "EXC005")
	number := pnr.TicketNumber{AirlineCode: "125", Serial: "7000000001"}
	carl.Tickets = []pnr.Ticket{
		{Number: number, PaxRef: 1, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}, {Number: 2, SegmentRef: 2, Status: pnr.CouponRefunded}}},
		{Number: pnr.TicketNumber{AirlineCode: "125", Serial: "7000000002"}, Type: pnr.DocEMDA, PaxRef: 1,
			Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponRefunded}}},
	}
	if err := gw.Store.UpdatePNR(ctx, carl, carl.Version, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := gw.Exchange(ctx, "EXC005", ExchangeOptions{By: "adam"}); err != nil {
		t.Fatal(err)
	}
	if got := covered(t, gw, "EXC005"); got != "1E 2R, 1R, 1O" {
		t.Errorf("CARL's documents cover %q, want %q", got, "1E 2R, 1R, 1O")
	}
}

// After a schedule change reprotects a passenger, the ticket is reissued
// over the live itinerary: the old document's open coupons are exchanged,
// the new document names the old one, a lifted coupon stays where it was,
// and the record reads ticketed again.
func TestExchangeReissuesOverTheLiveItinerary(t *testing.T) {
	gw, _ := cancelNode(t)
	ctx := context.Background()
	interlineRecord(t, gw, "EXC001")
	if _, err := gw.Exchange(ctx, "EXC001", ExchangeOptions{By: "adam"}); !errors.Is(err, ErrNothingToExchange) {
		t.Fatalf("exchange before ticketing: %v", err)
	}
	if _, err := gw.IssueTickets(ctx, "EXC001", IssueOptions{AirlineCode: "125", IssuedBy: "adam"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := gw.Store.GetPNR(ctx, "EXC001")
	old := rec.Tickets[0].Number
	// The second segment is dropped by a schedule change and a new one sold.
	rec.Segments[1].Status = "XX"
	rec.Segments = append(rec.Segments, pnr.Segment{Ref: 3, Type: pnr.SegmentAir, Carrier: rec.Segments[1].Carrier, FlightNum: "0999", Class: "Y",
		Depart: rec.Segments[1].Depart, WireDate: rec.Segments[1].WireDate, Board: rec.Segments[1].Board, Off: rec.Segments[1].Off, Status: "HK", Seats: 1})
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	if rec.Ticketed() {
		t.Fatal("a record whose new segment has no coupon is not ticketed")
	}
	after, err := gw.Exchange(ctx, "EXC001", ExchangeOptions{By: "irops", Reason: "schedule change"})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tickets) != 2 {
		t.Fatalf("tickets after exchange: %+v", after.Tickets)
	}
	oldT, newT := after.Tickets[0], after.Tickets[1]
	for _, c := range oldT.Coupons {
		if c.Status != pnr.CouponExchanged {
			t.Errorf("old coupon %d is %s, want exchanged", c.Number, c.Status)
		}
	}
	if newT.ExchangedFrom == nil || *newT.ExchangedFrom != old || newT.Number == old {
		t.Errorf("new document names the old: %+v", newT)
	}
	covers := map[int]bool{}
	for _, c := range newT.Coupons {
		covers[c.SegmentRef] = c.Status == pnr.CouponOpen
	}
	if !covers[1] || !covers[3] || covers[2] {
		t.Errorf("new coupons cover the live itinerary: %+v", newT.Coupons)
	}
	if !after.Ticketed() {
		t.Error("the record reads ticketed again")
	}
	// Exchanging again with nothing new does the same to the new document.
	if _, err := gw.Exchange(ctx, "EXC001", ExchangeOptions{By: "adam", Reason: "again"}); err != nil {
		t.Errorf("a second exchange: %v", err)
	}
	final, _ := gw.Store.GetPNR(ctx, "EXC001")
	if len(final.Tickets) != 3 || final.Tickets[2].ExchangedFrom == nil || *final.Tickets[2].ExchangedFrom != newT.Number {
		t.Errorf("chain of exchanges: %d tickets", len(final.Tickets))
	}
}
