package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// racingStore is a store in which another writer changes a record between a
// gateway's read and its write. Before each of the first `left` writes of the
// gateway, the other writer reads the record, changes it and writes it. The
// gateway's write then meets the store's own version conflict: no error is
// made up here.
type racingStore struct {
	store.Store
	left      int
	other     func(rec *pnr.PNR)
	conflicts int
}

func (s *racingStore) UpdatePNR(ctx context.Context, p *pnr.PNR, expected int64, events []store.Event) error {
	if s.left > 0 {
		s.left--
		fresh, err := s.Store.GetPNRByID(ctx, p.ID)
		if err != nil {
			return err
		}
		s.other(fresh)
		if err := s.Store.UpdatePNR(ctx, fresh, fresh.Version, nil); err != nil {
			return err
		}
	}
	err := s.Store.UpdatePNR(ctx, p, expected, events)
	if errors.Is(err, store.ErrConflict) {
		s.conflicts++
	}
	return err
}

// anotherLocator is what the other writer does: a third system puts its own
// locator against the booking.
func anotherLocator(rec *pnr.PNR) {
	rec.Locators = append(rec.Locators, pnr.ExternalLocator{Owner: "1S", Value: "OTHER1"})
}

func holds(rec *pnr.PNR, owner, value string) bool {
	for _, l := range rec.Locators {
		if l.Owner == owner && l.Value == value {
			return true
		}
	}
	return false
}

// advice is the validating carrier 1V telling this node that document
// 125-555555555 covers the booking it knows as ISS999.
func advice(t *testing.T) (pnr.TicketNumber, []byte) {
	t.Helper()
	number, err := pnr.NewTicketNumber("125", "555555555")
	if err != nil {
		t.Fatal(err)
	}
	ic, err := padis.BuildTKCREQ(
		&pnr.PNR{RecordLocator: "ISS999"}, number, 2,
		[]padis.CouponRef{{Number: 1, Status: pnr.CouponOpen}}, padis.BuildOptions{
			Sender: edifact.Party{ID: "1V", Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "1J", Qualifier: "ZZ"},
			ControlRef: (&Gateway{}).nextControlRef(), MessageRef: "1",
		})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
	if err != nil {
		t.Fatal(err)
	}
	return number, raw
}

// advisedBooking is a booking that this node holds with the issuer's locator
// against it, which the advice is matched on.
func advisedBooking(t *testing.T, gw *Gateway, locator string) {
	t.Helper()
	rec := interlineRecord(t, gw, locator)
	rec.Locators = append(rec.Locators, pnr.ExternalLocator{Owner: "1V", Value: "ISS999"})
	if err := gw.Store.UpdatePNR(context.Background(), rec, rec.Version, nil); err != nil {
		t.Fatal(err)
	}
}

// An advised ticket is recorded when another writer changed the booking
// first. The other writer puts a locator against the booking between the
// gateway's read and its write. The gateway's first write is refused for the
// version, it reads the booking again, and the second write has the document
// and the other writer's locator. The advice is accepted and not refused.
// Until v0.1.122 the first conflict was the answer: the advice went to the
// dead letter queue, and on 24 December 2026 a carrier of wholesky's recorded
// day flew a passenger whose ticket it did not have.
func TestAnAdvisedTicketIsRecordedAfterAnotherWriter(t *testing.T) {
	gw, sent := ticketControlNode(t)
	ctx := context.Background()
	advisedBooking(t, gw, "ADV101")
	race := &racingStore{Store: gw.Store, left: 1, other: anotherLocator}
	gw.Store = race
	number, raw := advice(t)

	if _, err := gw.Ingest(ctx, "AA", raw); err != nil {
		t.Fatalf("the advice was not taken after 1 conflict: %v", err)
	}
	if race.conflicts != 1 {
		t.Fatalf("the gateway's writes met %d conflicts, want 1", race.conflicts)
	}
	after, err := gw.Store.GetPNR(ctx, "ADV101")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tickets) != 1 || after.Tickets[0].Number.Compact() != number.Compact() || after.Tickets[0].IssuedBy != "1V" {
		t.Errorf("the booking has the documents %+v, want 1: %s issued by 1V", after.Tickets, number)
	}
	// The party that advised it is the party that the message names, and
	// not the carrier of the link. This node flies no segment of the
	// booking: the coupon is recorded against the first segment that the
	// link's carrier flies.
	if tk := after.Tickets[0]; tk.AdvisedBy != "1V" || len(tk.Coupons) != 1 || tk.Coupons[0].SegmentRef != 1 {
		t.Errorf("the document is advised by %q with the coupons %+v, want 1V and 1 coupon of segment 1", tk.AdvisedBy, tk.Coupons)
	}
	if !holds(after, "1S", "OTHER1") || !holds(after, "1V", "ISS999") {
		t.Errorf("the booking lost a locator: %+v, want the issuer's and the other writer's", after.Locators)
	}
	if res := lastTKCRES(t, sent, "AA"); res == nil || res.Refusal != "" {
		t.Errorf("the answer to the advice: %+v, want an acceptance", res)
	}
}

// The other writer can be a second copy of the advice. The document is then
// in the booking when the gateway reads it again, and it is not recorded
// twice.
func TestAnAdviceThatAnotherWriterRecordedIsNotRecordedTwice(t *testing.T) {
	gw, sent := ticketControlNode(t)
	ctx := context.Background()
	advisedBooking(t, gw, "ADV102")
	number, raw := advice(t)
	race := &racingStore{Store: gw.Store, left: 1, other: func(rec *pnr.PNR) {
		rec.Tickets = append(rec.Tickets, pnr.Ticket{Number: number, IssuedBy: "1V"})
	}}
	gw.Store = race

	if _, err := gw.Ingest(ctx, "AA", raw); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	after, err := gw.Store.GetPNR(ctx, "ADV102")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tickets) != 1 {
		t.Errorf("the booking has %d documents, want the 1 that the other writer recorded: %+v", len(after.Tickets), after.Tickets)
	}
	if res := lastTKCRES(t, sent, "AA"); res == nil || res.Refusal != "" {
		t.Errorf("the answer to the advice: %+v, want an acceptance", res)
	}
}

// A booking that another writer changes before each write is given up after
// 5 attempts. The advice goes to the dead letter queue with the store's
// conflict as its error: the operator sees why.
func TestAnAdviceIsGivenUpAfterFiveConflicts(t *testing.T) {
	gw, _ := ticketControlNode(t)
	ctx := context.Background()
	advisedBooking(t, gw, "ADV103")
	race := &racingStore{Store: gw.Store, left: 100, other: func(rec *pnr.PNR) {
		rec.Locators = append(rec.Locators, pnr.ExternalLocator{Owner: "1S", Value: "AGAIN"})
	}}
	gw.Store = race
	_, raw := advice(t)

	res, err := gw.Ingest(ctx, "AA", raw)
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if res.Status != store.StatusDLQ || !errors.Is(res.Err, store.ErrConflict) {
		t.Fatalf("the advice ended %q with %v, want the dead letter queue and the store's version conflict", res.Status, res.Err)
	}
	if race.conflicts != 5 {
		t.Errorf("the gateway tried %d times, want 5", race.conflicts)
	}
	race.left = 0
	after, err := gw.Store.GetPNR(ctx, "ADV103")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tickets) != 0 {
		t.Errorf("a document was recorded: %+v", after.Tickets)
	}
}

// A coupon status change is made when another writer changed the booking
// first. AA reports coupon 1 of the document as flown. The other writer puts
// a locator against the booking between the gateway's read and its write. The
// coupon is flown, the locator is kept, and AA is told that the change was
// made. Until v0.1.122 AA was told that the change could not be recorded, and
// the coupon stayed open.
func TestACouponChangeIsMadeAfterAnotherWriter(t *testing.T) {
	gw, sent := ticketControlNode(t)
	ctx := context.Background()
	rec := ticketedInterline(t, gw, "TKC101")
	number := rec.Tickets[0].Number
	race := &racingStore{Store: gw.Store, left: 1, other: anotherLocator}
	gw.Store = race

	if _, err := gw.Ingest(ctx, "AA", tkcreq(t, number, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if race.conflicts != 1 {
		t.Fatalf("the gateway's writes met %d conflicts, want 1", race.conflicts)
	}
	after, err := gw.Store.GetPNR(ctx, "TKC101")
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Tickets[0].Coupons[0].Status; got != pnr.CouponFlown {
		t.Errorf("coupon 1 is %q, want flown", got)
	}
	if !holds(after, "1S", "OTHER1") {
		t.Errorf("the booking lost the other writer's locator: %+v", after.Locators)
	}
	res := lastTKCRES(t, sent, "AA")
	if res == nil || res.Refusal != "" || len(res.Coupons) != 1 || res.Coupons[0].Status != pnr.CouponFlown {
		t.Errorf("the answer to AA: %+v, want coupon 1 flown and no refusal", res)
	}
}

// A coupon change on a booking that another writer changes before each write
// is refused after 5 attempts, and the coupon is as it was.
func TestACouponChangeIsRefusedAfterFiveConflicts(t *testing.T) {
	gw, sent := ticketControlNode(t)
	ctx := context.Background()
	rec := ticketedInterline(t, gw, "TKC102")
	number := rec.Tickets[0].Number
	was := rec.Tickets[0].Coupons[0].Status
	race := &racingStore{Store: gw.Store, left: 100, other: func(rec *pnr.PNR) {
		rec.Locators = append(rec.Locators, pnr.ExternalLocator{Owner: "1S", Value: "AGAIN"})
	}}
	gw.Store = race

	if _, err := gw.Ingest(ctx, "AA", tkcreq(t, number, "AA", 1, pnr.CouponFlown)); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	if race.conflicts != 5 {
		t.Errorf("the gateway tried %d times, want 5", race.conflicts)
	}
	race.left = 0
	after, err := gw.Store.GetPNR(ctx, "TKC102")
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Tickets[0].Coupons[0].Status; got != was {
		t.Errorf("coupon 1 is %q, want %q as it was", got, was)
	}
	if res := lastTKCRES(t, sent, "AA"); res == nil || !strings.EqualFold(res.Refusal, "could not record the change") || len(res.Coupons) != 0 {
		t.Errorf("the answer to AA: %+v, want the refusal", res)
	}
}
