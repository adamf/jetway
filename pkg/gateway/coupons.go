package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/telemetry"
)

// The coupons at the airport.
//
// A coupon is open from the sale. Until v0.1.126 only another carrier's
// ticket control message changed it. A node that is a carrier's own
// reservation system, with the carrier's own departure control beside it,
// had no word that a passenger of its own ticket had checked in, boarded or
// flown: the coupon of a flown leg stayed open, and a refund or an exchange
// took it.
//
// ChangeCoupons is the path of the carrier's own departure control. It
// asks the rule that a ticket control message asks (moveCoupon), and it
// writes a record once for the passengers of 1 flight.
//
// A document that another party issued is on this node as that party
// advised it (pnr.Ticket.AdvisedBy). The party holds the record of the
// document, and it is told what became of the coupon with a ticket control
// request: A (airport control) when departure control takes the coupon, the
// final status, and O when the coupon is given back unused. It is not told
// of each step between. That is the industry's common practice as this
// project knows it, and no public page with the rule was read.

// CouponChange is the status that departure control gives the coupon of 1
// document for a flight.
type CouponChange struct {
	// Document is the passenger's ticket number as departure control has
	// it: 13 digits, with or without the hyphen, and with or without the
	// coupon number that a name list gives after the letter C. The flight
	// says which coupon it is, and not that number: a reissue changes the
	// number, and the list that departure control read is older.
	Document string
	Status   pnr.CouponStatus
}

// CouponOptions say who changes the coupons, and how the party that issued
// a document is reached.
type CouponOptions struct {
	// By names who made the change, for the record's events.
	By string
	// Peer, when set, gives the link to a party that issued a document.
	// Nil is the link that the gateway has for the party as a carrier. A
	// node behind a switch gives the switch's link with the party as its
	// carrier.
	Peer func(party string) *Peer
}

// CouponOutcome is what became of 1 change.
type CouponOutcome struct {
	// Document is the document whose coupon it is. It is the document
	// that was named, or the one that was issued in exchange for it.
	Document pnr.TicketNumber `json:"document"`
	Coupon   int              `json:"coupon"`
	From     pnr.CouponStatus `json:"from"`
	To       pnr.CouponStatus `json:"to"`
	// Changed says the coupon has the new status by this change. A coupon
	// that had it already is not changed and not refused.
	Changed bool `json:"changed"`
	// Refusal says why the coupon was not changed.
	Refusal string `json:"refusal,omitempty"`
}

// CouponResult is the record after the write, and each change.
type CouponResult struct {
	Record   *pnr.PNR
	Outcomes []CouponOutcome
	// Changed is the coupons that have a new status, and Told the
	// messages to the parties that issued them.
	Changed, Told int
}

// ErrNotOnFlight is returned when the record has no segment on the flight
// that departure control names.
var ErrNotOnFlight = errors.New("gateway: record has no segment on the flight")

// ChangeCoupons gives the coupons of 1 record's passengers on 1 flight the
// statuses that the carrier's own departure control has for them: checked
// in, lifted, flown, or open again for a passenger who is offloaded. It is
// the path of the node's own departure control, as a ticket control
// message is the path of another carrier's, and the 2 paths ask 1 rule
// (moveCoupon). A change that the rule refuses is in the result with the
// reason, and the other changes are made.
//
// The record is written once for all its changes, with 1 event. When
// another writer changes the record between the read and the write, the
// record is read again and the changes are made on the newer record. A
// call that changes nothing writes nothing.
//
// The bus has 1 event of the type coupon for the write, and no pnr event.
// A day of 2 million passengers has 6 million of these writes, and a pnr
// event carries a copy of the record.
func (g *Gateway) ChangeCoupons(ctx context.Context, locator string, flight dcs.Key, changes []CouponChange, opts CouponOptions) (*CouponResult, error) {
	ctx, span := telemetry.Start(ctx, "jetway.ticket.coupons", telemetry.AttrLocator.String(locator))
	defer span.End()
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			telemetry.Fail(span, err)
			return nil, err
		}
		refs := segmentsOn(rec, flight)
		if len(refs) == 0 {
			return nil, ErrNotOnFlight
		}
		now := g.now()
		expected := rec.Version
		res := &CouponResult{Record: rec}
		var details []string
		var lifted []store.Event
		for _, ch := range changes {
			out := CouponOutcome{To: ch.Status}
			number, _, err := pnr.ParseTicketCoupon(ch.Document)
			if err != nil {
				out.Refusal = err.Error()
				res.Outcomes = append(res.Outcomes, out)
				continue
			}
			out.Document = number
			t, c := couponOn(rec, number, refs)
			if c == nil {
				out.Refusal = fmt.Sprintf("%s has no coupon for %s", number, flight)
				res.Outcomes = append(res.Outcomes, out)
				continue
			}
			out.Document, out.Coupon, out.From = t.Number, c.Number, c.Status
			out.Changed, out.Refusal = moveCoupon(rec, c, ch.Status, g.Identity.Designator)
			res.Outcomes = append(res.Outcomes, out)
			if !out.Changed {
				continue
			}
			res.Changed++
			details = append(details, fmt.Sprintf("coupon %d of %s %s -> %s (%s)",
				c.Number, t.Number, out.From, ch.Status, ch.Status.Meaning()))
			// A value coupon that is associated with the flight coupon is
			// lifted with it, as on the other path.
			lifted = append(lifted, liftAssociated(rec, t.Number, c.Number, ch.Status, now, opts.By)...)
		}
		if res.Changed == 0 {
			return res, nil
		}
		events := append([]store.Event{{
			Type: "coupon_status", At: now, Actor: opts.By,
			Detail: flight.String() + ": " + strings.Join(details, "; "),
		}}, lifted...)
		rec.UpdatedAt = now
		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
			g.Bus.Publish(EvCoupon, g.couponView(rec, flight, res.Outcomes, opts.By))
			res.Told = g.tellIssuers(ctx, rec, res.Outcomes, opts)
			span.SetAttributes(telemetry.AttrRecordID.String(rec.ID), telemetry.AttrCouponCount.Int(res.Changed))
			return res, nil
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			telemetry.Fail(span, err)
			return nil, fmt.Errorf("gateway: persist coupons: %w", err)
		}
	}
	return nil, fmt.Errorf("gateway: gave up changing the coupons of %s after %d attempts: %w", locator, maxAttempts, lastErr)
}

// segmentsOn is the references of a record's segments on a flight as
// departure control names it: the flight, its date, and its boarding point
// when the key has one. The live segments are first. A cancelled segment
// is among them: the coupon of a passenger who was checked in goes back to
// open when the flight is cancelled, and the segment can be cancelled by
// then.
func segmentsOn(rec *pnr.PNR, flight dcs.Key) []int {
	var live, dead []int
	want := store.NormaliseFlightKey(flight.Flight)
	for i := range rec.Segments {
		sg := &rec.Segments[i]
		if store.NormaliseFlightKey(sg.Carrier+sg.FlightNum) != want || !strings.EqualFold(sg.WireDate, flight.Date) {
			continue
		}
		if flight.Board != "" && !strings.EqualFold(sg.Board, flight.Board) {
			continue
		}
		if sg.Status == "XX" {
			dead = append(dead, sg.Ref)
		} else {
			live = append(live, sg.Ref)
		}
	}
	return append(live, dead...)
}

// CouponOf is the coupon that a document has for a flight, as
// ChangeCoupons finds it, with the number of the document that has it: the
// document that is named, or the one that was issued in exchange for it. A
// display of a departure reads it for the status of each passenger's
// coupon. ok is false when the record has no such coupon.
func CouponOf(rec *pnr.PNR, flight dcs.Key, document string) (number pnr.TicketNumber, coupon pnr.Coupon, ok bool) {
	// A text that is no ticket number names no document of the record.
	named, _, _ := pnr.ParseTicketCoupon(document)
	t, c := couponOn(rec, named, segmentsOn(rec, flight))
	if c == nil {
		return pnr.TicketNumber{}, pnr.Coupon{}, false
	}
	return t.Number, *c, true
}

// couponOn is the coupon that a document has for the segments of a flight,
// with its document. A coupon that was exchanged is not the passenger's
// coupon any more: the coupon is then that of the document that was issued
// in exchange, and so on down the reissues. When each coupon on the way
// was exchanged, the last of them is given, and the rule refuses it.
func couponOn(rec *pnr.PNR, number pnr.TicketNumber, refs []int) (*pnr.Ticket, *pnr.Coupon) {
	var t *pnr.Ticket
	for i := range rec.Tickets {
		if rec.Tickets[i].Number == number && !rec.Tickets[i].Type.IsEMD() {
			t = &rec.Tickets[i]
			break
		}
	}
	var lastT *pnr.Ticket
	var lastC *pnr.Coupon
	// A record has no more reissues in a row than it has documents.
	for hops := 0; t != nil && hops <= len(rec.Tickets); hops++ {
		for _, ref := range refs {
			if c := t.CouponFor(ref); c != nil {
				if c.Status != pnr.CouponExchanged {
					return t, c
				}
				lastT, lastC = t, c
				break
			}
		}
		t = reissueOf(rec, t.Number, refs)
	}
	return lastT, lastC
}

// reissueOf is the document that was issued in exchange for another: the
// one with a coupon for the segments when it has one. A document with no
// such coupon is given too, and the reissue of that one is asked next: a
// passenger who was moved 2 times has the coupon 2 reissues on.
func reissueOf(rec *pnr.PNR, number pnr.TicketNumber, refs []int) *pnr.Ticket {
	var other *pnr.Ticket
	for i := range rec.Tickets {
		t := &rec.Tickets[i]
		if t.ExchangedFrom == nil || *t.ExchangedFrom != number {
			continue
		}
		other = t
		for _, ref := range refs {
			if t.CouponFor(ref) != nil {
				return t
			}
		}
	}
	return other
}

// issuerHears is the status that the party that issued a document is told
// for a status at the airport. While departure control has the coupon, at
// any interim status, the party hears A (airport control). It hears a
// final status as it is, and O for a coupon that is given back.
func issuerHears(s pnr.CouponStatus) pnr.CouponStatus {
	if s.Class() == pnr.ClassInterim {
		return pnr.CouponAirport
	}
	return s
}

// tellIssuers tells the party that issued each changed coupon what became
// of it, when the change is one that the party hears, and reports the
// messages sent. A party that could not be told is a divergence: its
// document says that the coupon is open, and this node says that it is not.
func (g *Gateway) tellIssuers(ctx context.Context, rec *pnr.PNR, outcomes []CouponOutcome, opts CouponOptions) int {
	told := 0
	for i := range rec.Tickets {
		t := &rec.Tickets[i]
		if t.AdvisedBy == "" || strings.EqualFold(t.AdvisedBy, g.Identity.Designator) {
			continue
		}
		var coupons []padis.CouponRef
		for _, o := range outcomes {
			if !o.Changed || o.Document != t.Number || issuerHears(o.From) == issuerHears(o.To) {
				continue
			}
			coupons = append(coupons, padis.CouponRef{Number: o.Coupon, Status: issuerHears(o.To)})
		}
		if len(coupons) == 0 {
			continue
		}
		if err := g.sendCouponStatus(ctx, rec, t, coupons, opts); err != nil {
			g.Log.Error("could not tell the issuer of a document about its coupon",
				"locator", rec.RecordLocator, "issuer", t.AdvisedBy, "ticket", t.Number.String(), "err", err)
			g.queueCouponDivergence(ctx, rec, t, coupons[0], err, opts.By)
			continue
		}
		told++
	}
	return told
}

// sendCouponStatus sends the party that issued a document a ticket control
// request with the new status of its coupons. The message names no record
// of this node: the party finds the document by its number, and a locator
// would read as the advice of a document for a booking.
func (g *Gateway) sendCouponStatus(ctx context.Context, rec *pnr.PNR, t *pnr.Ticket, coupons []padis.CouponRef, opts CouponOptions) error {
	peer := g.PeerForCarrier(t.AdvisedBy)
	if opts.Peer != nil {
		peer = opts.Peer(t.AdvisedBy)
	}
	if peer == nil {
		return fmt.Errorf("no link configured for %q", t.AdvisedBy)
	}
	if peer.Format != store.FormatEDIFACT {
		// Ticket control is an EDIFACT message, and a teletype link has no
		// message for the status of a coupon.
		return fmt.Errorf("the link to %s is a teletype link, and ticket control is an EDIFACT message", t.AdvisedBy)
	}
	ref := g.nextControlRef()
	ic, err := padis.BuildTKCREQ(nil, t.Number, len(t.Coupons), coupons, padis.BuildOptions{
		Sender:     edifact.Party{ID: g.Identity.Designator, Qualifier: "ZZ"},
		Recipient:  edifact.Party{ID: t.AdvisedBy, Qualifier: "ZZ"},
		ControlRef: ref, MessageRef: "1",
		Charset: edifact.CharsetUNOA,
	})
	if err != nil {
		return err
	}
	raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true, Charset: edifact.CharsetUNOA})
	if err != nil {
		return err
	}
	if _, err = g.SendKeyed(ctx, peer, raw, padis.MsgTKCREQ, rec.ID, "", "unb:"+ref); err != nil {
		return err
	}
	g.awaited.sent(t.AdvisedBy)
	return nil
}

func (g *Gateway) queueCouponDivergence(ctx context.Context, rec *pnr.PNR, t *pnr.Ticket, c padis.CouponRef, cause error, by string) {
	if g.Queues == nil {
		return
	}
	if _, err := g.Queues.Place(ctx, &store.QueueItem{
		Queue: store.QueueDivergence, PNRID: rec.ID, Locator: rec.RecordLocator,
		Code: "coupon_not_told_" + t.AdvisedBy,
		Reason: fmt.Sprintf("%s was not told that coupon %d of %s is %s (%s): %v",
			t.AdvisedBy, c.Number, t.Number, c.Status, c.Status.Meaning(), cause),
		PlacedBy: by,
	}); err != nil {
		g.Log.Error("could not queue a coupon that its issuer was not told of", "locator", rec.RecordLocator, "err", err)
	}
}

// couponView is the bus event for the coupons that 1 write changed.
func (g *Gateway) couponView(rec *pnr.PNR, flight dcs.Key, outcomes []CouponOutcome, by string) map[string]any {
	changed := make([]CouponOutcome, 0, len(outcomes))
	for _, o := range outcomes {
		if o.Changed {
			changed = append(changed, o)
		}
	}
	return map[string]any{
		"node": g.Identity.Designator, "node_label": g.Identity.Name,
		"id": rec.ID, "locator": rec.RecordLocator, "version": rec.Version,
		"flight": flight.Flight, "date": flight.Date, "board": flight.Board,
		"by": by, "coupons": changed,
	}
}

// CouponStatusFor is the status that a passenger's place in a departure
// gives the passenger's coupon for the flight. A passenger whom check-in
// accepted has a coupon that is checked in (C). A passenger who is through
// the gate has one that is lifted (L), and flown (F) when departed says the
// flight has left. Each other passenger has an open coupon (O): one who has
// not come, a no-show, one who waits for a seat, and one who was offloaded
// or denied boarding after check-in.
func CouponStatusFor(s dcs.Status, departed bool) pnr.CouponStatus {
	switch s {
	case dcs.StatusAccepted:
		return pnr.CouponCheckedIn
	case dcs.StatusBoarded:
		if departed {
			return pnr.CouponFlown
		}
		return pnr.CouponLifted
	}
	return pnr.CouponOpen
}

// CouponSummary counts what AirportCoupons did.
type CouponSummary struct {
	// Records is the records that were read, and Written those of them
	// that were written. Changed is the coupons that have a new status,
	// Refused the changes that the rule refused, and Told the messages to
	// the parties that issued a document.
	Records, Written, Changed, Refused, Told int
	// Unticketed is the passengers for whom departure control has no
	// record locator or no ticket number, and Gone the records that the
	// store no longer has or that have no segment on the flight.
	Unticketed, Gone int
}

// AirportCoupons gives the coupons of passengers of 1 flight the statuses
// that their places in the departure mean (CouponStatusFor). The
// passengers are departure control's, as an operation on the flight
// returned them. Each record is written once, whatever the number of its
// passengers among them. departed says the flight has left.
//
// A passenger with no record locator or no ticket number has no coupon
// that this node can find, and is counted. It returns the first error of
// the store, after it has done the other records.
func (g *Gateway) AirportCoupons(ctx context.Context, flight dcs.Key, departed bool, passengers []*dcs.Passenger, opts CouponOptions) (CouponSummary, error) {
	var sum CouponSummary
	var order []string
	by := map[string][]CouponChange{}
	for _, p := range passengers {
		if p == nil || p.Locator == "" || p.Ticket == "" {
			sum.Unticketed++
			continue
		}
		if _, seen := by[p.Locator]; !seen {
			order = append(order, p.Locator)
		}
		by[p.Locator] = append(by[p.Locator], CouponChange{Document: p.Ticket, Status: CouponStatusFor(p.Status, departed)})
	}
	var firstErr error
	for _, locator := range order {
		res, err := g.ChangeCoupons(ctx, locator, flight, by[locator], opts)
		switch {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, ErrNotOnFlight):
			sum.Gone++
			continue
		case err != nil:
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sum.Records++
		if res.Changed > 0 {
			sum.Written++
		}
		sum.Changed += res.Changed
		sum.Told += res.Told
		for _, o := range res.Outcomes {
			if o.Refusal != "" {
				sum.Refused++
			}
		}
	}
	return sum, firstErr
}
