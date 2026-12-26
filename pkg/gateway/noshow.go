package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/telemetry"
)

// A passenger who does not come.
//
// A flight leaves, and a booked passenger did not check in or did not
// board. Until v0.1.NEXT the record stayed as it was: each coupon was open,
// and the passenger held the seats of the later flights of the booking.
//
// A carrier's tariff says what the carrier does. The tariff rule that the
// Canadian Transportation Agency quotes in its Decision No. 136-C-A-2021
// reads: "If a passenger fails to occupy space which has been reserved for
// him/her, the carrier will cancel all other reservations held by such
// passenger for continuing or return space." Delta's page for agents on
// its no-show policy says that the unused coupons of such a ticket get the
// status SUSP, and that a coupon at that status has no further value. The
// status is S (suspended) in the list of IATA's guide (pkg/pnr).
//
// NoShow is that process for 1 record and 1 flight. It is the work of the
// carrier's reservation system, after the carrier's departure control says
// who did not come. docs/protocols.md gives the pages.

// NoShowRequest names the passengers of 1 record who did not come for 1
// flight.
type NoShowRequest struct {
	Locator string
	// Flight is the flight that left, as departure control names it.
	Flight dcs.Key
	// Documents are the ticket numbers of the passengers who did not come,
	// as departure control has them from its name list (CouponChange).
	// A text that is no ticket number is a passenger for whom departure
	// control has none: the passenger is counted, and the outcome has the
	// refusal.
	Documents []string
	// Passengers is how many passengers of the record did not come. A
	// passenger of a record with no ticket has no document, and is counted
	// here. 0 is the number of the documents.
	Passengers int
}

// NoShowOptions say what the carrier does with a passenger who did not
// come.
type NoShowOptions struct {
	By     string
	Reason string
	// Keep leaves the later segments of the record as they are. The
	// coupon of the flight that left is changed, and no other.
	Keep bool
	// Refund says the fare has a refund, and the passenger has it back:
	// each unused coupon is refunded (R), and the document is dated as
	// Refund dates it. Without it each unused coupon is suspended (S), and
	// the carrier keeps the fare.
	Refund bool
	// Departed, when set, says the flight of a segment has left. Such a
	// later segment is not cancelled: its seat cannot be sold again.
	Departed func(s pnr.Segment) bool
}

// NoShowResult is what NoShow did.
type NoShowResult struct {
	Record *pnr.PNR
	// Whole says no passenger of the record came. The later segments are
	// cancelled for such a record, and for no other: a record of 3
	// passengers of whom 1 did not come is not divided here, and its later
	// segments stand for the 3.
	Whole bool
	// Cancelled is the later segments that were cancelled, each as it was
	// held.
	Cancelled []pnr.Segment
	// Coupons is each coupon that was to change: the coupon of the flight
	// that left, and the coupons of the cancelled segments. Changed is
	// those of them that have the new status.
	Coupons []CouponOutcome
	Changed int
	// Notified is the carriers that were told of a cancelled segment that
	// they fly, and Unreachable those that could not be told.
	Notified    []string
	Unreachable []string
}

// NoShow records that passengers of a record did not come for a flight
// that left, and does what the carrier's rule says.
//
// The coupon of each named document for the flight is suspended (S), or
// refunded (R) when the fare has a refund. When no passenger of the record
// came, each later segment of the record is cancelled, unless the options
// keep them: a seat of this node's own carrier goes back to its inventory,
// and a carrier that flies a later segment is sent the cancellation, as
// Cancel sends it. The coupons of the named documents for the cancelled
// segments get the status of the first. A later segment whose flight has
// left is not cancelled.
//
// A document that another party issued is not changed: its coupons are
// that party's to suspend. A coupon that is not open is not refunded, and
// a final coupon is not suspended: the outcome has the reason.
//
// The record is written once, with 1 event for the passengers and 1 for
// each cancelled segment, and the bus has 1 pnr event. A call that changes
// nothing writes nothing.
func (g *Gateway) NoShow(ctx context.Context, req NoShowRequest, opts NoShowOptions) (*NoShowResult, error) {
	ctx, span := telemetry.Start(ctx, "jetway.noshow", telemetry.AttrLocator.String(req.Locator))
	defer span.End()
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, req.Locator)
		if err != nil {
			telemetry.Fail(span, err)
			return nil, err
		}
		at := missedSegment(rec, req.Flight)
		if at < 0 {
			return nil, ErrNotOnFlight
		}
		missed := rec.Segments[at]
		now := g.now()
		expected := rec.Version
		res := &NoShowResult{Record: rec}

		absent := req.Passengers
		if absent == 0 {
			absent = len(req.Documents)
		}
		if absent == 0 {
			// Nobody is named and nobody is counted: each passenger came.
			return res, nil
		}
		// A record with no name yet holds the seats of its segment.
		booked := len(rec.Passengers)
		if booked == 0 {
			booked = missed.Seats
		}
		res.Whole = absent >= booked

		// The later segments that go: built into the messages for their
		// carriers while they are live, as Cancel builds them.
		var doomed []*pnr.Segment
		var ownHeld []pnr.Segment
		carriers := map[string][]int{}
		if res.Whole && !opts.Keep {
			for i := at + 1; i < len(rec.Segments); i++ {
				s := &rec.Segments[i]
				if s.Type != pnr.SegmentAir || s.Status == "XX" {
					continue
				}
				if opts.Departed != nil && opts.Departed(*s) {
					continue
				}
				if g.Own(s.Carrier) {
					ownHeld = append(ownHeld, *s)
				} else {
					carriers[s.Carrier] = append(carriers[s.Carrier], s.Ref)
				}
				doomed = append(doomed, s)
				res.Cancelled = append(res.Cancelled, *s)
			}
		}
		outbound, buildErrs := g.buildCancels(rec, carriers)

		// The coupons: of the flight that left, and of each segment that
		// goes.
		want := pnr.CouponSuspended
		if opts.Refund {
			want = pnr.CouponRefunded
		}
		var details []string
		refunded := map[pnr.TicketNumber]int{}
		change := func(number pnr.TicketNumber, refs []int, left bool) {
			out := CouponOutcome{Document: number, To: want}
			t, c := couponOn(rec, number, refs)
			if c == nil {
				if left {
					out.Refusal = fmt.Sprintf("%s has no coupon for %s", number, req.Flight)
					res.Coupons = append(res.Coupons, out)
				}
				return
			}
			out.Document, out.Coupon, out.From = t.Number, c.Number, c.Status
			switch {
			case t.AdvisedBy != "" && !strings.EqualFold(t.AdvisedBy, g.Identity.Designator):
				out.Refusal = fmt.Sprintf("%s issued %s, and this node does not change its coupons", t.AdvisedBy, t.Number)
			case c.Status == want:
			case c.Status.Final():
				out.Refusal = fmt.Sprintf("coupon %d is %s (%s) and no follow-up is permitted", c.Number, c.Status, c.Status.Meaning())
			case opts.Refund && c.Status != pnr.CouponOpen:
				out.Refusal = fmt.Sprintf("coupon %d is %s (%s), and a refund takes an open coupon", c.Number, c.Status, c.Status.Meaning())
			default:
				c.Status, out.Changed = want, true
				if opts.Refund {
					refunded[t.Number]++
				}
				res.Changed++
				details = append(details, fmt.Sprintf("coupon %d of %s %s -> %s (%s)", c.Number, t.Number, out.From, want, want.Meaning()))
			}
			res.Coupons = append(res.Coupons, out)
		}
		for _, d := range req.Documents {
			number, _, err := pnr.ParseTicketCoupon(d)
			if err != nil {
				res.Coupons = append(res.Coupons, CouponOutcome{To: want, Refusal: err.Error()})
				continue
			}
			change(number, []int{missed.Ref}, true)
			for _, s := range doomed {
				change(number, []int{s.Ref}, false)
			}
		}
		if res.Changed == 0 && len(doomed) == 0 {
			return res, nil
		}

		why := opts.Reason
		if why == "" {
			why = "the passenger did not come for " + missed.Carrier + missed.FlightNum
		}
		events := []store.Event{{
			Type: "no_show", At: now, Actor: opts.By,
			Detail: fmt.Sprintf("%s: %d of %d did not come", req.Flight, absent, booked) + joined(details),
		}}
		for i := range rec.Tickets {
			t := &rec.Tickets[i]
			if n := refunded[t.Number]; n > 0 {
				dated := now
				t.RefundedAt = &dated
				events = append(events, store.Event{
					Type: "refund", At: now, Actor: opts.By,
					Detail: fmt.Sprintf("%s refunded over %d coupon(s): %s", t.Number, n, why),
				})
			}
		}
		for _, s := range doomed {
			events = append(events, store.Event{
				Type: "segment_cancelled", At: now, Actor: opts.By,
				Detail: s.Describe() + " cancelled" + reasonSuffix(why),
			})
			s.Status = "XX"
		}
		rec.UpdatedAt = now
		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			telemetry.Fail(span, err)
			return nil, fmt.Errorf("gateway: persist a no-show: %w", err)
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		g.releaseOwn(ctx, ownHeld)
		told := g.notifyCancel(ctx, rec, outbound, buildErrs, CancelOptions{By: opts.By, Reason: why})
		res.Notified, res.Unreachable = told.Notified, told.Unreachable
		span.SetAttributes(
			telemetry.AttrRecordID.String(rec.ID),
			telemetry.AttrCouponCount.Int(res.Changed),
			telemetry.AttrNotified.StringSlice(res.Notified),
			telemetry.AttrUnreachable.StringSlice(res.Unreachable),
		)
		return res, nil
	}
	return nil, fmt.Errorf("gateway: gave up recording the no-show of %s after %d attempts: %w", req.Locator, maxAttempts, lastErr)
}

// missedSegment is the index of a record's live segment on a flight as
// departure control names it, or -1.
func missedSegment(rec *pnr.PNR, flight dcs.Key) int {
	want := store.NormaliseFlightKey(flight.Flight)
	for i := range rec.Segments {
		sg := &rec.Segments[i]
		if sg.Status == "XX" {
			continue
		}
		if store.NormaliseFlightKey(sg.Carrier+sg.FlightNum) != want || !strings.EqualFold(sg.WireDate, flight.Date) {
			continue
		}
		if flight.Board != "" && !strings.EqualFold(sg.Board, flight.Board) {
			continue
		}
		return i
	}
	return -1
}

// joined is the details of an event after its first words.
func joined(details []string) string {
	if len(details) == 0 {
		return ""
	}
	return ": " + strings.Join(details, "; ")
}
