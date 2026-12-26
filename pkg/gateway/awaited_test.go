package gateway

import (
	"context"
	"reflect"
	"testing"

	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
)

// answers is a ticket control response from a party to BA for a document.
func answers(t *testing.T, party, serial string) []byte {
	t.Helper()
	ic, err := padis.BuildTKCRES(doc(serial), 2, []padis.CouponRef{{Number: 1, Status: pnr.CouponAirport}}, "", padis.BuildOptions{
		Sender: edifact.Party{ID: party, Qualifier: "ZZ"}, Recipient: edifact.Party{ID: "BA", Qualifier: "ZZ"},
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

// A node counts the ticket control requests that have no response yet.
// BA's departure control checks in the 2 passengers of a booking whose
// documents the system 1J issued: BA tells 1J of each coupon, with 2
// requests. 2 requests await their response.
//
// 1J answers the first: 1 awaits. It answers the second: none awaits, and
// 1J is not in the count. A third response, which answers nothing, leaves
// the count as it is.
//
// A caller that gave up on a party forgets its requests.
func TestANodeCountsTheTicketControlRequestsWithNoResponse(t *testing.T) {
	gw, _ := liftNode(t)
	ctx := context.Background()
	if got := gw.TicketControlAwaited(); len(got) != 0 {
		t.Fatalf("a new node awaits %v", got)
	}
	ownTrip(t, gw, "AWT001", "1J")
	both := []CouponChange{{"1251000000001", pnr.CouponCheckedIn}, {"1251000000002", pnr.CouponCheckedIn}}
	if res, err := gw.ChangeCoupons(ctx, "AWT001", out117, both, CouponOptions{By: "dcs"}); err != nil || res.Told != 2 {
		t.Fatalf("check-in told %+v, %v", res, err)
	}
	if got, want := gw.TicketControlAwaited(), (map[string]int{"1J": 2}); !reflect.DeepEqual(got, want) {
		t.Fatalf("after 2 requests the node awaits %v, want %v", got, want)
	}
	// A request of 1J is no answer of 1J.
	if _, err := gw.Ingest(ctx, "1J", from(t, "1J", "1000000001", pnr.CouponAirport)); err != nil {
		t.Fatal(err)
	}
	if got := gw.TicketControlAwaited(); got["1J"] != 2 {
		t.Fatalf("after a request of 1J the node awaits %v, want 2 answers of 1J", got)
	}
	for i, want := range []map[string]int{{"1J": 1}, {}, {}} {
		if _, err := gw.Ingest(ctx, "1J", answers(t, "1J", "100000000"+string(rune('1'+i%2)))); err != nil {
			t.Fatal(err)
		}
		if got := gw.TicketControlAwaited(); !reflect.DeepEqual(got, want) {
			t.Errorf("after %d responses the node awaits %v, want %v", i+1, got, want)
		}
	}
	// The count is a copy: a caller that changes it changes nothing.
	if _, err := gw.ChangeCoupons(ctx, "AWT001", out117, []CouponChange{{"1251000000001", pnr.CouponFlown}, {"1251000000002", pnr.CouponFlown}}, CouponOptions{By: "dcs"}); err != nil {
		t.Fatal(err)
	}
	got := gw.TicketControlAwaited()
	got["1J"] = 0
	if again := gw.TicketControlAwaited(); again["1J"] != 2 {
		t.Errorf("the node awaits %v after a caller changed its copy, want 2 for 1J", again)
	}
	gw.ForgetTicketControl()
	if got := gw.TicketControlAwaited(); len(got) != 0 {
		t.Errorf("after the caller forgot them the node awaits %v, want none", got)
	}
}

// The count is by the party's designator, whatever the case of its
// letters.
func TestThePartyOfAnAwaitedResponse(t *testing.T) {
	var a awaited
	a.sent("1j")
	a.sent("1J")
	a.answered("1j")
	if a.by["1J"] != 1 || len(a.by) != 1 {
		t.Errorf("after 2 requests and 1 answer the count is %v, want 1 for 1J", a.by)
	}
	a.answered("1J")
	a.answered("1J")
	if len(a.by) != 0 {
		t.Errorf("after each answer the count is %v, want nothing", a.by)
	}
}

// A request that could not be sent awaits no response, and an advice of a
// document counts as a request: the carrier answers it too. BA's link to
// AA is a teletype link, and an advice down it is no ticket control
// request: nothing awaits.
func TestWhatAwaitsAResponse(t *testing.T) {
	gw, _ := ticketControlNode(t)
	ticketedInterline(t, gw, "AWT002")
	if got, want := gw.TicketControlAwaited(), (map[string]int{"AA": 1, "BA": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("after the issue of 1 document over 2 carriers the node awaits %v, want %v", got, want)
	}
	// The teletype link.
	gw, _ = cancelNode(t)
	ticketedInterline(t, gw, "AWT003")
	if got, want := gw.TicketControlAwaited(), (map[string]int{"AA": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("with BA on a teletype link the node awaits %v, want %v", got, want)
	}
	// A link that is down.
	gw, _ = liftNode(t)
	ownTrip(t, gw, "AWT004", "1J")
	gw.Sender = SenderFunc(func(context.Context, string, []byte) error { return context.DeadlineExceeded })
	if _, err := gw.ChangeCoupons(context.Background(), "AWT004", out117, []CouponChange{{"1251000000001", pnr.CouponCheckedIn}}, CouponOptions{By: "dcs"}); err != nil {
		t.Fatal(err)
	}
	if got := gw.TicketControlAwaited(); len(got) != 0 {
		t.Errorf("a request that was not sent awaits %v, want nothing", got)
	}
}
