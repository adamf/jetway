package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

var day = time.Date(2026, time.December, 16, 0, 0, 0, 0, time.UTC)

func seg(number, board, off, dep, arr string) pnr.Segment {
	return pnr.Segment{Type: pnr.SegmentAir, Carrier: "BA", FlightNum: number, Class: "Y", Depart: day, WireDate: "16DEC",
		DepartTime: dep, ArriveTime: arr, Board: board, Off: off, Status: "HK", Seats: 3}
}

// party is a booking of 3 on BA0117, London to New York on 16 December at
// 09:00. JOHN has an address and a number. ANNE refused to give a contact.
// TOM has none, and the booking has none.
func party() *pnr.PNR {
	ssr := func(code string, pax int, text string) pnr.SSR {
		return pnr.SSR{Code: code, Carrier: "YY", Status: "HK", Count: 1, PaxRef: pax, Text: text}
	}
	return &pnr.PNR{RecordLocator: "AB1234",
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN", Title: "MR"}, {Ref: 2, Surname: "SMITH", Given: "ANNE", Title: "MRS"}, {Ref: 3, Surname: "SMITH", Given: "TOM", Title: "MSTR"}},
		Segments:   []pnr.Segment{seg("0117", "LHR", "JFK", "0900", "1200")},
		SSRs: []pnr.SSR{
			ssr("CTCE", 1, "JOHN.SMITH//EXAMPLE.COM/EN"),
			ssr("CTCM", 1, "447700900123"),
			ssr("CTCR", 2, "REFUSED"),
		}}
}

type kept struct{ notices []Notice }

func (k *kept) Deliver(_ context.Context, n Notice) error {
	k.notices = append(k.notices, n)
	return nil
}

// The day of the flight, at 06:00: BA0117 is cancelled. JOHN is told by
// text message, because the flight leaves that day. ANNE and TOM are not
// reached, each for a reason. The same event a second time tells nobody
// and records nobody again.
//
// The carrier then moves the party to BA0175 at 13:00. JOHN is told of the
// new flight. A second word of the cancellation says nothing new to a
// passenger who was moved.
//
// The carrier puts BA0117 back. JOHN is told once. It cancels the flight
// again: that is new, and JOHN is told.
func TestAPassengerIsToldEachThingOnce(t *testing.T) {
	sink := &kept{}
	at := day.Add(6 * time.Hour)
	n := &Notifier{Sink: sink, Now: func() time.Time { return at }}
	rec := party()
	dead := rec.Segments[0]
	ctx := context.Background()

	res := n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead, Reason: "aircraft unserviceable"})
	if len(res.Notices) != 1 || len(res.Unreached) != 2 || res.Repeated != 0 {
		t.Fatalf("the cancellation: %d notices, %d not reached, %d repeated\nwant 1, 2 and 0: %+v", len(res.Notices), len(res.Unreached), res.Repeated, res)
	}
	got := res.Notices[0]
	want := Notice{ID: got.ID, Kind: Cancelled, At: at, Locator: "AB1234", Passengers: []Addressee{{PaxRef: 1, Name: "SMITH/JOHN MR"}}, Channel: SMS, To: "+447700900123", Language: "EN",
		Flight: Flight{Carrier: "BA", Number: "0117", Date: "16DEC", Board: "LHR", Off: "JFK", Departs: "0900", Arrives: "1200"}, Reason: "aircraft unserviceable",
		Text: "BA117 16DEC LHR-JFK is cancelled. Reason: aircraft unserviceable. We will tell you when you have another flight. Booking AB1234, for SMITH/JOHN MR."}
	if got.ID == "" || !sameNotice(got, want) {
		t.Errorf("JOHN's notice is\n%+v\nwant\n%+v", got, want)
	}
	if len(sink.notices) != 1 || !sameNotice(sink.notices[0], want) {
		t.Errorf("the sink has %+v", sink.notices)
	}
	for i, w := range []Unreached{
		{Kind: Cancelled, At: at, Locator: "AB1234", PaxRef: 2, Passenger: "SMITH/ANNE MRS", Flight: want.Flight, Why: Refused},
		{Kind: Cancelled, At: at, Locator: "AB1234", PaxRef: 3, Passenger: "SMITH/TOM MSTR", Flight: want.Flight, Why: NoContact},
	} {
		if res.Unreached[i] != w {
			t.Errorf("not reached %d: %+v\nwant %+v", i+1, res.Unreached[i], w)
		}
	}

	if res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead}); len(res.Notices) != 0 || len(res.Unreached) != 0 || res.Repeated != 3 {
		t.Errorf("the cancellation a second time: %+v\nwant nobody told, nobody recorded and 3 repeated", res)
	}

	to := seg("0175", "LHR", "JFK", "1300", "1600")
	res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: []pnr.Segment{to}})
	if len(res.Notices) != 1 || res.Notices[0].Text != "You no longer fly on BA117 16DEC LHR-JFK. You now fly on BA175 16DEC LHR-JFK, which leaves at 13:00. Booking AB1234, for SMITH/JOHN MR." ||
		len(res.Notices[0].Now) != 1 || res.Notices[0].Now[0] != (Flight{Carrier: "BA", Number: "0175", Date: "16DEC", Board: "LHR", Off: "JFK", Departs: "1300", Arrives: "1600"}) {
		t.Errorf("the move: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: []pnr.Segment{to}}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("the same move a second time: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("the cancellation after the move: %+v\nwant nobody told", res)
	}
	// Another way: over Manchester.
	res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: []pnr.Segment{seg("0200", "LHR", "MAN", "1000", "1100"), seg("0302", "MAN", "JFK", "1230", "1530")}})
	if len(res.Notices) != 1 || res.Notices[0].Text != "You no longer fly on BA117 16DEC LHR-JFK. You now fly on BA200 16DEC LHR-MAN, which leaves at 10:00, and then on BA302 16DEC MAN-JFK, which leaves at 12:30. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("the move over a connection: %+v", res)
	}

	res = n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: dead})
	if len(res.Notices) != 1 || res.Notices[0].Text != "BA117 16DEC LHR-JFK flies again. It leaves at 09:00. Your seat on it stands. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("the flight put back: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: dead}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("the flight put back a second time: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead}); len(res.Notices) != 1 || res.Notices[0].Kind != Cancelled ||
		res.Notices[0].Text != "BA117 16DEC LHR-JFK is cancelled. We will tell you when you have another flight. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("a second cancellation after the flight was put back: %+v\nwant JOHN told", res)
	}
	// The way over Manchester, which was the last that JOHN was told of
	// before the flight was put back, is new again after it. A move with no
	// flights says nothing.
	over := []pnr.Segment{seg("0200", "LHR", "MAN", "1000", "1100"), seg("0302", "MAN", "JFK", "1230", "1530")}
	if res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: over}); len(res.Notices) != 1 {
		t.Errorf("the move after the second cancellation: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("a move with no flights, after a move: %+v", res)
	}

	// The counts: 6 notices, all by text message. ANNE and TOM were each
	// recorded for the first cancellation, the 2 moves, the flight put
	// back, the second cancellation and the last move: 6 times. 5 events
	// said nothing new to the 3 passengers: 15.
	st := n.Stats()
	if st.Sent[SMS] != 6 || st.Sent[Email] != 0 || st.ByKind[Cancelled] != 2 || st.ByKind[Moved] != 3 || st.ByKind[Reinstated] != 1 ||
		st.Unreached[Refused] != 6 || st.Unreached[NoContact] != 6 || st.Repeated != 15 {
		t.Errorf("the counts: %+v\nwant 6 text messages (2 cancellations, 3 moves, 1 put back), 6 refused, 6 with no contact, 15 repeated", st)
	}
	if list := n.Unreached(); len(list) != 12 {
		t.Errorf("the list of the passengers who were not reached has %d, want 12", len(list))
	}
	n.Reset()
	if st := n.Stats(); len(st.Sent) != 0 || st.Repeated != 0 || len(n.Unreached()) != 0 {
		t.Errorf("after the day began again: %+v", st)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead}); len(res.Notices) != 1 {
		t.Errorf("a cancellation of the new day: %+v", res)
	}
}

func sameNotice(a, b Notice) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// New times are told once, and other times again. A flight that is put
// back says nothing to a passenger who was not told that it was
// cancelled. An event with no facts tells nobody.
func TestNewTimesAreToldWhenTheyChange(t *testing.T) {
	n := &Notifier{Sink: &kept{}, Now: func() time.Time { return day }}
	rec := party()
	was := rec.Segments[0]
	ctx := context.Background()
	res := n.Notify(ctx, rec, Event{Kind: Retimed, Segment: was, Departs: "1030", Arrives: "1330"})
	if len(res.Notices) != 1 || res.Notices[0].Departs != "1030" || res.Notices[0].Arrives != "1330" ||
		res.Notices[0].Text != "BA117 16DEC LHR-JFK now leaves at 10:30 and arrives at 13:30. It was to leave at 09:00. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("the new times: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Retimed, Segment: was, Departs: "1030", Arrives: "1330"}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("the same times a second time: %+v", res)
	}
	res = n.Notify(ctx, rec, Event{Kind: Retimed, Segment: was, Arrives: "1400"})
	if len(res.Notices) != 1 || res.Notices[0].Text != "BA117 16DEC LHR-JFK now arrives at 14:00. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("a new arrival: %+v", res)
	}
	res = n.Notify(ctx, rec, Event{Kind: Retimed, Segment: was, Departs: "0900"})
	if len(res.Notices) != 1 || res.Notices[0].Text != "BA117 16DEC LHR-JFK now leaves at 09:00. Booking AB1234, for SMITH/JOHN MR." {
		t.Errorf("the first time again: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: was}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("a flight put back that nobody was told was cancelled: %+v", res)
	}
	for _, ev := range []Event{{Kind: Retimed, Segment: was}, {Kind: Moved, Segment: was}, {Kind: "diverted", Segment: was}} {
		if res = n.Notify(ctx, rec, ev); len(res.Notices) != 0 || len(res.Unreached) != 0 {
			t.Errorf("an event with no facts (%s) told %+v", ev.Kind, res)
		}
	}
	var none *Notifier
	if res = none.Notify(ctx, rec, Event{Kind: Cancelled, Segment: was}); len(res.Notices) != 0 || len(res.Unreached) != 0 {
		t.Errorf("no notifier told %+v", res)
	}
	// A passenger who is moved with no word of the cancellation before it
	// knows that the flight is not theirs: the cancellation says nothing
	// new after the move.
	n = &Notifier{Now: func() time.Time { return day }}
	if res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: was, To: []pnr.Segment{seg("0175", "LHR", "JFK", "1300", "1600")}}); len(res.Notices) != 1 {
		t.Fatalf("the move: %+v", res)
	}
	if res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: was}); len(res.Notices) != 0 || res.Repeated != 3 {
		t.Errorf("the cancellation after a move that came first: %+v\nwant nobody told", res)
	}
}

// The channel is the contact's. With an address and a number, a text
// message goes when the flight leaves on the day of the event or the day
// after, and an e-mail when it leaves later. The embedder's own rule
// stands over that.
func TestTheChannelIsTheContacts(t *testing.T) {
	rec := party()
	was := rec.Segments[0]
	ctx := context.Background()
	for _, c := range []struct {
		at      time.Time
		channel Channel
		to      string
	}{
		{day.Add(8 * time.Hour), SMS, "+447700900123"},                          // the day of the flight
		{day.Add(-1 * time.Minute), SMS, "+447700900123"},                       // the day before, at 23:59
		{day.Add(-24 * time.Hour), SMS, "+447700900123"},                        // the day before, at 00:00
		{day.Add(-24*time.Hour - time.Minute), Email, "john.smith@example.com"}, // 2 days before, at 23:59
		{day.AddDate(0, 0, -30), Email, "john.smith@example.com"},
	} {
		n := &Notifier{}
		res := n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: was, At: c.at})
		if len(res.Notices) != 1 || res.Notices[0].Channel != c.channel || res.Notices[0].To != c.to || !res.Notices[0].At.Equal(c.at) {
			t.Errorf("told at %s: %+v\nwant %s to %s", c.at.Format("02Jan 15:04"), res.Notices, c.channel, c.to)
		}
	}
	// A segment with no date is taken as a flight that leaves soon.
	undated := rec.Segments[0]
	undated.Depart = time.Time{}
	if res := (&Notifier{}).Notify(ctx, rec, Event{Kind: Cancelled, Segment: undated, At: day.AddDate(0, 0, -30)}); len(res.Notices) != 1 || res.Notices[0].Channel != SMS {
		t.Errorf("a segment with no date: %+v", res.Notices)
	}
	// A passenger with 1 contact is told by it, whenever the flight leaves.
	only := party()
	only.SSRs = only.SSRs[:1]
	n := &Notifier{}
	if res := n.Notify(ctx, only, Event{Kind: Cancelled, Segment: was, At: day}); len(res.Notices) != 1 || res.Notices[0].Channel != Email {
		t.Errorf("a passenger with an address alone, on the day: %+v", res.Notices)
	}
	only = party()
	only.SSRs = only.SSRs[1:2]
	n = &Notifier{}
	if res := n.Notify(ctx, only, Event{Kind: Cancelled, Segment: was, At: day.AddDate(0, 0, -30)}); len(res.Notices) != 1 || res.Notices[0].Channel != SMS || res.Notices[0].Language != "" {
		t.Errorf("a passenger with a number alone, 30 days before: %+v", res.Notices)
	}
	// The embedder's rule.
	n = &Notifier{Choose: func(pnr.PassengerContact, Event, time.Time) Channel { return Email }}
	if res := n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: was, At: day}); len(res.Notices) != 1 || res.Notices[0].Channel != Email {
		t.Errorf("the embedder chose e-mail: %+v", res.Notices)
	}
}

// A contact has 1 notice for each event, with the passengers whom it is
// for. A booking of 4 on BA0117 has an address for the booking. BEA has a
// number of her own, and CY refused to give a contact.
//
// The flight is cancelled 30 days before it leaves. The booking's address
// has 1 notice, for ADA and DEE. BEA has her own, by text message. CY is
// not reached. That is 2 notices for 3 passengers.
//
// The service that sends text messages is down for the second event, the
// move to BA0175: the address has its notice, and BEA is not reached. The
// same move comes again with the service up. BEA alone is told: the event
// says nothing new to ADA and DEE, and the address has no second notice.
func TestAContactHasOneNoticeForItsPassengers(t *testing.T) {
	ssr := func(code string, pax int, text string) pnr.SSR {
		return pnr.SSR{Code: code, Carrier: "YY", Status: "HK", Count: 1, PaxRef: pax, Text: text}
	}
	rec := &pnr.PNR{RecordLocator: "CD5678",
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "FIRST", Given: "ADA", Title: "MS"}, {Ref: 2, Surname: "FIRST", Given: "BEA", Title: "MS"},
			{Ref: 3, Surname: "FIRST", Given: "CY", Title: "MR"}, {Ref: 4, Surname: "FIRST", Given: "DEE", Title: "MS"}},
		Segments: []pnr.Segment{seg("0117", "LHR", "JFK", "0900", "1200")},
		SSRs:     []pnr.SSR{ssr("CTCE", 0, "FIRST//EXAMPLE.ORG"), ssr("CTCM", 2, "12025550143"), ssr("CTCR", 3, "REFUSED")}}
	var down Channel
	var took []Notice
	n := &Notifier{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sink: SinkFunc(func(_ context.Context, x Notice) error {
		if x.Channel == down {
			return errors.New("the service is down")
		}
		took = append(took, x)
		return nil
	})}
	ctx := context.Background()
	at := day.AddDate(0, 0, -30)
	dead := rec.Segments[0]

	res := n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead, At: at})
	if len(res.Notices) != 2 || len(took) != 2 || len(res.Unreached) != 1 || res.Unreached[0].PaxRef != 3 || res.Unreached[0].Why != Refused {
		t.Fatalf("the cancellation: %+v\nwant 2 notices and CY not reached", res)
	}
	flight := Flight{Carrier: "BA", Number: "0117", Date: "16DEC", Board: "LHR", Off: "JFK", Departs: "0900", Arrives: "1200"}
	booking := Notice{ID: res.Notices[0].ID, Kind: Cancelled, At: at, Locator: "CD5678",
		Passengers: []Addressee{{PaxRef: 1, Name: "FIRST/ADA MS"}, {PaxRef: 4, Name: "FIRST/DEE MS"}}, Channel: Email, To: "first@example.org", Flight: flight,
		Text: "BA117 16DEC LHR-JFK is cancelled. We will tell you when you have another flight. Booking CD5678, for FIRST/ADA MS, FIRST/DEE MS."}
	own := Notice{ID: res.Notices[1].ID, Kind: Cancelled, At: at, Locator: "CD5678",
		Passengers: []Addressee{{PaxRef: 2, Name: "FIRST/BEA MS"}}, Channel: SMS, To: "+12025550143", Flight: flight,
		Text: "BA117 16DEC LHR-JFK is cancelled. We will tell you when you have another flight. Booking CD5678, for FIRST/BEA MS."}
	if !sameNotice(res.Notices[0], booking) || !sameNotice(res.Notices[1], own) {
		t.Errorf("the notices are\n%+v\n%+v\nwant\n%+v\n%+v", res.Notices[0], res.Notices[1], booking, own)
	}
	if booking.ID == "" || booking.ID == own.ID {
		t.Errorf("the 2 notices have the identities %q and %q", booking.ID, own.ID)
	}
	if st := n.Stats(); st.Sent[Email] != 1 || st.Sent[SMS] != 1 || st.Passengers != 3 || st.Unreached[Refused] != 1 {
		t.Errorf("the counts: %+v\nwant 1 e-mail and 1 text message for 3 passengers, and 1 who refused", st)
	}

	down = SMS
	to := []pnr.Segment{seg("0175", "LHR", "JFK", "1300", "1600")}
	res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: to, At: at})
	if len(res.Notices) != 1 || res.Notices[0].To != "first@example.org" || len(res.Notices[0].Passengers) != 2 ||
		len(res.Unreached) != 2 || res.Unreached[0].PaxRef != 2 || res.Unreached[0].Why != NotDelivered || res.Unreached[1].PaxRef != 3 || res.Unreached[1].Why != Refused {
		t.Fatalf("the move with the text messages down: %+v\nwant the address told, and BEA and CY not reached", res)
	}
	down = ""
	res = n.Notify(ctx, rec, Event{Kind: Moved, Segment: dead, To: to, At: at})
	if len(res.Notices) != 1 || res.Notices[0].To != "+12025550143" || len(res.Notices[0].Passengers) != 1 || res.Notices[0].Passengers[0].PaxRef != 2 || res.Repeated != 3 ||
		res.Notices[0].Text != "You no longer fly on BA117 16DEC LHR-JFK. You now fly on BA175 16DEC LHR-JFK, which leaves at 13:00. Booking CD5678, for FIRST/BEA MS." {
		t.Errorf("the same move with the text messages up: %+v\nwant BEA alone told, and 3 repeated", res)
	}
	// 2 cancellations and 2 moves went out, for 3 passengers each time: 6.
	if st := n.Stats(); st.Sent[Email] != 2 || st.Sent[SMS] != 2 || st.Passengers != 6 || st.ByKind[Moved] != 2 || st.Unreached[NotDelivered] != 1 {
		t.Errorf("the counts at the end: %+v", st)
	}

	// The service that sends e-mail is down for the flight put back: ADA
	// and DEE are not reached, and BEA is told. When the same event comes
	// again with the service up, the address has its notice for the 2.
	down = Email
	res = n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: dead, At: at})
	if len(res.Notices) != 1 || res.Notices[0].Channel != SMS || len(res.Unreached) != 3 ||
		res.Unreached[0].PaxRef != 1 || res.Unreached[0].Why != NotDelivered || res.Unreached[2].PaxRef != 4 || res.Unreached[2].Why != NotDelivered {
		t.Fatalf("the flight put back with the e-mail down: %+v\nwant BEA told, and ADA, CY and DEE not reached", res)
	}
	down = ""
	res = n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: dead, At: at})
	if len(res.Notices) != 1 || res.Notices[0].To != "first@example.org" || len(res.Notices[0].Passengers) != 2 || res.Repeated != 2 ||
		res.Notices[0].Text != "BA117 16DEC LHR-JFK flies again. It leaves at 09:00. Your seat on it stands. Booking CD5678, for FIRST/ADA MS, FIRST/DEE MS." {
		t.Errorf("the flight put back with the e-mail up: %+v\nwant the address told for ADA and DEE, and 2 repeated", res)
	}

	// A passenger of the booking's address who was told before is not named
	// again: the notice is for the other alone.
	m := NewMemory(0)
	m.Store("CD5678|1|BA117/16DEC/LHR", State{Cancelled: true})
	n = &Notifier{Told: m}
	res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead, At: at})
	// The notices are in the order of the first passenger of each: the
	// notice of BEA, then the notice of the address.
	if len(res.Notices) != 2 || res.Notices[0].To != "+12025550143" || len(res.Notices[1].Passengers) != 1 || res.Notices[1].Passengers[0] != (Addressee{PaxRef: 4, Name: "FIRST/DEE MS"}) ||
		!strings.HasSuffix(res.Notices[1].Text, "Booking CD5678, for FIRST/DEE MS.") || res.Repeated != 1 {
		t.Errorf("with ADA told before: %+v\nwant the address told for DEE alone", res)
	}
	// 2 passengers who each gave the same number are 1 contact.
	rec.SSRs = []pnr.SSR{ssr("CTCM", 1, "12025550143"), ssr("CTCM", 2, "12025550143"), ssr("CTCE", 4, "DEE//EXAMPLE.ORG")}
	n = &Notifier{}
	res = n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: dead, At: at})
	if len(res.Notices) != 2 || len(res.Notices[0].Passengers) != 2 || res.Notices[0].To != "+12025550143" || res.Notices[1].To != "dee@example.org" ||
		len(res.Unreached) != 1 || res.Unreached[0].Why != NoContact {
		t.Errorf("2 passengers with the same number: %+v\nwant 1 text message for the 2, DEE's e-mail, and CY with no contact", res)
	}
	// A notice that names nobody has no names in its text.
	if got := Text(Notice{Kind: Cancelled, Locator: "CD5678", Flight: flight}); got != "BA117 16DEC LHR-JFK is cancelled. We will tell you when you have another flight. Booking CD5678." {
		t.Errorf("the text of a notice with no passengers: %q", got)
	}
}

// A sink that does not take a notice leaves the passenger not reached, and
// the same event is tried again when it comes again.
func TestANoticeThatTheSinkRefusesIsTriedAgain(t *testing.T) {
	down := true
	var took []Notice
	n := &Notifier{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sink: SinkFunc(func(_ context.Context, x Notice) error {
		if down {
			return errors.New("the service is down")
		}
		took = append(took, x)
		return nil
	})}
	rec := party()
	ctx := context.Background()
	ev := Event{Kind: Cancelled, Segment: rec.Segments[0], At: day}
	res := n.Notify(ctx, rec, ev)
	if len(res.Notices) != 0 || len(res.Unreached) != 3 || res.Unreached[0].Why != NotDelivered || res.Unreached[0].PaxRef != 1 {
		t.Fatalf("with the service down: %+v\nwant JOHN not reached because the notice was not delivered", res)
	}
	down = false
	res = n.Notify(ctx, rec, ev)
	if len(res.Notices) != 1 || len(took) != 1 || res.Repeated != 2 {
		t.Errorf("with the service up: %+v\nwant JOHN told, and the 2 others not recorded again", res)
	}
	if st := n.Stats(); st.Sent[SMS] != 1 || st.Unreached[NotDelivered] != 1 || st.Unreached[Refused] != 1 || st.Unreached[NoContact] != 1 {
		t.Errorf("the counts: %+v", st)
	}
}

// The sink that posts: the service has the notice as JSON, with the key
// that it asks for. An answer that is not a success is an error.
func TestTheNoticeIsPostedAsJSON(t *testing.T) {
	var got Notice
	var key, kind string
	status := http.StatusAccepted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, kind = r.Header.Get("X-Key"), r.Header.Get("Content-Type")
		json.NewDecoder(r.Body).Decode(&got) //nolint:errcheck
		w.WriteHeader(status)
	}))
	defer srv.Close()
	sink := HTTPSink{URL: srv.URL, Header: http.Header{"X-Key": {"secret"}}}
	n := &Notifier{Sink: sink, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := party()
	res := n.Notify(context.Background(), rec, Event{Kind: Cancelled, Segment: rec.Segments[0], At: day})
	if len(res.Notices) != 1 || !sameNotice(got, res.Notices[0]) || key != "secret" || kind != "application/json" {
		t.Errorf("the service had %+v with the key %q as %q\nwant %+v", got, key, kind, res.Notices)
	}
	if got.To != "+447700900123" || got.Flight.Number != "0117" || got.Text == "" {
		t.Errorf("the posted notice: %+v", got)
	}
	status = http.StatusInternalServerError
	if err := sink.Deliver(context.Background(), got); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("a service that answers 500: %v", err)
	}
	status = http.StatusMultipleChoices
	if err := sink.Deliver(context.Background(), got); err == nil {
		t.Error("a service that answers 300 took the notice")
	}
	if err := (HTTPSink{}).Deliver(context.Background(), got); err == nil {
		t.Error("a sink with no URL took the notice")
	}
}

// The sink that logs: a line for each notice, with most of the contact
// hidden and no text.
func TestTheLogHasNoContact(t *testing.T) {
	var buf bytes.Buffer
	n := &Notifier{Sink: LogSink{Log: slog.New(slog.NewTextHandler(&buf, nil))}}
	rec := party()
	n.Notify(context.Background(), rec, Event{Kind: Cancelled, Segment: rec.Segments[0], At: day})
	n.Notify(context.Background(), rec, Event{Kind: Retimed, Segment: rec.Segments[0], Departs: "1000", At: day.AddDate(0, 0, -9)})
	line := buf.String()
	for _, want := range []string{"kind=cancelled", "locator=AB1234", "passengers=1", "channel=sms", "to=***23", "flight=BA0117", "channel=email", "to=j***@example.com"} {
		if !strings.Contains(line, want) {
			t.Errorf("the log has no %q:\n%s", want, line)
		}
	}
	for _, secret := range []string{"447700900123", "john.smith", "is cancelled"} {
		if strings.Contains(line, secret) {
			t.Errorf("the log has %q:\n%s", secret, line)
		}
	}
	for contact, want := range map[string]string{"john.smith@example.com": "j***@example.com", "@example.com": "***@example.com", "+447700900123": "***23", "+1": "***"} {
		if got := Mask(contact); got != want {
			t.Errorf("%q is hidden as %q, want %q", contact, got, want)
		}
	}
}

// The list of the passengers who were not reached keeps the newest to its
// bound. 3 events leave ANNE and TOM not reached, 6 in all, and a bound of
// 4 keeps the last 4: the 2 of the second event and the 2 of the third.
func TestTheListOfThoseNotReachedIsBounded(t *testing.T) {
	n := &Notifier{Keep: 4}
	rec := party()
	ctx := context.Background()
	n.Notify(ctx, rec, Event{Kind: Cancelled, Segment: rec.Segments[0], At: day})
	n.Notify(ctx, rec, Event{Kind: Reinstated, Segment: rec.Segments[0], At: day.Add(time.Minute)})
	n.Notify(ctx, rec, Event{Kind: Retimed, Segment: rec.Segments[0], Departs: "1000", At: day.Add(2 * time.Minute)})
	list := n.Unreached()
	if len(list) != 4 || list[0].Kind != Reinstated || list[3].Kind != Retimed || list[3].Passenger != "SMITH/TOM MSTR" {
		t.Errorf("the list has %d: %+v\nwant the 4 newest", len(list), list)
	}
	if st := n.Stats(); st.Unreached[Refused] != 3 || st.Unreached[NoContact] != 3 {
		t.Errorf("the counts are of all 6: %+v", st.Unreached)
	}
}

// The memory of this process keeps the newest keys to its bound.
func TestTheMemoryForgetsTheOldest(t *testing.T) {
	m := NewMemory(2)
	m.Store("a", State{Cancelled: true})
	m.Store("b", State{Times: "1000/"})
	m.Store("a", State{Moved: "x"})
	m.Store("c", State{Cancelled: true})
	if _, ok := m.Load("a"); ok {
		t.Error("the oldest key is still kept beyond the bound of 2")
	}
	if s, ok := m.Load("b"); !ok || s.Times != "1000/" {
		t.Errorf("b: %+v %v", s, ok)
	}
	if _, ok := m.Load("c"); !ok {
		t.Error("the newest key is not kept")
	}
	// A notifier that is given a memory uses it, and Reset leaves it.
	m = NewMemory(0)
	n := &Notifier{Told: m}
	rec := party()
	n.Notify(context.Background(), rec, Event{Kind: Cancelled, Segment: rec.Segments[0], At: day})
	if s, ok := m.Load("AB1234|1|BA117/16DEC/LHR"); !ok || !s.Cancelled {
		t.Errorf("the memory that was given has %+v %v for JOHN on BA117", s, ok)
	}
	n.Reset()
	if res := n.Notify(context.Background(), rec, Event{Kind: Cancelled, Segment: rec.Segments[0], At: day}); len(res.Notices) != 0 {
		t.Errorf("after Reset a memory that the embedder gave was emptied: %+v", res)
	}
}
