package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// A refund turns the open coupons of a record's tickets to refunded and
// dates the document; a coupon already lifted keeps its value used; a
// second refund finds nothing; an unticketed record has nothing to refund.
func TestRefundTurnsOpenCouponsAndLeavesUsedOnes(t *testing.T) {
	gw, _ := cancelNode(t)
	ctx := context.Background()
	interlineRecord(t, gw, "RFD001")
	if _, err := gw.Refund(ctx, "RFD001", RefundOptions{By: "adam", Reason: "plans changed"}); !errors.Is(err, ErrNothingToRefund) {
		t.Fatalf("refund before ticketing: %v", err)
	}
	if _, err := gw.IssueTickets(ctx, "RFD001", IssueOptions{AirlineCode: "125", IssuedBy: "adam"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := gw.Store.GetPNR(ctx, "RFD001")
	if len(rec.Tickets) == 0 || len(rec.Tickets[0].Coupons) < 2 {
		t.Fatalf("test record: %+v", rec.Tickets)
	}
	// The outbound was flown.
	rec.Tickets[0].Coupons[0].Status = pnr.CouponLifted
	if err := gw.Store.UpdatePNR(ctx, rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
	after, err := gw.Refund(ctx, "RFD001", RefundOptions{By: "adam", Reason: "plans changed"})
	if err != nil {
		t.Fatal(err)
	}
	tk := after.Tickets[0]
	if tk.RefundedAt == nil || tk.Coupons[0].Status != pnr.CouponLifted || tk.Coupons[1].Status != pnr.CouponRefunded {
		t.Errorf("after refund: %+v", tk)
	}
	if !tk.Refunded() {
		t.Error("a document with no open coupon and a refund date is refunded")
	}
	events, _ := gw.Store.Events(ctx, after.ID)
	found := false
	for _, e := range events {
		if e.Type == "refund" && e.Actor == "adam" {
			found = true
		}
	}
	if !found {
		t.Errorf("no refund event: %+v", events)
	}
	if _, err := gw.Refund(ctx, "RFD001", RefundOptions{By: "adam"}); !errors.Is(err, ErrNothingToRefund) {
		t.Errorf("a second refund: %v", err)
	}
	if _, err := gw.Refund(ctx, "NOPE00", RefundOptions{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown record: %v", err)
	}
}

// A refund can name the segments whose coupons it is of. The record has a
// ticket with 2 coupons: DFW to LHR, and LHR to JFK. The passenger flew
// the first leg, and no departure control lifted its coupon: it is open.
// The second leg is cancelled, and the passenger asks for the money back.
//
// The refund of segment 2 refunds coupon 2 and leaves coupon 1 open. The
// document has a refund date, and is not refunded as a whole. The same
// refund a second time finds nothing, and so does a refund of a segment
// that the record does not have. A refund that names no segment then
// refunds the coupon that is left.
func TestARefundOfNamedSegmentsLeavesTheOtherCoupons(t *testing.T) {
	gw, _ := cancelNode(t)
	ctx := context.Background()
	interlineRecord(t, gw, "RFD002")
	if _, err := gw.IssueTickets(ctx, "RFD002", IssueOptions{AirlineCode: "125", IssuedBy: "adam"}); err != nil {
		t.Fatal(err)
	}
	after, err := gw.Refund(ctx, "RFD002", RefundOptions{By: "adam", Reason: "the flight was cancelled", Segments: []int{2}})
	if err != nil {
		t.Fatal(err)
	}
	tk := after.Tickets[0]
	if len(tk.Coupons) != 2 || tk.Coupons[0].SegmentRef != 1 || tk.Coupons[0].Status != pnr.CouponOpen || tk.Coupons[1].Status != pnr.CouponRefunded {
		t.Fatalf("after the refund of segment 2: %+v\nwant coupon 1 open and coupon 2 refunded", tk.Coupons)
	}
	if tk.RefundedAt == nil || tk.Refunded() {
		t.Errorf("the document has the refund date %v and is refunded as a whole %v: want a date, and false", tk.RefundedAt, tk.Refunded())
	}
	events, _ := gw.Store.Events(ctx, after.ID)
	detail := ""
	for _, e := range events {
		if e.Type == "refund" {
			detail = e.Detail
		}
	}
	if want := tk.Number.String() + " refunded over 1 coupon(s): the flight was cancelled"; detail != want {
		t.Errorf("the event says %q, want %q", detail, want)
	}
	for _, refs := range [][]int{{2}, {7}} {
		if _, err := gw.Refund(ctx, "RFD002", RefundOptions{By: "adam", Segments: refs}); !errors.Is(err, ErrNothingToRefund) {
			t.Errorf("a refund of the segments %v after that: %v, want nothing to refund", refs, err)
		}
	}
	if rec, _ := gw.Store.GetPNR(ctx, "RFD002"); rec.Tickets[0].Coupons[0].Status != pnr.CouponOpen {
		t.Errorf("coupon 1 after the refunds that found nothing: %+v", rec.Tickets[0].Coupons[0])
	}
	if after, err = gw.Refund(ctx, "RFD002", RefundOptions{By: "adam"}); err != nil || after.Tickets[0].Coupons[0].Status != pnr.CouponRefunded || !after.Tickets[0].Refunded() {
		t.Errorf("a refund that names no segment: %v %+v\nwant the coupon that was left refunded", err, after)
	}
}
