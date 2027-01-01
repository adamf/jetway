package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/airimp"
	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/iatci"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/typeb"
)

// sellingNode is hostNode with the carrier IB on an EDIFACT link. BA sells
// flights that AA and IB fly: AA is on a teletype link.
func sellingNode(t *testing.T) (*Gateway, *sentTo) {
	t.Helper()
	gw, sent, _ := hostNode(t)
	gw.AddPeer(&Peer{Name: "IB", Carrier: "IB", Format: store.FormatEDIFACT, TTYAddress: "MADRMIB"})
	return gw, sent
}

// soldUnderBA is a booking that the system 1J made at BA, which the system
// knows as SYS001: ADAM and BETH on BA4100 from London to New York on 16
// December. BA sells BA4100 and does not fly it. The carrier op flies it
// as its own 0100, and BA's record holds that leg with the status given,
// as the operating leg of the first segment.
func soldUnderBA(t *testing.T, gw *Gateway, locator, op, legStatus string) {
	t.Helper()
	now := time.Now().UTC()
	seg := func(ref int, carrier, number, status string, legOf int) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: carrier, FlightNum: number, Class: "Y", Board: "LHR", Off: "JFK",
			Status: status, Seats: 2, WireDate: soon, Depart: now.AddDate(0, 1, 0), LegOf: legOf}
	}
	rec := &pnr.PNR{
		RecordLocator: locator, Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Origin:     pnr.Origin{Party: "1J", Channel: "edifact"},
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM"}, {Ref: 2, Surname: "FLETCHER", Given: "BETH"}},
		Segments:   []pnr.Segment{seg(1, "BA", "4100", "HK", 0), seg(2, op, "0100", legStatus, 1)},
		Locators:   []pnr.ExternalLocator{{Owner: "1J", Value: "SYS001"}},
	}
	if err := gw.Store.CreatePNR(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}
}

// advised is the system 1J telling BA that a document covers the booking
// that the system knows as SYS001, for 1 traveller.
func advised(t *testing.T, gw *Gateway, serial, given string) {
	t.Helper()
	ic, err := padis.BuildTKCREQ(
		&pnr.PNR{RecordLocator: "SYS001", Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: given}}}, doc(serial), 1,
		[]padis.CouponRef{{Number: 1, Status: pnr.CouponOpen}}, padis.BuildOptions{
			Sender: edifact.Party{ID: "1J", Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
			ControlRef: (&Gateway{}).nextControlRef(), MessageRef: "1",
		})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := gw.Ingest(context.Background(), "1J", raw); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("the advice of %s: %+v %v", serial, res, err)
	}
}

// last is the last message that went down a link, as text.
func last(sent *sentTo, link string) string {
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if n := len(sent.msgs[link]); n > 0 {
		return string(sent.msgs[link][n-1])
	}
	return ""
}

// A carrier that sells a flight passes the ticket on to the carrier that
// flies it. The system 1J ticketed a booking on BA4100, which AA flies as
// AA0100, and advises BA of ADAM's document and then of BETH's. BA records
// each against BA4100, with 1J as the party that advised it.
//
// BA tells AA of each document, in a teletype message for 1 traveller: an
// SSR TKNE that names AA's own flight, AA0100, and the document with its
// coupon. That is 2 messages to AA. 1J has its 2 answers and no advice
// back. Until v0.1.129 AA was sent nothing, and flew 2 passengers whose
// tickets it did not have.
//
// IB is on an EDIFACT link, and flies the flight in a second booking: it
// is told with a ticket control request that has the document, its 1
// coupon, the traveller and BA's locator.
func TestTheCarrierThatSellsPassesTheTicketOnToTheCarrierThatFlies(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT001", "AA", "HK")
	advised(t, gw, "1000000001", "ADAM")
	if n := sent.count("AA"); n != 1 {
		t.Fatalf("AA was sent %d messages after the first advice, want 1", n)
	}
	text := last(sent, "AA")
	for _, want := range []string{"SSR TKNE AA HK1 LHRJFK0100Y" + soon, "/1251000000001C1", "1FLETCHER/ADAM"} {
		if !strings.Contains(text, want) {
			t.Errorf("the advice to AA does not have %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "4100") || strings.Contains(text, "BETH") {
		t.Errorf("the advice to AA names BA's flight number or the other traveller:\n%s", text)
	}
	advised(t, gw, "1000000002", "BETH")
	if n := sent.count("AA"); n != 2 || !strings.Contains(last(sent, "AA"), "/1251000000002C1") || !strings.Contains(last(sent, "AA"), "1FLETCHER/BETH") {
		t.Errorf("AA was sent %d messages, the last of them:\n%s\nwant 2, the second with BETH's document", n, last(sent, "AA"))
	}
	if n := sent.count("1J"); n != 2 {
		t.Errorf("1J was sent %d messages, want its 2 answers", n)
	}
	rec, _ := gw.Store.GetPNR(ctx, "MKT001")
	if len(rec.Tickets) != 2 || rec.Tickets[0].AdvisedBy != "1J" || rec.Tickets[0].Coupons[0].SegmentRef != 1 || rec.Tickets[1].PaxRef != 2 {
		t.Errorf("BA's record has the documents %+v, want 2 that 1J advised, each with a coupon for BA4100", rec.Tickets)
	}
	if items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueDivergence}); len(items) != 0 {
		t.Errorf("the divergences are %+v, want none", items)
	}

	gw, sent = sellingNode(t)
	soldUnderBA(t, gw, "MKT002", "IB", "HK")
	advised(t, gw, "1000000001", "ADAM")
	if n := sent.count("IB"); n != 1 {
		t.Fatalf("IB was sent %d messages, want 1", n)
	}
	ic, err := edifact.Parse([]byte(last(sent, "IB")), edifact.ParseOptions{})
	if err != nil || len(ic.Messages) != 1 || ic.Messages[0].ID().Type != padis.MsgTKCREQ {
		t.Fatalf("the message to IB: %v\n%s", err, last(sent, "IB"))
	}
	tc, err := padis.ParseTicketControl(ic.Messages[0])
	if err != nil || tc.Number != doc("1000000001") || len(tc.Coupons) != 1 || tc.Coupons[0].Number != 1 || tc.Coupons[0].Status != pnr.CouponOpen ||
		tc.Locator != "MKT002" || tc.Surname != "FLETCHER" || tc.Given != "ADAM" {
		t.Errorf("the advice to IB: %+v %v, want 125-1000000001 with coupon 1 open, for FLETCHER/ADAM of MKT002", tc, err)
	}
}

// reply is the answer of AA for its flight AA0100 in the booking that BA
// knows as a locator and AA as AAREC1, as a teletype message to BA.
func reply(t *testing.T, locator, action string, hour int) []byte {
	t.Helper()
	text := airimp.Build("",
		&airimp.Segment{Carrier: "AA", FlightNum: "0100", Class: "Y", Date: soon, Board: "LHR", Off: "JFK", Action: airimp.ActionCode(action), Seats: 2},
		&airimp.Name{Count: 2, Surname: "FLETCHER", Givens: []string{"ADAM", "BETH"}},
		&airimp.Locator{Carrier: "AA", Value: "AAREC1"}, &airimp.Locator{Carrier: "BA", Value: locator})
	msg := &typeb.Message{Priority: "QU", Destinations: []typeb.Address{mustAddress("LHRRMBA")}, Origin: mustAddress("DFWRMAA"),
		OriginTime: typeb.OriginTime{Present: true, Day: 1, Hour: hour}, Text: text}
	raw, err := msg.Encode(typeb.EncodeOptions{Charset: typeb.CharsetITA2, CRLF: true})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The carrier that flies is told when it has the record. BA has asked AA
// for the leg, and AA has not answered: the leg is HN. 1J advises BA of
// the 2 documents. BA tells AA nothing yet: AA may not have the record.
//
// AA then confirms the leg. BA tells AA of both documents, with 2
// messages. A second message of AA about the leg brings nothing new, and
// BA sends no advice again.
//
// A leg that was sold from availability is HK from the start. BA tells AA
// of each document when the document comes, and again when AA's first
// answer brings AA's own locator: AA may not have had the record the first
// time. AA has a document that it is told of 2 times once.
func TestTheCarrierThatFliesIsToldWhenItHasTheRecord(t *testing.T) {
	for _, c := range []struct{ leg, answer string }{{"HN", "KK"}, {"HK", "KK"}} {
		gw, sent := sellingNode(t)
		ctx := context.Background()
		soldUnderBA(t, gw, "MKT003", "AA", c.leg)
		advised(t, gw, "1000000001", "ADAM")
		advised(t, gw, "1000000002", "BETH")
		want := 0
		if c.leg == "HK" {
			// A leg that is held is a leg whose carrier can be told.
			want = 2
		}
		if n := sent.count("AA"); n != want {
			t.Fatalf("with the leg at %s AA was sent %d messages before it answered, want %d", c.leg, n, want)
		}
		before := sent.count("AA")
		if res, err := gw.Ingest(ctx, "AA", reply(t, "MKT003", c.answer, 12)); err != nil || res.Status != store.StatusApplied {
			t.Fatalf("AA's answer: %+v %v", res, err)
		}
		rec, _ := gw.Store.GetPNR(ctx, "MKT003")
		if got := rec.Segments[1].Status; got != "HK" {
			t.Fatalf("the leg is %s after AA's answer, want HK", got)
		}
		tkne := 0
		sent.mu.Lock()
		for _, raw := range sent.msgs["AA"][before:] {
			if strings.Contains(string(raw), "SSR TKNE AA HK1 LHRJFK0100Y"+soon) {
				tkne++
			}
		}
		sent.mu.Unlock()
		if tkne != 2 {
			t.Errorf("with the leg at %s AA was told of %d documents after its answer, want 2", c.leg, tkne)
		}
		before = sent.count("AA")
		if res, err := gw.Ingest(ctx, "AA", reply(t, "MKT003", c.answer, 13)); err != nil || res.Status != store.StatusApplied {
			t.Fatalf("AA's second message: %+v %v", res, err)
		}
		sent.mu.Lock()
		for _, raw := range sent.msgs["AA"][before:] {
			if strings.Contains(string(raw), "SSR TKNE") {
				t.Errorf("a second message of AA made BA send the advice again:\n%s", raw)
			}
		}
		sent.mu.Unlock()
	}
}

// A document that BA issues itself is passed on too. BA's own site sold
// BA4100, which AA flies. BA issues the 2 tickets. Each has 1 coupon, for
// BA4100: the leg is the same flight and has no coupon of its own. AA is
// told of each document, as a coupon for AA0100, and the record is
// ticketed. A leg that is cancelled, and a leg that BA flies
// itself, are told to nobody.
func TestADocumentOfTheCarriersOwnIssueIsPassedOn(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT004", "AA", "HK")
	issued, err := gw.IssueTickets(ctx, "MKT004", IssueOptions{AirlineCode: "125", IssuedBy: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if len(issued.Tickets) != 2 || len(issued.Tickets[0].Coupons) != 1 || issued.Tickets[0].Coupons[0].SegmentRef != 1 || !issued.Ticketed() {
		t.Errorf("BA issued %+v, ticketed %v; want 2 documents of 1 coupon for BA4100, and a ticketed record", issued.Tickets, issued.Ticketed())
	}
	tkne := 0
	sent.mu.Lock()
	for _, raw := range sent.msgs["AA"] {
		if strings.Contains(string(raw), "SSR TKNE AA HK1 LHRJFK0100Y"+soon) {
			tkne++
		}
	}
	sent.mu.Unlock()
	if tkne != 2 {
		t.Errorf("AA was told of %d documents for its leg, want 2", tkne)
	}
	for _, leg := range []struct{ carrier, status string }{{"AA", "XX"}, {"BA", "HK"}} {
		gw, sent := sellingNode(t)
		soldUnderBA(t, gw, "MKT005", leg.carrier, leg.status)
		advised(t, gw, "1000000001", "ADAM")
		if n := sent.count("AA") + sent.count("IB") + sent.count("net"); n != 0 {
			t.Errorf("with the leg of %s at %s %d messages went to a carrier, want none", leg.carrier, leg.status, n)
		}
	}
}

// from is a ticket control request from a carrier to BA that gives coupon
// 1 of a document a status.
func from(t *testing.T, carrier, serial string, status pnr.CouponStatus) []byte {
	t.Helper()
	ic, err := padis.BuildTKCREQ(nil, doc(serial), 1, []padis.CouponRef{{Number: 1, Status: status}}, padis.BuildOptions{
		Sender: edifact.Party{ID: carrier, Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
		ControlRef: (&Gateway{}).nextControlRef(), MessageRef: "1"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The word of a codeshare coupon goes from the carrier that flies to the
// carrier that sold, and from there to the system that issued the
// document. IB flies BA4100 as IB0100. 1J advised BA of ADAM's document,
// and BA passed it on.
//
// IB tells BA that it has the coupon (A): the coupon is of BA4100, and IB
// may change it because BA's record holds IB's leg of that flight. BA's
// copy reads A, and BA tells 1J the same with a ticket control request.
// IB then tells BA that the coupon is flown (F), and BA tells 1J. That is
// 2 requests to 1J, after the answer to its advice.
//
// AA flies no leg of the booking: its word is refused, and 1J hears
// nothing of it. 1J's own word about its document is not sent back to 1J.
func TestTheWordOfACodeshareCouponGoesToThePartyThatIssuedIt(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT006", "IB", "HK")
	advised(t, gw, "1000000001", "ADAM")
	told := func() []pnr.CouponStatus {
		var out []pnr.CouponStatus
		sent.mu.Lock()
		defer sent.mu.Unlock()
		for _, raw := range sent.msgs["1J"] {
			ic, err := edifact.Parse(raw, edifact.ParseOptions{})
			if err != nil || len(ic.Messages) == 0 || ic.Messages[0].ID().Type != padis.MsgTKCREQ {
				continue
			}
			tc, err := padis.ParseTicketControl(ic.Messages[0])
			if err != nil || tc.Number != doc("1000000001") || len(tc.Coupons) != 1 {
				t.Fatalf("a request to 1J: %+v %v", tc, err)
			}
			out = append(out, tc.Coupons[0].Status)
		}
		return out
	}
	for i, status := range []pnr.CouponStatus{pnr.CouponAirport, pnr.CouponFlown} {
		res, err := gw.Ingest(ctx, "IB", from(t, "IB", "1000000001", status))
		if err != nil || res.Status != store.StatusApplied {
			t.Fatalf("IB's word that the coupon is %s: %+v %v", status, res, err)
		}
		if got := coupons(t, gw, "MKT006"); got != string(status) {
			t.Fatalf("BA's copy has the coupon at %q after IB's word, want %s", got, status)
		}
		if got := told(); len(got) != i+1 || got[i] != status {
			t.Fatalf("1J was told %v after IB's word that the coupon is %s", got, status)
		}
	}
	// A flown coupon: AA's word, and 1J's own, change nothing and reach
	// nobody. A second booking has the coupon open.
	gw, sent = sellingNode(t)
	soldUnderBA(t, gw, "MKT007", "IB", "HK")
	advised(t, gw, "1000000001", "ADAM")
	if _, err := gw.Ingest(ctx, "AA", from(t, "AA", "1000000001", pnr.CouponAirport)); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "MKT007"); got != "O" || len(told()) != 0 {
		t.Errorf("after AA's word the coupon is %q and 1J was told %v, want O and nothing", got, told())
	}
	if _, err := gw.Ingest(ctx, "1J", from(t, "1J", "1000000001", pnr.CouponAirport)); err != nil {
		t.Fatal(err)
	}
	if got := told(); len(got) != 0 {
		t.Errorf("1J's own word about its document was sent back to it: %v", got)
	}
}

// A request that comes down a network's link is passed on down that link.
// BA's link "net" names no carrier. IB's word of the coupon comes down it,
// and BA tells 1J down the same link, in an interchange that is addressed
// to 1J.
func TestTheWordOfACouponGoesOnDownTheNetworksLink(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT008", "IB", "HK")
	advised(t, gw, "1000000001", "ADAM")
	before := sent.count("1J")
	if res, err := gw.Ingest(ctx, "net", from(t, "IB", "1000000001", pnr.CouponFlown)); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("IB's word over the network: %+v %v", res, err)
	}
	if got := coupons(t, gw, "MKT008"); got != "F" {
		t.Fatalf("BA's copy has the coupon at %q, want F", got)
	}
	if n := sent.count("1J"); n != before {
		t.Errorf("%d messages went down 1J's own link, want none: the word came over the network", n-before)
	}
	found := false
	sent.mu.Lock()
	for _, raw := range sent.msgs["net"] {
		ic, err := edifact.Parse(raw, edifact.ParseOptions{})
		if err != nil || len(ic.Messages) == 0 || ic.Messages[0].ID().Type != padis.MsgTKCREQ {
			continue
		}
		if tc, err := padis.ParseTicketControl(ic.Messages[0]); err == nil && ic.Recipient().ID == "1J" && tc.Coupons[0].Status == pnr.CouponFlown {
			found = true
		}
	}
	sent.mu.Unlock()
	if !found {
		t.Error("no ticket control request to 1J went down the network's link")
	}
}

// AddSegment makes the operating leg of a segment. The leg names a
// segment of the record: a reference that the record does not have is
// refused.
func TestAddSegmentMakesTheOperatingLeg(t *testing.T) {
	gw, _ := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT009", "AA", "XX")
	leg := BookingSegment{Carrier: "IB", FlightNum: "0100", Class: "Y", Date: soon, Board: "LHR", Off: "JFK", Seats: 2, LegOf: 1}
	rec, err := gw.AddSegment(ctx, "MKT009", leg, "codeshare", "operating leg of BA4100")
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.Segments[len(rec.Segments)-1]; got.Carrier != "IB" || got.LegOf != 1 {
		t.Errorf("the new segment is %+v, want IB's leg of segment 1", got)
	}
	leg.LegOf, leg.FlightNum = 9, "0200"
	if _, err := gw.AddSegment(ctx, "MKT009", leg, "codeshare", ""); err == nil || !strings.Contains(err.Error(), "no air segment 9") {
		t.Errorf("a leg of a segment that the record does not have: %v, want a refusal", err)
	}
}

// tkneTo counts the teletype advices of a document that went down a link,
// from a number of messages on.
func tkneTo(sent *sentTo, link string, from int) int {
	sent.mu.Lock()
	defer sent.mu.Unlock()
	n := 0
	for _, raw := range sent.msgs[link][from:] {
		if strings.Contains(string(raw), "SSR TKNE") {
			n++
		}
	}
	return n
}

// tkcreqTo is the ticket control requests that went down a link.
func tkcreqTo(t *testing.T, sent *sentTo, link string) []*padis.TicketControl {
	t.Helper()
	sent.mu.Lock()
	defer sent.mu.Unlock()
	var out []*padis.TicketControl
	for _, raw := range sent.msgs[link] {
		ic, err := edifact.Parse(raw, edifact.ParseOptions{})
		if err != nil || len(ic.Messages) == 0 || ic.Messages[0].ID().Type != padis.MsgTKCREQ {
			continue
		}
		tc, err := padis.ParseTicketControl(ic.Messages[0])
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, tc)
	}
	return out
}

func divergences(t *testing.T, gw *Gateway) int {
	t.Helper()
	items, err := gw.Store.ListQueue(context.Background(), store.QueueFilter{Queue: store.QueueDivergence})
	if err != nil {
		t.Fatal(err)
	}
	return len(items)
}

// What is passed on, and to whom. Each case is the booking on BA4100 with
// a leg, and 1J's advice of ADAM's document.
//
//   - A leg that the carrier has not answered for, a leg that is
//     cancelled, and a leg that BA flies itself: nobody is told, and
//     nothing is a divergence.
//   - 2 legs, as when 2 flights of the trip are sold under BA's number: AA
//     flies the first and has not answered, and IB flies the second and
//     has. IB is told when the document comes. AA is told when it answers,
//     and IB is not told a second time.
//   - A document that is exchanged: the old document's coupon is not
//     passed on again, and the new document is.
//   - 2 legs that 1 carrier flies: IB is told of the document once, with
//     its 2 coupons.
func TestWhatIsPassedOnAndToWhom(t *testing.T) {
	for _, leg := range []struct{ carrier, status string }{{"AA", "HN"}, {"AA", "XX"}, {"BA", "HK"}} {
		gw, sent := sellingNode(t)
		soldUnderBA(t, gw, "MKT010", leg.carrier, leg.status)
		advised(t, gw, "1000000001", "ADAM")
		if n := sent.count("AA") + sent.count("IB") + sent.count("net"); n != 0 || divergences(t, gw) != 0 {
			t.Errorf("with the leg of %s at %s: %d messages to a carrier and %d divergences, want none", leg.carrier, leg.status, n, divergences(t, gw))
		}
	}

	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT011", "AA", "HN")
	rewrite(t, gw, "MKT011", func(rec *pnr.PNR) {
		second, leg := rec.Segments[0], rec.Segments[1]
		second.Ref, second.FlightNum, second.Board, second.Off = 3, "4200", "JFK", "MAD"
		leg.Ref, leg.Carrier, leg.FlightNum, leg.Board, leg.Off, leg.Status, leg.LegOf = 4, "IB", "0200", "JFK", "MAD", "HK", 3
		rec.Segments = append(rec.Segments, second, leg)
	})
	// The document has a coupon for each of the 2 flights that BA sold.
	ic, err := padis.BuildTKCREQ(
		&pnr.PNR{RecordLocator: "SYS001", Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM"}}}, doc("1000000001"), 2,
		[]padis.CouponRef{{Number: 1, Status: pnr.CouponOpen}, {Number: 2, Status: pnr.CouponOpen}}, padis.BuildOptions{
			Sender: edifact.Party{ID: "1J", Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
			ControlRef: (&Gateway{}).nextControlRef(), MessageRef: "1"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
	if res, err := gw.Ingest(ctx, "1J", raw); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("the advice: %+v %v", res, err)
	}
	rec, _ := gw.Store.GetPNR(ctx, "MKT011")
	if c := rec.Tickets[0].Coupons; len(c) != 2 || c[0].SegmentRef != 1 || c[1].SegmentRef != 3 {
		t.Fatalf("BA recorded the coupons %+v, want coupon 1 for BA4100 and coupon 2 for BA4200", c)
	}
	toIB := tkcreqTo(t, sent, "IB")
	if len(toIB) != 1 || len(toIB[0].Coupons) != 1 || toIB[0].Coupons[0].Number != 2 || !strings.Contains(last(sent, "IB"), "1251000000001:T:2") || tkneTo(sent, "AA", 0) != 0 {
		t.Fatalf("IB was told %+v and AA %d times, want IB told of coupon 2 of 2 and AA of nothing yet", toIB, tkneTo(sent, "AA", 0))
	}
	if res, err := gw.Ingest(ctx, "AA", reply(t, "MKT011", "KK", 12)); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("AA's answer: %+v %v", res, err)
	}
	if got := tkneTo(sent, "AA", 0); got != 1 || len(tkcreqTo(t, sent, "IB")) != 1 || divergences(t, gw) != 0 {
		t.Errorf("after AA's answer AA was told %d times and IB %d, with %d divergences; want 1, 1 and 0", got, len(tkcreqTo(t, sent, "IB")), divergences(t, gw))
	}
	if !strings.Contains(last(sent, "AA"), "/1251000000001C1") {
		t.Errorf("the advice to AA is not of coupon 1:\n%s", last(sent, "AA"))
	}

	gw, sent = sellingNode(t)
	soldUnderBA(t, gw, "MKT020", "IB", "HK")
	rewrite(t, gw, "MKT020", func(rec *pnr.PNR) {
		second, leg := rec.Segments[0], rec.Segments[1]
		second.Ref, second.FlightNum, second.Board, second.Off = 3, "4200", "JFK", "MAD"
		leg.Ref, leg.FlightNum, leg.Board, leg.Off, leg.LegOf = 4, "0200", "JFK", "MAD", 3
		rec.Segments = append(rec.Segments, second, leg)
	})
	if res, err := gw.Ingest(ctx, "1J", raw); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("the advice: %+v %v", res, err)
	}
	if got := tkcreqTo(t, sent, "IB"); len(got) != 1 || len(got[0].Coupons) != 2 || got[0].Coupons[0].Number != 1 || got[0].Coupons[1].Number != 2 {
		t.Errorf("IB was told %+v, want 1 request with the coupons 1 and 2", got)
	}

	gw, sent = sellingNode(t)
	soldUnderBA(t, gw, "MKT012", "AA", "HK")
	if _, err := gw.IssueTickets(ctx, "MKT012", IssueOptions{AirlineCode: "125", IssuedBy: "web"}); err != nil {
		t.Fatal(err)
	}
	before := sent.count("AA")
	if _, err := gw.Exchange(ctx, "MKT012", ExchangeOptions{By: "web", Reason: "a new time"}); err != nil {
		t.Fatal(err)
	}
	if got := tkneTo(sent, "AA", before); got != 2 || divergences(t, gw) != 0 {
		t.Errorf("after the exchange AA was told of %d documents with %d divergences, want the 2 new ones and no divergence", got, divergences(t, gw))
	}
}

// A document of another kind is not passed on, and a coupon with no
// segment has no leg. An EMD that is associated with the coupon of BA4100
// is on the record: the carrier that flies is told of the 2 tickets, and
// not of the EMD.
func TestOnlyATicketIsPassedOn(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT013", "AA", "HK")
	rec, _ := gw.Store.GetPNR(ctx, "MKT013")
	emd := pnr.Ticket{Number: doc("9000000001"), Type: pnr.DocEMDA, PaxRef: 1, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}}}
	if got := gw.adviseLegs(ctx, rec, []pnr.Ticket{emd}, "", "test"); got != 0 || sent.count("AA") != 0 {
		t.Errorf("an EMD was passed on %d times with %d messages, want none", got, sent.count("AA"))
	}
	if legs := legsOf(rec, 0); len(legs) != 0 {
		t.Errorf("a coupon with no segment has the legs %+v, want none", legs)
	}
	if legs := legsOf(rec, 1); len(legs) != 1 || legs[0].Carrier != "AA" {
		t.Errorf("BA4100 has the legs %+v, want AA's", legs)
	}
}

// The party that advised a document is not told of it, and its own word is
// not sent back to it. IB flies the leg, and IB issued the document: IB
// advises BA, and BA sends IB the answer and no advice. IB then says that
// the coupon is under its airport control: BA's copy reads A, and BA sends
// IB the answer and no request.
func TestThePartyThatAdvisedIsNotToldItsOwnWord(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT014", "IB", "HK")
	rewrite(t, gw, "MKT014", func(rec *pnr.PNR) { rec.Locators = []pnr.ExternalLocator{{Owner: "IB", Value: "SYS001"}} })
	ic, err := padis.BuildTKCREQ(
		&pnr.PNR{RecordLocator: "SYS001", Passengers: []pnr.Passenger{{Ref: 1, Surname: "FLETCHER", Given: "ADAM"}}}, doc("1000000001"), 1,
		[]padis.CouponRef{{Number: 1, Status: pnr.CouponOpen}}, padis.BuildOptions{
			Sender: edifact.Party{ID: "IB", Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
			ControlRef: (&Gateway{}).nextControlRef(), MessageRef: "1"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
	if res, err := gw.Ingest(ctx, "IB", raw); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("IB's advice: %+v %v", res, err)
	}
	if got := tkcreqTo(t, sent, "IB"); len(got) != 0 {
		t.Errorf("BA passed IB's own document back to IB: %+v", got)
	}
	if res, err := gw.Ingest(ctx, "IB", from(t, "IB", "1000000001", pnr.CouponAirport)); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("IB's word: %+v %v", res, err)
	}
	if got := coupons(t, gw, "MKT014"); got != "A" {
		t.Errorf("BA's copy has the coupon at %q, want A", got)
	}
	if got := tkcreqTo(t, sent, "IB"); len(got) != 0 || divergences(t, gw) != 0 {
		t.Errorf("BA sent IB's own word back to IB: %+v, with %d divergences", got, divergences(t, gw))
	}
}

// The carrier of a leg that is cancelled does not fly the flight: its word
// about the coupon is refused. IB's leg of BA4100 was cancelled, and AA
// flies the flight now.
func TestTheCarrierOfACancelledLegDoesNotChangeTheCoupon(t *testing.T) {
	gw, _ := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT015", "IB", "XX")
	rewrite(t, gw, "MKT015", func(rec *pnr.PNR) {
		leg := rec.Segments[1]
		leg.Ref, leg.Carrier, leg.Status = 3, "AA", "HK"
		rec.Segments = append(rec.Segments, leg)
	})
	advised(t, gw, "1000000001", "ADAM")
	if _, err := gw.Ingest(ctx, "IB", from(t, "IB", "1000000001", pnr.CouponAirport)); err != nil {
		t.Fatal(err)
	}
	if got := coupons(t, gw, "MKT015"); got != "O" {
		t.Errorf("after the word of the carrier of the cancelled leg the coupon is %q, want O", got)
	}
}

// An answer is a message that confirms the leg, or the first that brings
// the carrier's own locator, and it is the answer of the carrier that
// sent it.
//
//   - BA has AA's locator already, and the leg is HN: AA's confirmation is
//     the answer.
//   - The answer comes down a network's link, from AA's address.
//   - The answer comes down AA's own link from an address of another
//     carrier: the link says whose it is.
//   - The leg is held from the start, and the answer comes down a
//     network's link: AA was told when the document came, and is told
//     again when its answer brings its locator.
func TestWhichMessageIsTheAnswerOfTheCarrierThatFlies(t *testing.T) {
	for _, c := range []struct {
		name, link, origin, leg string
		want                    int
	}{
		{"AA's locator is known", "AA", "DFWRMAA", "HN", 1}, {"over the network", "typeb-net", "DFWRMAA", "HN", 1}, {"from another address", "AA", "DFWRMZZ", "HN", 1},
		{"over the network, with the leg held", "typeb-net", "DFWRMAA", "HK", 2},
	} {
		gw, sent := sellingNode(t)
		// The link to the network carries the words of each carrier, and
		// says so (speaks.go).
		gw.AddPeer(&Peer{Name: "typeb-net", Format: store.FormatTypeB, TTYAddress: "XCHDD1X", SpeaksFor: []string{"*"}})
		ctx := context.Background()
		soldUnderBA(t, gw, "MKT016", "AA", c.leg)
		if c.name == "AA's locator is known" {
			rewrite(t, gw, "MKT016", func(rec *pnr.PNR) {
				rec.Locators = append(rec.Locators, pnr.ExternalLocator{Owner: "AA", Value: "AAREC1"})
			})
		}
		advised(t, gw, "1000000001", "ADAM")
		raw := reply(t, "MKT016", "KK", 12)
		raw = []byte(strings.Replace(string(raw), "DFWRMAA", c.origin, 1))
		if res, err := gw.Ingest(ctx, c.link, raw); err != nil || res.Status != store.StatusApplied {
			t.Fatalf("%s: AA's answer: %+v %v", c.name, res, err)
		}
		if got := tkneTo(sent, "AA", 0); got != c.want {
			t.Errorf("%s: AA was told %d times, want %d", c.name, got, c.want)
		}
	}
}

// A document that comes in a teletype message is passed on too. AA issued
// the ticket and tells BA with an SSR TKNE. IB flies the leg, and BA tells
// IB with a ticket control request.
func TestADocumentThatATeletypeMessageBringsIsPassedOn(t *testing.T) {
	gw, sent := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT017", "IB", "HK")
	rewrite(t, gw, "MKT017", func(rec *pnr.PNR) { rec.Locators = []pnr.ExternalLocator{{Owner: "AA", Value: "AAREC1"}} })
	rec, _ := gw.Store.GetPNR(ctx, "MKT017")
	theirs := *rec
	theirs.RecordLocator, theirs.Origin.Party = "AAREC1", "AA"
	theirs.Locators = []pnr.ExternalLocator{{Owner: "BA", Value: "MKT017"}}
	theirs.Passengers = theirs.Passengers[:1]
	tk := pnr.Ticket{Number: pnr.TicketNumber{AirlineCode: "001", Serial: "2000000001"}, PaxRef: 1, Coupons: []pnr.Coupon{{Number: 1, SegmentRef: 1, Status: pnr.CouponOpen}}}
	msg := &typeb.Message{Priority: "QU", Destinations: []typeb.Address{mustAddress("LHRRMBA")}, Origin: mustAddress("DFWRMAA"),
		OriginTime: typeb.OriginTime{Present: true, Day: 1, Hour: 12}, Text: airimp.BuildTicketAdvice(&theirs, "BA", tk)}
	raw, err := msg.Encode(typeb.EncodeOptions{Charset: typeb.CharsetITA2, CRLF: true})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := gw.Ingest(ctx, "AA", raw); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("AA's advice: %+v %v", res, err)
	}
	got := tkcreqTo(t, sent, "IB")
	if len(got) != 1 || got[0].Number.Compact() != "0012000000001" || len(got[0].Coupons) != 1 {
		t.Errorf("IB was told %+v, want AA's document 001-2000000001 with 1 coupon", got)
	}
}

// The word of a coupon goes on down a network's link as an EDIFACT
// interchange, whatever the link carries for reservations. The link
// "typeb-net" names no carrier and is a teletype link.
func TestTheWordGoesOnAsEDIFACTDownATeletypeNetwork(t *testing.T) {
	gw, sent := sellingNode(t)
	// The link to the network carries the word of each carrier, and says
	// so (speaks.go).
	gw.AddPeer(&Peer{Name: "typeb-net", Format: store.FormatTypeB, TTYAddress: "XCHDD1X", SpeaksFor: []string{"*"}})
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT018", "IB", "HK")
	advised(t, gw, "1000000001", "ADAM")
	if res, err := gw.Ingest(ctx, "typeb-net", from(t, "IB", "1000000001", pnr.CouponFlown)); err != nil || res.Status != store.StatusApplied {
		t.Fatalf("IB's word over the network: %+v %v", res, err)
	}
	if got := tkcreqTo(t, sent, "typeb-net"); len(got) != 1 || got[0].Coupons[0].Status != pnr.CouponFlown || divergences(t, gw) != 0 {
		t.Errorf("down the network went %+v with %d divergences, want 1 request that the coupon is flown", got, divergences(t, gw))
	}
}

// On a link that names no carrier, the party of a message of ticket
// control is the sender of its interchange, which the message says. The
// link is held to the carriers that it speaks for: until v0.1.146 a
// network link with a list of carriers said a coupon's status as any
// carrier.
func TestANetworkLinkSaysACouponsStatusForItsOwnCarriers(t *testing.T) {
	ctx := context.Background()
	for link, ok := range map[string]bool{"ib-net": true, "aa-net": false, "quiet-net": false} {
		gw, _ := sellingNode(t)
		gw.AddPeer(&Peer{Name: "ib-net", Format: store.FormatTypeB, TTYAddress: "XCHDD1X", SpeaksFor: []string{"IB"}})
		gw.AddPeer(&Peer{Name: "aa-net", Format: store.FormatTypeB, TTYAddress: "XCHDD2X", SpeaksFor: []string{"AA"}})
		gw.AddPeer(&Peer{Name: "quiet-net", Format: store.FormatTypeB, TTYAddress: "XCHDD3X"})
		soldUnderBA(t, gw, "MKT018", "IB", "HK")
		advised(t, gw, "1000000001", "ADAM")
		res, err := gw.Ingest(ctx, link, from(t, "IB", "1000000001", pnr.CouponFlown))
		if err != nil {
			t.Fatal(err)
		}
		if ok && res.Status != store.StatusApplied {
			t.Errorf("IB's word on the link %s, which speaks for IB: %s, %v; want applied", link, res.Status, res.Err)
		}
		if !ok && (res.Err == nil || !strings.Contains(res.Err.Error(), "the link "+link+" does not speak for the carrier IB: its ticket control is refused")) {
			t.Errorf("IB's word on the link %s: %s, %v; want a refusal that names the link and IB", link, res.Status, res.Err)
		}
	}
}

// On a link that names no carrier, the party of the answer to a through
// check-in is the sender of its interchange, and the link is held to the
// carriers that it speaks for. The node passes the answer to its
// departure control only from a link that speaks for that carrier.
func TestANetworkLinkGivesTheAnswerToAThroughCheckInForItsOwnCarriers(t *testing.T) {
	ctx := context.Background()
	answer := func(from string) []byte {
		ic, err := iatci.BuildDCRCKA(&iatci.CheckInResponse{Status: "H", Flight: iatci.Flight{Carrier: from, Number: "100"}}, padis.BuildOptions{
			Sender: edifact.Party{ID: from, Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
			ControlRef: "REF1", MessageRef: "1", Charset: edifact.CharsetUNOA,
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true, Charset: edifact.CharsetUNOA})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for link, ok := range map[string]bool{"ib-net": true, "aa-net": false, "quiet-net": false} {
		gw, _ := sellingNode(t)
		gw.AddPeer(&Peer{Name: "ib-net", Format: store.FormatEDIFACT, TTYAddress: "XCHDD1X", SpeaksFor: []string{"IB"}})
		gw.AddPeer(&Peer{Name: "aa-net", Format: store.FormatEDIFACT, TTYAddress: "XCHDD2X", SpeaksFor: []string{"AA"}})
		gw.AddPeer(&Peer{Name: "quiet-net", Format: store.FormatEDIFACT, TTYAddress: "XCHDD3X"})
		heard := 0
		gw.ThroughCheckInResponses = func(context.Context, *Peer, *iatci.CheckInResponse) { heard++ }
		res, err := gw.Ingest(ctx, link, answer("IB"))
		if err != nil {
			t.Fatal(err)
		}
		if ok && (res.Status != store.StatusApplied || heard != 1) {
			t.Errorf("IB's answer on the link %s, which speaks for IB: %s, %v, heard %d times; want applied and heard 1 time", link, res.Status, res.Err, heard)
		}
		if !ok && (heard != 0 || res.Err == nil || !strings.Contains(res.Err.Error(), "the link "+link+" does not speak for the carrier IB: its answer to a through check-in is refused")) {
			t.Errorf("IB's answer on the link %s: %s, %v, heard %d times; want a refusal that names the link and IB, and heard 0 times", link, res.Status, res.Err, heard)
		}
	}
}

// The operating leg is the leg of an air segment.
func TestAnOperatingLegIsTheLegOfAFlight(t *testing.T) {
	gw, _ := sellingNode(t)
	ctx := context.Background()
	soldUnderBA(t, gw, "MKT019", "AA", "XX")
	rewrite(t, gw, "MKT019", func(rec *pnr.PNR) {
		rec.Segments = append(rec.Segments, pnr.Segment{Ref: 3, Type: pnr.SegmentSurface, Board: "JFK", Off: "EWR"})
	})
	leg := BookingSegment{Carrier: "IB", FlightNum: "0100", Class: "Y", Date: soon, Board: "LHR", Off: "JFK", Seats: 2, LegOf: 3}
	if _, err := gw.AddSegment(ctx, "MKT019", leg, "codeshare", ""); err == nil || !strings.Contains(err.Error(), "no air segment 3") {
		t.Errorf("a leg of a part by land: %v, want a refusal", err)
	}
}
