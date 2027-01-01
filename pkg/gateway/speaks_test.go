package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// A schedule message, an availability message and a reply are the words
// of a carrier, and a link speaks for the carrier of its own peer. LH
// has a good link of its own. Each message below comes down that link
// with LH's true origin, and its text is about BA's flights.
//
// Until v0.1.146 the node applied each one: LH's cancellation made BA's
// confirmed segment UN and put a task on the schedule queue, LH's
// availability opened BA's flight for sale, and LH's KK confirmed a
// segment that BA had not answered. The same messages on BA's own link
// are applied, and so on a link whose configuration says that it speaks
// for BA or for each carrier.
func TestALinkSpeaksForItsOwnCarrier(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	node := func() *Gateway {
		gw := scheduleNode(t) // BA is a peer
		gw.AddPeer(&Peer{Name: "LH", Carrier: "LH", Format: store.FormatTypeB, TTYAddress: "FRARMLH"})
		gw.AddPeer(&Peer{Name: "HUB", Format: store.FormatTypeB, TTYAddress: "XCHDD1X", SpeaksFor: []string{"AA", "ba"}})
		gw.AddPeer(&Peer{Name: "NET", Format: store.FormatTypeB, TTYAddress: "XCHDD2X", SpeaksFor: []string{"*"}})
		gw.AddPeer(&Peer{Name: "QUIET", Format: store.FormatTypeB, TTYAddress: "XCHDD3X"})
		gw.Avail = avail.NewCache()
		gw.ScheduleStatus = true
		for locator, seg := range map[string]pnr.Segment{
			"HELD01": {Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Class: "Y", Board: "LHR", Off: "JFK", Status: "HK", WireDate: "16DEC", Seats: 1},
			"ASKED1": {Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0222", Class: "Y", Board: "LHR", Off: "JFK", Status: "HN", WireDate: "16DEC", Seats: 1},
		} {
			rec := &pnr.PNR{RecordLocator: locator, Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
				Passengers: []pnr.Passenger{{Ref: 1, Surname: "ROE", Given: "RICHARD"}}, Segments: []pnr.Segment{seg}}
			if err := gw.Store.CreatePNR(ctx, rec, nil); err != nil {
				t.Fatal(err)
			}
		}
		return gw
	}
	origins := map[string]string{"LH": "FRARMLH", "BA": "LHRRMBA", "HUB": "LHRRMBA", "NET": "LHRRMBA", "QUIET": "LHRRMBA"}
	number := 121400
	send := func(gw *Gateway, link, text string) *Result {
		number++
		res, err := gw.Ingest(ctx, link, []byte("QU LONRM1J\n."+origins[link]+" "+itoa(number)+"\n"+text+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	status := func(gw *Gateway, locator string) string {
		rec, err := gw.Store.GetPNR(ctx, locator)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Segments[0].Status
	}
	tasks := func(gw *Gateway) int {
		items, _ := gw.Store.ListQueue(ctx, store.QueueFilter{Queue: store.QueueScheduleChange})
		return len(items)
	}
	const cancel, open, reply = "ASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK", "AVS\nBA0175/15JAN/LHRJFK\nY/O9", "BA0222Y16DECLHRJFKKK1\n1ROE/RICHARD\nRL 1J/ASKED1"

	// On the link of LH, and on a link with no carrier and no list.
	for _, link := range []string{"LH", "QUIET"} {
		gw := node()
		for what, text := range map[string]string{"schedule message": cancel, "availability message": open, "reply KK": reply} {
			res := send(gw, link, text)
			if res.Err == nil || !strings.Contains(res.Err.Error(), "the link "+link+" does not speak for the carrier BA: its "+what+" is refused") {
				t.Errorf("%s of BA on the link %s: status %s, %v; want a refusal that names the link and the carrier", what, link, res.Status, res.Err)
			}
		}
		if got := status(gw, "HELD01"); got != "HK" || tasks(gw) != 0 {
			t.Errorf("after the cancellation on the link %s, BA's segment is %s with %d tasks; want HK and 0", link, got, tasks(gw))
		}
		if got := status(gw, "ASKED1"); got != "HN" {
			t.Errorf("after the reply on the link %s, BA's segment is %s, want HN", link, got)
		}
		if n := len(gw.Avail.Snapshot()); n != 0 {
			t.Errorf("after the availability on the link %s, the node believes %d things, want 0", link, n)
		}
	}
	// A request for BA's seats is not BA's word: LH's link sends it.
	if res := send(node(), "LH", "BA0222Y16DECLHRJFKNN1\n1POE/PAT"); res.Err != nil && strings.Contains(res.Err.Error(), "does not speak for") {
		t.Errorf("a request for BA's seats on the link of LH was refused as BA's word: %v", res.Err)
	}
	// On BA's own link, on a link that names BA, and on a link for each carrier.
	for _, link := range []string{"BA", "HUB", "NET"} {
		gw := node()
		for what, text := range map[string]string{"schedule message": cancel, "availability message": open, "reply KK": reply} {
			if res := send(gw, link, text); res.Err != nil || res.Status != store.StatusApplied {
				t.Errorf("%s of BA on the link %s: status %s, %v; want applied", what, link, res.Status, res.Err)
			}
		}
		if got := status(gw, "HELD01"); got != "UN" || tasks(gw) != 1 {
			t.Errorf("after the cancellation on the link %s, BA's segment is %s with %d tasks; want UN and 1", link, got, tasks(gw))
		}
		if got := status(gw, "ASKED1"); got != "HK" {
			t.Errorf("after the reply on the link %s, BA's segment is %s, want HK", link, got)
		}
		if n := len(gw.Avail.Snapshot()); n != 1 {
			t.Errorf("after the availability on the link %s, the node believes %d things, want 1", link, n)
		}
	}
	// A message that speaks as 2 carriers is held for each of them. LH's
	// link sends an availability message with a flight of its own first
	// and BA's flight after it, and a reply with a segment of its own
	// first and BA's segment after it. Each is refused whole: the node
	// believes nothing of the first, and BA's segment stays as it was.
	// A check of the first carrier alone applied both.
	two := node()
	if err := two.Store.CreatePNR(ctx, &pnr.PNR{RecordLocator: "ASKED2", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "ROE", Given: "RICHARD"}},
		Segments: []pnr.Segment{
			{Ref: 1, Type: pnr.SegmentAir, Carrier: "LH", FlightNum: "0400", Class: "Y", Board: "FRA", Off: "LHR", Status: "HN", WireDate: "16DEC", Seats: 1},
			{Ref: 2, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0222", Class: "Y", Board: "LHR", Off: "JFK", Status: "HN", WireDate: "16DEC", Seats: 1},
		}}, nil); err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{
		"availability message": "AVS\nLH0400/15JAN/FRAJFK\nY/O9\nBA0175/15JAN/LHRJFK\nY/O9",
		"reply KK":             "LH0400Y16DECFRALHRKK1\nBA0222Y16DECLHRJFKKK1\n1ROE/RICHARD\nRL 1J/ASKED2",
	} {
		res := send(two, "LH", text)
		if res.Err == nil || !strings.Contains(res.Err.Error(), "the link LH does not speak for the carrier BA: its "+what+" is refused") {
			t.Errorf("%s of LH and of BA on the link LH: status %s, %v; want a refusal that names BA", what, res.Status, res.Err)
		}
	}
	if n := len(two.Avail.Snapshot()); n != 0 {
		t.Errorf("after the availability of 2 carriers on the link LH, the node believes %d things, want 0", n)
	}
	if rec, err := two.Store.GetPNR(ctx, "ASKED2"); err != nil || rec.Segments[0].Status != "HN" || rec.Segments[1].Status != "HN" {
		t.Errorf("after the reply of 2 carriers on the link LH, the segments are %v (%v), want HN and HN", rec, err)
	}
	// The same 2 messages on a link for each carrier are applied.
	net := node()
	if res := send(net, "NET", "AVS\nLH0400/15JAN/FRAJFK\nY/O9\nBA0175/15JAN/LHRJFK\nY/O9"); res.Err != nil || len(net.Avail.Snapshot()) != 2 {
		t.Errorf("an availability message of 2 carriers on the link NET: %v, and the node believes %d things; want 2", res.Err, len(net.Avail.Snapshot()))
	}

	// The link that names AA and BA does not speak for LH.
	if res := send(node(), "HUB", "ASM\nUTC\nCNL\nLH0400/16DEC\nFRA JFK"); res.Err == nil || !strings.Contains(res.Err.Error(), "does not speak for the carrier LH") {
		t.Errorf("a schedule message of LH on a link that names AA and BA: %v, want a refusal", res.Err)
	}
}

// itoa is a number as text, for the number of an origin line.
func itoa(n int) string {
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}
