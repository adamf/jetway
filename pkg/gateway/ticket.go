package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/adamf/jetway/pkg/airimp"
	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/fare"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/rescode"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/telemetry"
	"github.com/adamf/jetway/pkg/typeb"
)

// IssueOptions controls ticket issuance.
type IssueOptions struct {
	// AirlineCode is the three-digit numeric code whose stock is being issued
	// against, e.g. 125 for British Airways. It is not the two-letter
	// designator, and there is no reliable mapping between the two, so it has
	// to be supplied.
	AirlineCode string
	// IssuedBy names who issued, for the audit trail.
	IssuedBy string
}

// ErrNothingToTicket is returned when a record has no segment a ticket could
// cover.
var ErrNothingToTicket = errors.New("gateway: record has no live air segment to ticket")

// IssueTickets issues documents against a record, one set per passenger.
//
// Issuing is what a ticketing time limit is waiting for, so it is also what
// satisfies it: the deadline is cleared and any ticketing task on the queue is
// worked. Leaving the limit standing after issuance would have the sweeper
// raise a record that has already been dealt with, every pass, forever.
func (g *Gateway) IssueTickets(ctx context.Context, locator string, opts IssueOptions) (*pnr.PNR, error) {
	if len(opts.AirlineCode) != 3 {
		return nil, fmt.Errorf("gateway: airline code must be three digits, got %q", opts.AirlineCode)
	}
	ctx, span := telemetry.Start(ctx, "jetway.ticket.issue",
		telemetry.AttrLocator.String(locator),
		telemetry.AttrDocumentType.String(string(pnr.DocTicket)),
	)
	defer span.End()

	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			telemetry.Fail(span, err)
			return nil, err
		}
		if rec.Status == pnr.StatusCancelled {
			return nil, fmt.Errorf("gateway: %s is cancelled", rec.RecordLocator)
		}
		if rec.Ticketed() {
			// Issuing twice would put two live documents against the same
			// coupon, which is a refund problem rather than a booking one.
			return rec, nil
		}

		segs := ticketableSegments(rec)
		if len(segs) == 0 {
			return nil, ErrNothingToTicket
		}

		now := g.now()
		expected := rec.Version
		var events []store.Event

		for _, pax := range rec.Passengers {
			if _, done := rec.TicketFor(pax.Ref); done {
				continue
			}
			tickets, err := g.issueFor(ctx, rec, pax, segs, opts, now)
			if err != nil {
				return nil, err
			}
			rec.Tickets = append(rec.Tickets, tickets...)
			for _, t := range tickets {
				events = append(events, store.Event{
					Type: "ticket_issued", At: now, Actor: opts.IssuedBy,
					Detail: fmt.Sprintf("%s to %s/%s over %d coupon(s)",
						t.Number, pax.Surname, pax.Given, len(t.Coupons)),
				})
			}
		}
		if len(events) == 0 {
			return rec, nil
		}

		// The limit has been met, so it stops being a limit. The arrangement
		// text stays: it says how the booking was to be ticketed, which is
		// still true.
		for i := range rec.Ticketing {
			if rec.Ticketing[i].Deadline != nil {
				rec.Ticketing[i].Deadline = nil
				events = append(events, store.Event{
					Type: "tktl_satisfied", At: now, Actor: opts.IssuedBy,
					Detail: "ticketing time limit cleared by issuance",
				})
			}
		}
		rec.UpdatedAt = now
		rec.Status = pnr.StatusTicketed

		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
			g.Bus.Publish(EvPNR, g.pnrView(rec))
			g.workTicketingQueue(ctx, rec, opts.IssuedBy)
			// A ticket the operating carrier does not know about is a ticket
			// that exists only here.
			g.notifyTicketed(ctx, rec, opts.IssuedBy)
			coupons := 0
			for _, t := range rec.FlightTickets() {
				coupons += len(t.Coupons)
			}
			span.SetAttributes(
				telemetry.AttrRecordID.String(rec.ID),
				telemetry.AttrCouponCount.Int(coupons),
				telemetry.AttrPaxCount.Int(len(rec.Passengers)),
			)
			return rec, nil
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			return nil, fmt.Errorf("gateway: persist tickets: %w", err)
		}
	}
	return nil, fmt.Errorf("gateway: gave up issuing after %d attempts: %w", maxAttempts, lastErr)
}

// ticketableSegments returns the air segments a coupon can be written against.
// The operating leg of a segment is not among them: it is the same flight,
// and the coupon of the segment that was sold covers it.
func ticketableSegments(rec *pnr.PNR) []*pnr.Segment {
	var out []*pnr.Segment
	for i := range rec.Segments {
		s := &rec.Segments[i]
		if s.Type != pnr.SegmentAir || s.Status == "XX" || s.LegOf != 0 {
			continue
		}
		out = append(out, s)
	}
	return out
}

// issueFor builds the document set covering one passenger's itinerary.
//
// A ticket carries four flight coupons. An itinerary longer than that spills
// onto conjunction documents, and each of them names the others so a partner
// holding one can find the rest.
func (g *Gateway) issueFor(ctx context.Context, rec *pnr.PNR, pax pnr.Passenger, segs []*pnr.Segment,
	opts IssueOptions, now time.Time) ([]pnr.Ticket, error) {
	// Four documents of four coupons is the published ceiling for one
	// conjunction set. Beyond it the itinerary needs more than one set, which
	// is a fare construction decision rather than something to do silently.
	if len(segs) > pnr.MaxItinerary {
		return nil, fmt.Errorf(
			"gateway: %d segments needs more than one conjunction set; the limit is %d coupons across %d documents",
			len(segs), pnr.MaxItinerary, pnr.MaxConjunction)
	}
	var chunks [][]*pnr.Segment
	for i := 0; i < len(segs); i += pnr.MaxCoupons {
		end := min(i+pnr.MaxCoupons, len(segs))
		chunks = append(chunks, segs[i:end])
	}

	numbers := make([]pnr.TicketNumber, len(chunks))
	for i := range chunks {
		n, err := g.nextTicketNumber(ctx, opts.AirlineCode)
		if err != nil {
			return nil, err
		}
		numbers[i] = n
	}

	out := make([]pnr.Ticket, 0, len(chunks))
	for i, chunk := range chunks {
		t := pnr.Ticket{
			Number: numbers[i], PaxRef: pax.Ref,
			IssuedAt: now, IssuedBy: opts.IssuedBy,
		}
		for j, s := range chunk {
			amount, currency := couponValue(rec, pax.Ref, s.Ref)
			t.Coupons = append(t.Coupons, pnr.Coupon{
				Number: j + 1, SegmentRef: s.Ref, Status: pnr.CouponOpen,
				Amount: amount, Currency: currency, Baggage: g.allowance(s),
			})
		}
		for j, n := range numbers {
			if j != i {
				t.Conjunction = append(t.Conjunction, n)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// allowance is the free baggage allowance of a segment's brand, as the
// coupon prints it, where the node's tariff has the brand and the brand
// states one. A node with no tariff, and a segment with no brand, have
// none.
func (g *Gateway) allowance(s *pnr.Segment) string {
	b, _ := fare.BrandOf(g.Tariff, s.Carrier, s.Brand)
	return b.Baggage
}

// nextTicketNumber allocates a document number.
//
// The serial comes from the same counter that backs record locators. That
// counter's only contract is that it never returns a value twice, which is
// exactly what a document number needs; giving ticketing its own sequence would
// be a second thing to keep unique for no gain.
func (g *Gateway) nextTicketNumber(ctx context.Context, airlineCode string) (pnr.TicketNumber, error) {
	n, err := g.Store.NextLocatorCounter(ctx)
	if err != nil {
		return pnr.TicketNumber{}, fmt.Errorf("gateway: allocate a ticket serial: %w", err)
	}
	serial := fmt.Sprintf("%09d", n%1_000_000_000)
	return pnr.NewTicketNumber(airlineCode, serial)
}

// workTicketingQueue clears any ticketing task now that the record is ticketed.
func (g *Gateway) workTicketingQueue(ctx context.Context, rec *pnr.PNR, by string) {
	if g.Queues == nil {
		return
	}
	items, err := g.Store.ListQueue(ctx, store.QueueFilter{
		Queue: store.QueueTicketing, PNRID: rec.ID,
	})
	if err != nil {
		g.Log.Error("could not read the ticketing queue", "locator", rec.RecordLocator, "err", err)
		return
	}
	if by == "" {
		by = "issuance"
	}
	for _, it := range items {
		if err := g.Queues.Work(ctx, it.ID, by, "ticketed"); err != nil {
			g.Log.Error("could not clear a ticketing task",
				"locator", rec.RecordLocator, "item", it.ID, "err", err)
		}
	}
}

// TicketSummary renders a record's ticketing state for display.
func TicketSummary(rec *pnr.PNR) string {
	if len(rec.Tickets) == 0 {
		return "not ticketed"
	}
	var b strings.Builder
	for i, t := range rec.Tickets {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(t.Number.String())
	}
	return b.String()
}

// notifyTicketed tells each operating carrier that a document now covers their
// segment.
//
// Until this existed, a ticket was real only where it was issued. The carrier
// flying the passenger had no way to know a document backed the segment they
// were holding, which is the difference between a booking and a ticketed
// booking everywhere except in this node's own store.
func (g *Gateway) notifyTicketed(ctx context.Context, rec *pnr.PNR, by string) {
	for _, t := range rec.Tickets {
		byCarrier := map[string][]padis.CouponRef{}
		for _, c := range t.Coupons {
			seg := segmentByRef(rec, c.SegmentRef)
			if seg == nil {
				continue
			}
			carrier := seg.OperatingCarrier
			if carrier == "" {
				carrier = seg.Carrier
			}
			byCarrier[carrier] = append(byCarrier[carrier], padis.CouponRef{
				Number: c.Number, Status: c.Status, SegmentRef: c.SegmentRef,
			})
		}
		for carrier, coupons := range byCarrier {
			if g.Own(carrier) {
				continue // the node's own flight: it holds the ticket already
			}
			if err := g.sendTicketControl(ctx, rec, t, len(t.Coupons), carrier, coupons); err != nil {
				// The ticket exists either way. What is lost is the carrier
				// knowing, so it goes in front of somebody rather than being
				// swallowed.
				g.Log.Error("could not tell a carrier about a ticket",
					"locator", rec.RecordLocator, "carrier", carrier,
					"ticket", t.Number.String(), "err", err)
				g.queueTicketDivergence(ctx, rec, carrier, t.Number, err, by)
			}
		}
	}
	// A segment that the node sells and another carrier flies has an
	// operating leg, and that carrier is told too.
	g.adviseLegs(ctx, rec, rec.Tickets, "", by)
}

// legsOf is the live segments of a record that are the operating leg of a
// segment: the same flight under the number of the carrier that flies it
// (pnr.Segment.LegOf).
func legsOf(rec *pnr.PNR, ref int) []*pnr.Segment {
	var out []*pnr.Segment
	for i := range rec.Segments {
		s := &rec.Segments[i]
		if ref != 0 && s.LegOf == ref && s.Status != "XX" {
			out = append(out, s)
		}
	}
	return out
}

// adviseLegs passes the documents of a record on to the carriers that fly
// the operating leg of a segment that the documents cover.
//
// A carrier sells a flight under its own number, and another carrier flies
// it. The passenger's document covers the segment as it was sold. The
// carrier that flies holds the passenger under its own flight number, in a
// record of its own, and that record needs the document: its departure
// control changes the coupon, and its interline billing bills a flown
// coupon. Until v0.1.NEXT nothing told that carrier, and the ticket of a
// codeshare booking was at the carrier that sold it and nowhere else.
//
// The advice names the coupon as a coupon for the leg. It goes when the
// carrier that flies has answered for the leg: before that the carrier may
// not have the record. only, when it is not empty, is the 1 carrier to
// tell. The party that advised a document is not told of it. It reports
// the advices sent.
func (g *Gateway) adviseLegs(ctx context.Context, rec *pnr.PNR, tickets []pnr.Ticket, only, by string) int {
	told := 0
	for _, t := range tickets {
		if t.Type.IsEMD() {
			continue
		}
		// The document as each carrier that flies reads it: each coupon is
		// a coupon for the carrier's own leg.
		var order []string
		views := map[string]*pnr.Ticket{}
		for _, c := range t.Coupons {
			if !c.Status.Usable() {
				continue
			}
			for _, leg := range legsOf(rec, c.SegmentRef) {
				to := leg.Carrier
				if strings.EqualFold(to, g.Identity.Designator) || strings.EqualFold(to, t.AdvisedBy) || only != "" && !strings.EqualFold(to, only) {
					continue
				}
				if !rescode.ActionCode(leg.Status).Confirmed() {
					continue
				}
				view := views[to]
				if view == nil {
					copied := t
					copied.Coupons = nil
					view, views[to] = &copied, &copied
					order = append(order, to)
				}
				view.Coupons = append(view.Coupons, pnr.Coupon{Number: c.Number, SegmentRef: leg.Ref, Status: c.Status})
			}
		}
		for _, carrier := range order {
			view := views[carrier]
			coupons := make([]padis.CouponRef, 0, len(view.Coupons))
			for _, c := range view.Coupons {
				coupons = append(coupons, padis.CouponRef{Number: c.Number, Status: c.Status, SegmentRef: c.SegmentRef})
			}
			if err := g.sendTicketControl(ctx, rec, *view, len(t.Coupons), carrier, coupons); err != nil {
				g.Log.Error("could not tell the carrier that flies a leg about a ticket",
					"locator", rec.RecordLocator, "carrier", carrier, "ticket", t.Number.String(), "err", err)
				g.queueTicketDivergence(ctx, rec, carrier, t.Number, err, by)
				continue
			}
			told++
		}
	}
	return told
}

// senderOf is the carrier or the system that a message is from: the
// carrier of the link, or on a network's link the sender that the message
// names.
func senderOf(peer *Peer, dec *decoded) string {
	switch {
	case peer.Carrier != "":
		return peer.Carrier
	case dec.Format == store.FormatEDIFACT:
		return dec.EdifactSender
	case dec.TypeB != nil:
		return dec.TypeB.Origin.Carrier
	}
	return ""
}

// adviseAfter passes documents on after a message was applied to a record.
// A document that the message brought goes to the carriers that fly a leg.
// When the message is the answer of a carrier, that carrier is told the
// documents that the record had before: the carrier has the record from
// now. An answer is a message that confirms a segment, or the first that
// brings the carrier's own locator.
func (g *Gateway) adviseAfter(ctx context.Context, rec *pnr.PNR, hadTickets int, before map[string]string, hadLocator bool, from string) {
	if hadTickets < len(rec.Tickets) {
		g.adviseLegs(ctx, rec, rec.Tickets[hadTickets:], "", "advice")
	}
	_, hasLocator := rec.LocatorFor(from)
	answered := hasLocator && !hadLocator
	for i := range rec.Segments {
		s := &rec.Segments[i]
		if rescode.ActionCode(s.Status).Confirmed() && !rescode.ActionCode(before[s.Key()]).Confirmed() {
			answered = true
		}
	}
	if answered {
		g.adviseLegs(ctx, rec, rec.Tickets[:hadTickets], from, "advice")
	}
}

// sendTicketAdvice tells a teletype carrier the ticket issued against its
// segments, as SSR TKNE elements in an AIRIMP message.
func (g *Gateway) sendTicketAdvice(ctx context.Context, peer *Peer, rec *pnr.PNR, t pnr.Ticket, carrier string) error {
	text := airimp.BuildTicketAdvice(rec, carrier, t)
	if text == "" {
		return fmt.Errorf("ticket %s covers no %s segment", t.Number.String(), carrier)
	}
	dest, err := typeb.ParseAddress(peer.TTYAddress)
	if err != nil {
		return fmt.Errorf("peer %s has an unusable TTY address: %w", peer.Name, err)
	}
	out := &typeb.Message{
		Priority: "QU", Destinations: []typeb.Address{dest},
		Origin: mustAddress(g.Identity.TTYAddress), OriginTime: g.nowOriginTime(),
		Text: text,
	}
	raw, err := out.Encode(typeb.EncodeOptions{Charset: typeb.CharsetITA2, CRLF: true})
	if err != nil {
		return fmt.Errorf("encode ticket advice: %w", err)
	}
	_, err = g.Send(ctx, peer, raw, "AIRIMP/tkne", rec.ID, "")
	return err
}

func segmentByRef(rec *pnr.PNR, ref int) *pnr.Segment {
	for i := range rec.Segments {
		if rec.Segments[i].Ref == ref {
			return &rec.Segments[i]
		}
	}
	return nil
}

// sendTicketControl advises a carrier of a document. total is the number
// of the document's coupons, and coupons those that the carrier flies.
func (g *Gateway) sendTicketControl(ctx context.Context, rec *pnr.PNR, t pnr.Ticket, total int,
	carrier string, coupons []padis.CouponRef) error {
	peer := g.PeerForCarrier(carrier)
	if peer == nil {
		return fmt.Errorf("no link configured for carrier %q", carrier)
	}
	if peer.Format != store.FormatEDIFACT {
		// Ticket control is an EDIFACT message. A teletype carrier hears
		// the same fact the way reservations systems have always told it:
		// an SSR TKNE per coupon, with the document number.
		return g.sendTicketAdvice(ctx, peer, rec, t, carrier)
	}
	ref := g.nextControlRef()
	ic, err := padis.BuildTKCREQ(travellerRecord(rec, t), t.Number, total, coupons, padis.BuildOptions{
		Sender:     edifact.Party{ID: g.Identity.Designator, Qualifier: "ZZ"},
		Recipient:  edifact.Party{ID: carrier, Qualifier: "ZZ"},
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
	g.awaited.sent(carrier)
	return nil
}

// travellerRecord is the record as an advice of 1 document carries it: with
// the passenger of the document, and no other. The carrier that is told
// then knows whose document it is. A record with a document of no
// passenger of the record is given as it is.
func travellerRecord(rec *pnr.PNR, t pnr.Ticket) *pnr.PNR {
	for _, px := range rec.Passengers {
		if px.Ref == t.PaxRef {
			one := *rec
			one.Passengers = []pnr.Passenger{px}
			return &one
		}
	}
	return rec
}

func (g *Gateway) queueTicketDivergence(ctx context.Context, rec *pnr.PNR, carrier string,
	number pnr.TicketNumber, cause error, by string) {
	if g.Queues == nil {
		return
	}
	if _, err := g.Queues.Place(ctx, &store.QueueItem{
		Queue: store.QueueDivergence, PNRID: rec.ID, Locator: rec.RecordLocator,
		Code: "ticket_not_advised_" + carrier,
		Reason: fmt.Sprintf("%s was not told that %s covers their segment: %v",
			carrier, number, cause),
		PlacedBy: by,
	}); err != nil {
		g.Log.Error("could not queue an unadvised ticket", "locator", rec.RecordLocator, "err", err)
	}
}

// applyTicketControl handles a partner's ticket control message.
//
// A request is a carrier saying what became of a coupon on a document this node
// issued: checked in, flown, not accepted. It is applied and answered. A
// response is their acknowledgement of something we said, and is recorded.
func (g *Gateway) applyTicketControl(ctx context.Context, peer *Peer, msg *store.Message,
	dec *decoded, res *Result) error {
	tc := dec.TicketControl
	msg.Kind = padis.MsgTKCREQ
	if tc.Response {
		msg.Kind = padis.MsgTKCRES
	}
	g.trace(msg.ID, "ticket", tc.Describe())
	// The carrier that says so is the carrier of the link. A link that
	// names no carrier is a network, and the carrier is then the sender of
	// the interchange, as for the answer to a through check-in. Until
	// v0.1.126 a node behind a switch refused each change, because the
	// network operates no segment, and addressed its answer to nobody.
	link := peer
	peer = sayerOf(peer, dec)
	if tc.Response {
		// The party has answered a request of this node.
		g.awaited.answered(peer.Carrier)
	}

	rec, coupIdx, err := g.findTicket(ctx, tc.Number)
	if err != nil {
		return err
	}
	if rec == nil {
		// Not a status change on a document we issued. It may instead be the
		// validating carrier advising us that a document now covers a segment
		// we operate, which is the other half of interline ticketing and the
		// half a node only sees when it is the carrier rather than the issuer.
		if !tc.Response {
			if advised, err := g.acceptTicketAdvice(ctx, peer, msg, tc); err != nil {
				return err
			} else if advised != nil {
				msg.Status = store.StatusApplied
				msg.PNRID = advised.ID
				res.Status = store.StatusApplied
				res.PNRID = advised.ID
				res.Locator = advised.RecordLocator
				return g.answerTicketControl(ctx, peer, msg, tc, tc.Coupons, len(tc.Coupons), "")
			}
		}
		msg.Status = store.StatusRejected
		msg.Error = "no record holds document " + tc.Number.String()
		res.Status = store.StatusRejected
		if !tc.Response {
			return g.answerTicketControl(ctx, peer, msg, tc, nil, 0,
				"no record holds this document")
		}
		return nil
	}
	msg.PNRID = rec.ID
	res.PNRID = rec.ID
	res.Locator = rec.RecordLocator

	if tc.Response {
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		if tc.Refusal != "" {
			msg.Error = "carrier refused: " + tc.Refusal
			g.queueTicketDivergence(ctx, rec, peer.Carrier, tc.Number,
				errors.New(tc.Refusal), "partner")
		}
		return nil
	}

	applied, refusal := g.applyCouponChanges(ctx, rec, coupIdx, peer, link, tc, msg)
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	if refusal != "" {
		msg.Error = refusal
	}
	return g.answerTicketControl(ctx, peer, msg, tc, applied, len(rec.Tickets[coupIdx].Coupons), refusal)
}

// findTicket locates the record holding a document, and the index of the
// ticket within it.
// findTicket locates the record holding a document, and the document's index
// within it.
//
// This asks the store rather than walking a page of recent records. The
// difference is not performance: a document issued last month is still valid,
// and a scan bounded by "most recently touched" answered "no record holds this
// document" about documents this node had itself issued -- in a message sent to
// the carrier that asked.
func (g *Gateway) findTicket(ctx context.Context, number pnr.TicketNumber) (*pnr.PNR, int, error) {
	rec, err := g.Store.FindPNRByDocument(ctx, number.Compact())
	if err != nil {
		return nil, 0, fmt.Errorf("gateway: look up a document: %w", err)
	}
	if rec == nil {
		return nil, 0, nil
	}
	for i, t := range rec.Tickets {
		if t.Number.Compact() == number.Compact() {
			return rec, i, nil
		}
	}
	// The store matched the record but the document is not in it, which means
	// the projection and the index disagree. Report absence rather than a
	// coupon index that does not exist.
	return nil, 0, nil
}

// applyCouponChanges folds a carrier's coupon status changes into the record.
//
// Two things are refused. A coupon already at a final status cannot move,
// because no follow-up is permitted on one. And a carrier may only touch a
// coupon covering a segment they operate: letting any partner move any coupon
// would make the document worth nothing.
//
// Another writer can change the record between the read and the write: a
// schedule change, a second coupon of the same document. The change is still
// valid, so the document is read again and the change is made on the newer
// record, as apply does for a booking message. Until v0.1.122 the carrier was
// told that the change could not be recorded, and its coupon stayed open here.
func (g *Gateway) applyCouponChanges(ctx context.Context, rec *pnr.PNR, ticketIdx int,
	peer, link *Peer, tc *padis.TicketControl, msg *store.Message) ([]padis.CouponRef, string) {
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		applied, refusal, err := g.changeCoupons(ctx, rec, ticketIdx, peer, link, tc, msg)
		if err == nil {
			return applied, refusal
		}
		if errors.Is(err, store.ErrConflict) && attempt < maxAttempts {
			fresh, idx, ferr := g.findTicket(ctx, tc.Number)
			if ferr == nil && fresh != nil {
				rec, ticketIdx = fresh, idx
				continue
			}
		}
		g.Log.Error("could not record a coupon status change",
			"locator", rec.RecordLocator, "err", err)
		// Nothing was recorded, so no coupon is reported as changed: the
		// answer once listed the coupon at its new status beside the
		// refusal.
		return nil, "could not record the change"
	}
}

// changeCoupons is 1 attempt of applyCouponChanges on the record as it was
// read. Its error is the store's.
//
// A document that another party advised to this node is that party's. The
// carrier that flies the coupon told this node, and this node tells that
// party: the word of a codeshare coupon goes from the carrier that flies
// to the carrier that sold, and from there to the system that issued the
// document. link is the link that the request came down. Until v0.1.NEXT
// the word stopped at this node.
func (g *Gateway) changeCoupons(ctx context.Context, rec *pnr.PNR, ticketIdx int,
	peer, link *Peer, tc *padis.TicketControl, msg *store.Message) ([]padis.CouponRef, string, error) {
	now := g.now()
	var applied []padis.CouponRef
	var refusal string
	var events []store.Event
	var outcomes []CouponOutcome
	expected := rec.Version
	t := &rec.Tickets[ticketIdx]

	for _, want := range tc.Coupons {
		var c *pnr.Coupon
		for i := range t.Coupons {
			if t.Coupons[i].Number == want.Number {
				c = &t.Coupons[i]
				break
			}
		}
		if c == nil {
			refusal = fmt.Sprintf("document has no coupon %d", want.Number)
			continue
		}
		from := c.Status
		changed, why := moveCoupon(rec, c, want.Status, peer.Carrier)
		if why != "" {
			refusal = why
			continue
		}
		applied = append(applied, padis.CouponRef{Number: c.Number, Status: c.Status})
		if !changed {
			continue
		}
		events = append(events, store.Event{
			Type: "coupon_status", At: now, Actor: peer.Name, MessageID: msg.ID,
			Detail: fmt.Sprintf("coupon %d of %s: %s -> %s (%s)",
				c.Number, t.Number, from, want.Status, want.Status.Meaning()),
		})
		outcomes = append(outcomes, CouponOutcome{Document: t.Number, Coupon: c.Number, From: from, To: want.Status, Changed: true})

		// Anything stapled to this flight coupon is lifted with it. That is
		// what associating an EMD-A meant in the first place, and a value
		// coupon left open behind a flown flight is revenue nobody accounts
		// for.
		if !t.Type.IsEMD() {
			events = append(events,
				liftAssociated(rec, t.Number, c.Number, want.Status, now, peer.Name)...)
		}
	}

	if len(events) > 0 {
		rec.UpdatedAt = now
		if err := g.Store.UpdatePNR(ctx, rec, expected, events); err != nil {
			return applied, refusal, err
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		// The party that advised the document is told, when it is not the
		// party that says so.
		if !strings.EqualFold(t.AdvisedBy, peer.Carrier) {
			g.tellIssuers(ctx, rec, outcomes, CouponOptions{By: peer.Name, Peer: g.issuerVia(link)})
		}
	}
	return applied, refusal, nil
}

// issuerVia is how the party that advised a document is reached with the
// word of a coupon that a ticket control request brought. A link that
// names no carrier is a network: the party is reached down the same link,
// as the addressee of an EDIFACT interchange. On another link the party
// has its own link.
func (g *Gateway) issuerVia(link *Peer) func(party string) *Peer {
	return func(party string) *Peer {
		if link != nil && link.Carrier == "" {
			p := *link
			p.Carrier, p.Format = party, store.FormatEDIFACT
			return &p
		}
		return g.PeerForCarrier(party)
	}
}

// moveCoupon gives a coupon a status when a carrier says so, or says why it
// does not. It is the 1 rule for which change may follow which, and each
// path that changes a coupon asks it: a carrier's ticket control message,
// and the node's own departure control (ChangeCoupons).
//
// It refuses 3 changes. A carrier changes only a coupon of a segment that
// it operates. A status that is not in the published list is not set. And
// a coupon at a final status does not move, because no follow-up is
// permitted on one: a flown coupon does not go back to open by a late
// message.
//
// A coupon that has the status already is not changed, and that is no
// refusal: a second report that a coupon is flown says nothing new. Until
// v0.1.126 a carrier that gave a final coupon the status that it had was
// refused, and the refusal is a divergence on the carrier's queue.
func moveCoupon(rec *pnr.PNR, c *pnr.Coupon, want pnr.CouponStatus, carrier string) (changed bool, refusal string) {
	if seg := segmentByRef(rec, c.SegmentRef); seg != nil && !flies(rec, seg, carrier) {
		return false, fmt.Sprintf("%s does not operate the segment coupon %d covers", carrier, c.Number)
	}
	if want.Class() == pnr.ClassUnknown {
		return false, fmt.Sprintf("coupon status %q is not in the published list", want)
	}
	if c.Status == want {
		return false, ""
	}
	if c.Status.Final() {
		return false, fmt.Sprintf("coupon %d is %s (%s) and no follow-up is permitted",
			c.Number, c.Status, c.Status.Meaning())
	}
	c.Status = want
	return true, ""
}

// flies reports whether a carrier flies a segment: it operates the
// segment, or the record holds the operating leg of the segment under the
// carrier's own number (pnr.Segment.LegOf).
func flies(rec *pnr.PNR, seg *pnr.Segment, carrier string) bool {
	if operatorOf(seg) == carrier {
		return true
	}
	for _, leg := range legsOf(rec, seg.Ref) {
		if leg.Carrier == carrier {
			return true
		}
	}
	return false
}

// operatorOf is the carrier that flies a segment.
func operatorOf(seg *pnr.Segment) string {
	if seg.OperatingCarrier != "" {
		return seg.OperatingCarrier
	}
	return seg.Carrier
}

// operates reports whether a peer flies a segment.
func operates(peer *Peer, seg *pnr.Segment) bool {
	return peer.Carrier == operatorOf(seg)
}

// sayerOf is the link of the carrier that a ticket control message is
// from. A link that names a carrier is that carrier's. A link that names
// none is a network: the carrier is then the sender of the interchange, and
// the answer goes back down the same link addressed to it.
func sayerOf(peer *Peer, dec *decoded) *Peer {
	if peer.Carrier != "" {
		return peer
	}
	p := *peer
	p.Carrier = dec.EdifactSender
	return &p
}

func (g *Gateway) answerTicketControl(ctx context.Context, peer *Peer, msg *store.Message,
	tc *padis.TicketControl, applied []padis.CouponRef, total int, refusal string) error {
	ref := g.nextControlRef()
	ic, err := padis.BuildTKCRES(tc.Number, total, applied, refusal, padis.BuildOptions{
		Sender:     edifact.Party{ID: g.Identity.Designator, Qualifier: "ZZ"},
		Recipient:  edifact.Party{ID: peer.Carrier, Qualifier: "ZZ"},
		ControlRef: ref, MessageRef: "1",
		Charset: edifact.CharsetUNOA,
	})
	if err != nil {
		return fmt.Errorf("gateway: build ticket control response: %w", err)
	}
	raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true, Charset: edifact.CharsetUNOA})
	if err != nil {
		return fmt.Errorf("gateway: encode ticket control response: %w", err)
	}
	_, err = g.SendKeyed(ctx, peer, raw, padis.MsgTKCRES, msg.PNRID, msg.ID, "unb:"+ref)
	return err
}

// acceptTicketAdvice records a document the validating carrier says covers a
// segment this node operates.
//
// It is matched by the sender's own record locator, which they put in RCI,
// because their document number means nothing here yet and their locator is the
// one reference both sides already share. Returns nil when no record matches,
// which leaves the caller to refuse.
//
// Another writer can change the record between the read and the write. The
// advice is still valid, so the record is read again and the document is
// recorded on the newer state. Until v0.1.122 the first conflict sent the
// advice to the dead letter queue, and the operating carrier flew a passenger
// whose ticket it did not have.
func (g *Gateway) acceptTicketAdvice(ctx context.Context, peer *Peer, msg *store.Message,
	tc *padis.TicketControl) (*pnr.PNR, error) {
	if tc.Locator == "" {
		return nil, nil
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.findByExternalLocator(ctx, tc.Party, tc.Locator)
		if err != nil || rec == nil {
			return nil, err
		}
		// The other writer can be a second copy of this advice: the document
		// is then in the record, and it is not recorded twice.
		for _, have := range rec.Tickets {
			if have.Number.Compact() == tc.Number.Compact() {
				return rec, nil
			}
		}
		switch err := g.recordAdvice(ctx, peer, msg, tc, rec); {
		case err == nil:
			// The carrier that flies a leg of the booking is told too.
			g.adviseLegs(ctx, rec, rec.Tickets[len(rec.Tickets)-1:], "", peer.Name)
			return rec, nil
		case errors.Is(err, store.ErrConflict):
			lastErr = err
		default:
			return nil, fmt.Errorf("gateway: record an advised ticket: %w", err)
		}
	}
	return nil, fmt.Errorf("gateway: record an advised ticket: %w", lastErr)
}

// recordAdvice writes an advised document into the record as it was read.
// Its error is the store's.
func (g *Gateway) recordAdvice(ctx context.Context, peer *Peer, msg *store.Message,
	tc *padis.TicketControl, rec *pnr.PNR) error {
	now := g.now()
	expected := rec.Version
	t := pnr.Ticket{
		Number: tc.Number, IssuedAt: now, IssuedBy: tc.Party, AdvisedBy: tc.Party,
	}
	if len(rec.Passengers) > 0 {
		t.PaxRef = rec.Passengers[0].Ref
	}
	// The advice names the traveller of the document when it names 1. A
	// document of the second passenger of a party was recorded against the
	// first, and a name list then gave the first passenger 2 tickets and
	// the second none.
	if ref, ok := travellerOf(rec, tc); ok {
		t.PaxRef = ref
	}
	// The coupons are theirs. Only those of a segment that this node holds
	// are recorded against it. The message has no
	// segment for a coupon. The coupons are in the order of the trip, and
	// so are the segments: each coupon is of the next segment that this
	// node's carrier flies and that no coupon of the document has yet.
	// Until v0.1.126 each coupon was recorded against 1 segment.
	taken := map[int]bool{}
	for _, c := range tc.Coupons {
		ref := g.nextOwnSegment(rec, taken)
		if ref == 0 {
			ref = firstSegmentFor(rec, peer)
		}
		taken[ref] = true
		t.Coupons = append(t.Coupons, pnr.Coupon{Number: c.Number, SegmentRef: ref, Status: c.Status})
	}
	rec.Tickets = append(rec.Tickets, t)
	rec.UpdatedAt = now

	events := []store.Event{{
		Type: "ticket_advised", At: now, Actor: peer.Name, MessageID: msg.ID,
		Detail: fmt.Sprintf("%s advised %s covers this booking over %d coupon(s)",
			tc.Party, tc.Number, len(t.Coupons)),
	}}
	if err := g.Store.UpdatePNR(ctx, rec, expected, events); err != nil {
		return err
	}
	g.Bus.Publish(EvPNR, g.pnrView(rec))
	g.trace(msg.ID, "ticket", "recorded "+tc.Number.String()+" against "+rec.RecordLocator)
	return nil
}

// travellerOf is the passenger of the record that an advice names as the
// traveller of its document, by the reference of the passenger. An advice
// that names no traveller matches none: a passenger has a surname.
func travellerOf(rec *pnr.PNR, tc *padis.TicketControl) (int, bool) {
	for _, px := range rec.Passengers {
		if strings.EqualFold(px.Surname, tc.Surname) && strings.EqualFold(px.Given+px.Title, tc.Given) {
			return px.Ref, true
		}
	}
	return 0, false
}

// nextOwnSegment is the reference of the first live segment that this
// node's carrier flies and that taken does not have, or 0.
func (g *Gateway) nextOwnSegment(rec *pnr.PNR, taken map[int]bool) int {
	for i := range rec.Segments {
		sg := &rec.Segments[i]
		if sg.Status == "XX" || taken[sg.Ref] {
			continue
		}
		if strings.EqualFold(operatorOf(sg), g.Identity.Designator) {
			return sg.Ref
		}
	}
	return 0
}

// findByExternalLocator locates the record a partner knows by its own locator.
//
// Also a whole-store lookup, and for the same reason: a partner referring to a
// booking made months ago is the ordinary case, not the exotic one.
func (g *Gateway) findByExternalLocator(ctx context.Context, owner, value string) (*pnr.PNR, error) {
	rec, err := g.Store.FindPNRByExternalLocator(ctx, owner, value)
	if err != nil {
		return nil, fmt.Errorf("gateway: look up a partner locator: %w", err)
	}
	return rec, nil
}

// firstSegmentFor returns the reference of the first segment a peer operates.
func firstSegmentFor(rec *pnr.PNR, peer *Peer) int {
	for i := range rec.Segments {
		if rec.Segments[i].Type == pnr.SegmentAir && operates(peer, &rec.Segments[i]) {
			return rec.Segments[i].Ref
		}
	}
	if len(rec.Segments) > 0 {
		return rec.Segments[0].Ref
	}
	return 0
}
