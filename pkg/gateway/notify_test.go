package gateway

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// contactRecord is a booking of 2 on a flight from London to New York at
// 09:00. SMITH/JOHN has an e-mail address, and SMITH/ANNE has no contact.
func contactRecord(t *testing.T, gw *Gateway, locator, flight, date, status string) *pnr.PNR {
	t.Helper()
	now := time.Now().UTC()
	contact, err := pnr.ContactSSR(pnr.SSRContactEmail, "BA", 1, "john.smith@example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := &pnr.PNR{
		RecordLocator: locator, Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN", Title: "MR"}, {Ref: 2, Surname: "SMITH", Given: "ANNE", Title: "MRS"}},
		Segments: []pnr.Segment{{
			Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: flight, Class: "Y",
			Board: "LHR", Off: "JFK", Status: status, Seats: 2, WireDate: date, DepartTime: "0900", ArriveTime: "1200",
		}},
		SSRs: []pnr.SSR{contact},
	}
	if err := gw.Store.CreatePNR(context.Background(), rec, nil); err != nil {
		t.Fatal(err)
	}
	return rec
}

// asmAt is a schedule message from BA with the origin time given: the
// same change sent a second time is a second message.
func asmAt(hhmm, text string) []byte {
	return []byte("QU LONRM1J\n.LHRRMBA 12" + hhmm + "\n" + text + "\n")
}

type taken struct{ notices []notify.Notice }

// namesOf is the passengers of a notice, with a plus sign between them.
func namesOf(n notify.Notice) string {
	var names []string
	for _, p := range n.Passengers {
		names = append(names, p.Name)
	}
	return strings.Join(names, "+")
}

func (k *taken) Deliver(_ context.Context, n notify.Notice) error {
	k.notices = append(k.notices, n)
	return nil
}

// A node with a notifier tells the passengers of each booking that a
// schedule message touches. 3 bookings hold BA0117 on 16 December: 1 is
// confirmed, 1 is on the waitlist, and 1 was refused by the carrier.
// Another holds the flight on 17 December.
//
// ASM CNL for 16 December: JOHN of the confirmed booking and JOHN of the
// waitlisted one are told, 2 notices, and ANNE of each has no contact. The
// refused booking holds nothing, and the other day is another flight. The
// same cancellation in a second message tells nobody.
//
// ASM RIN: the 2 are told that the flight flies again.
//
// ASM TIM to 09:30 and 12:30, in local time: the 2 are told the new times
// with the time that the flight had. The same times in a second message
// change nothing and tell nobody.
func TestAScheduleMessageTellsThePassengers(t *testing.T) {
	gw := scheduleNode(t)
	sink := &taken{}
	gw.Notify = &notify.Notifier{Sink: sink}
	ctx := context.Background()
	contactRecord(t, gw, "HELD01", "0117", "16DEC", "HK")
	contactRecord(t, gw, "WAIT01", "0117", "16DEC", "HL")
	contactRecord(t, gw, "REFU01", "0117", "16DEC", "UC")
	// The carrier cancelled this booking's seat before: it holds nothing.
	contactRecord(t, gw, "GONE01", "0117", "16DEC", "HX")
	contactRecord(t, gw, "NEXT01", "0117", "17DEC", "HK")
	// The carrier's own answer "unable, have waitlisted" is a place on the
	// waitlist too: that booking is told. It is on another flight, so that
	// the counts of BA0117 above stay as they are.
	// A status that is not in the interline vocabulary is not taken as a
	// refusal: that booking is told too.
	contactRecord(t, gw, "ASKD01", "0200", "16DEC", "US")
	contactRecord(t, gw, "PRIV01", "0200", "16DEC", "ZZ")
	if _, err := gw.Ingest(ctx, "BA", asmAt("1420", "ASM\nUTC\nCNL\nBA0200/16DEC\nLHR JFK")); err != nil {
		t.Fatal(err)
	}
	if len(sink.notices) != 2 || sink.notices[0].Locator == sink.notices[1].Locator {
		t.Errorf("a booking that the carrier put on the waitlist, and one with a status of the carrier's own: %+v\nwant the passenger of each told", sink.notices)
	}
	sink.notices = nil
	gw.Notify.Reset()
	told := func(what string, want ...string) {
		t.Helper()
		var got []string
		for _, n := range sink.notices {
			got = append(got, n.Locator+" "+string(n.Kind)+" "+namesOf(n)+" "+string(n.Channel)+" "+n.To)
		}
		sink.notices = nil
		// The store gives the bookings of a flight in no order.
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	ingest := func(raw []byte) {
		t.Helper()
		if res, err := gw.Ingest(ctx, "BA", raw); err != nil || res.Status != store.StatusApplied {
			t.Fatalf("the schedule message: %+v %v", res, err)
		}
	}
	ingest(asmAt("1430", "ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK"))
	told("the cancellation", "HELD01 cancelled SMITH/JOHN MR email john.smith@example.com", "WAIT01 cancelled SMITH/JOHN MR email john.smith@example.com")
	if st := gw.Notify.Stats(); st.Unreached[notify.NoContact] != 2 || len(st.Unreached) != 1 {
		t.Errorf("not reached after the cancellation: %+v, want the 2 with no contact", st.Unreached)
	}
	ingest(asmAt("1431", "ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK"))
	told("the cancellation in a second message")
	if st := gw.Notify.Stats(); st.Unreached[notify.NoContact] != 2 || st.Repeated != 4 {
		t.Errorf("after the second message: %+v, want the same 2 not reached and 4 repeated", st)
	}

	ingest(asmAt("1432", "ASM\nUTC\nRIN\nBA0117/16DEC\nLHR JFK"))
	told("the flight put back", "HELD01 reinstated SMITH/JOHN MR email john.smith@example.com", "WAIT01 reinstated SMITH/JOHN MR email john.smith@example.com")

	ingest(asmAt("1433", "ASM\nLT\nTIM\nBA0117/16DEC\nLHR 0930 JFK 1230"))
	for _, n := range sink.notices {
		if n.Departs != "0930" || n.Arrives != "1230" || n.Flight.Departs != "0900" ||
			n.Text != "BA117 16DEC LHR-JFK now leaves at 09:30 and arrives at 12:30. It was to leave at 09:00. Booking "+n.Locator+", for SMITH/JOHN MR." {
			t.Errorf("the new times: %+v", n)
		}
	}
	told("the new times", "HELD01 retimed SMITH/JOHN MR email john.smith@example.com", "WAIT01 retimed SMITH/JOHN MR email john.smith@example.com")
	ingest(asmAt("1434", "ASM\nLT\nTIM\nBA0117/16DEC\nLHR 0930 JFK 1230"))
	told("the same times in a second message")

	// A change of aircraft has no notice: the task is for a person.
	ingest(asmAt("1435", "ASM\nUTC\nEQT\nBA0117/16DEC\nJ 320"))
	told("a change of aircraft")
}

// A node with no notifier is as it was: the tasks are queued and nobody
// is told.
func TestANodeWithNoNotifierTellsNobody(t *testing.T) {
	gw := scheduleNode(t)
	ctx := context.Background()
	contactRecord(t, gw, "HELD01", "0117", "16DEC", "HK")
	for _, text := range []string{"ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK", "ASM\nUTC\nRIN\nBA0117/16DEC\nLHR JFK", "ASM\nLT\nTIM\nBA0117/16DEC\nLHR 0930 JFK 1230"} {
		if _, err := gw.Ingest(ctx, "BA", scheduleMsg(text)); err != nil {
			t.Fatal(err)
		}
	}
	items, err := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
	if err != nil || len(items) != 3 {
		t.Errorf("%d tasks (%v), want 1 for each of the 3 messages", len(items), err)
	}
	rec, _ := gw.Store.GetPNR(ctx, "HELD01")
	if s := rec.Segments[0]; s.DepartTime != "0930" || s.Status != "TK" {
		t.Errorf("the segment after the new times: %+v", s)
	}
}

// A booking carries each passenger's contact to the carrier. JOHN gives an
// address and a number, ANNE refuses, and TOM is not asked. The record
// has the 3 requests with their passengers, the address and the number
// marked as personal data, and the sell to BA has a line for each.
//
// A contact that the element cannot carry is refused before anything is
// written.
func TestABookingCarriesThePassengersContacts(t *testing.T) {
	gw := scheduleNode(t)
	var sent []string
	gw.Sender = SenderFunc(func(ctx context.Context, peer string, raw []byte) error {
		sent = append(sent, string(raw))
		return nil
	})
	req := &BookingRequest{
		Passengers: []BookingPassenger{
			{Surname: "Smith", Given: "John", Title: "Mr", Email: "John_Smith@example.com", Mobile: "+44 7700 900123", Language: "en"},
			{Surname: "Smith", Given: "Anne", Title: "Mrs", ContactRefused: true},
			{Surname: "Smith", Given: "Tom", Title: "Mstr"},
		},
		Segments: []BookingSegment{{Carrier: "BA", FlightNum: "0117", Class: "Y", Date: time.Now().UTC().AddDate(0, 0, 20).Format("02Jan"), Board: "LHR", Off: "JFK"}},
	}
	res, err := gw.Book(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []pnr.SSR{
		{Code: "CTCE", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 1, Text: "JOHN..SMITH//EXAMPLE.COM/EN", Sensitive: true},
		{Code: "CTCM", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 1, Text: "447700900123/EN", Sensitive: true},
		{Code: "CTCR", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 2, Text: "REFUSED"},
	}
	if len(res.PNR.SSRs) != len(want) {
		t.Fatalf("the record has %d requests, want %d: %+v", len(res.PNR.SSRs), len(want), res.PNR.SSRs)
	}
	for i, w := range want {
		if res.PNR.SSRs[i] != w {
			t.Errorf("request %d is %+v\nwant %+v", i+1, res.PNR.SSRs[i], w)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("%d messages went to BA, want the sell", len(sent))
	}
	for _, line := range []string{
		"SSR CTCE BA HK1/JOHN..SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR",
		"SSR CTCM BA HK1/447700900123/EN-1SMITH/JOHNMR",
		"SSR CTCR BA HK1/REFUSED-1SMITH/ANNEMRS",
	} {
		if !strings.Contains(sent[0], line+"\r\n") {
			t.Errorf("the sell has no line %q:\n%s", line, sent[0])
		}
	}
	// The record as the console has it shows no contact.
	if view := res.PNR.Redacted(); view.SSRs[0].Text != "[redacted]" || view.SSRs[1].Text != "[redacted]" || view.SSRs[2].Text != "REFUSED" {
		t.Errorf("the record for the console: %+v", view.SSRs)
	}

	req.Passengers[2].Email = "tom smith@example.com"
	if _, err := gw.Book(context.Background(), req); err == nil || !strings.Contains(err.Error(), "passenger 3") {
		t.Errorf("an address with a space was taken: %v", err)
	}
	if len(sent) != 1 {
		t.Errorf("a booking that was refused sent %d more messages", len(sent)-1)
	}
	// A passenger who gives a contact has not refused, whatever the request
	// says. A contact that an agent enters as a request of its own is
	// personal data too.
	req.Passengers = []BookingPassenger{{Surname: "Smith", Given: "Tom", Title: "Mstr", Mobile: "12025550143", ContactRefused: true}}
	req.SSRs = []BookingSSR{{Code: "ctce", Carrier: "ba", Text: "TOM//EXAMPLE.COM"}}
	res, err = gw.Book(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PNR.SSRs) != 2 || res.PNR.SSRs[0].Code != "CTCE" || !res.PNR.SSRs[0].Sensitive || res.PNR.SSRs[1].Code != "CTCM" {
		t.Errorf("the record has %+v\nwant the agent's CTCE, marked as personal data, and the passenger's CTCM, with no refusal", res.PNR.SSRs)
	}
}
