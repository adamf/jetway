package ops

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/adamf/jetway/pkg/baggage"
	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/pnl"
	"github.com/adamf/jetway/pkg/store"
)

// A count in a message is the sender's number. The departure control
// makes 1 passenger for each of a party, looks at each part below the
// last part of a list, and makes 1 tag for each of a tag count. Before
// v0.1.143 no count had a bound: a name list of 87 bytes with the name
// item 100000SMITH/JOHN made 100,000 passengers and allocated 217 MiB,
// and a count of 20 digits was read as the largest integer.
func TestTheCountsOfAMessageHaveBounds(t *testing.T) {
	for _, item := range []string{"99999999999999999999SMITH/JOHN", "100SMITH/JOHN"} {
		if n, err := pnl.ParseName(item); err == nil {
			t.Errorf("the name item %s is read with a party of %d, want an error", item, n.Party)
		}
	}
	if n, err := pnl.ParseName("99SMITH/JOHN"); err != nil || n.Party != pnl.MaxParty {
		t.Errorf("the name item 99SMITH/JOHN: party %d, %v; want 99", n.Party, err)
	}
	for part, ok := range map[string]bool{"PART999": true, "PART1000": false, "PART0": false, "PART300001": false} {
		m, err := pnl.Parse("PNL\nBA0117/16DEC LHR " + part + "\n-JFK001Y\n1SMITH/JOHN\nENDPNL")
		if ok && (err != nil || m.Part != 999) {
			t.Errorf("a list with %s: %v", part, err)
		}
		if !ok && err == nil {
			t.Errorf("a list with %s is read as part %d, want an error", part, m.Part)
		}
	}
	for count, ok := range map[string]bool{"999": true, "1000": false, "9223372036854775807": false, "-1": false} {
		m, err := baggage.Parse("BPM\n.V/1LLHR\n.F/BA0117/16DEC/JFK/Y\n.N/0125123456/" + count + "\nENDBPM")
		if ok && (err != nil || m.Tags[0].Count != 999) {
			t.Errorf("a tag element with the count %s: %v", count, err)
		}
		if !ok && err == nil {
			t.Errorf("a tag element with the count %s is read, want an error", count)
		}
	}

	// Through the gateway of a carrier with a departure control: the list
	// with a count over the bound opens no flight, and the list with the
	// bound makes 99 passengers.
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	gw := gateway.New(gateway.Identity{Designator: "BA", TTYAddress: "LHRKPBA", Name: "BA"},
		store.NewMem(), gateway.NewBus(16), log, []byte("counts"))
	gw.AddPeer(&gateway.Peer{Name: "SW", Format: store.FormatTypeB, TTYAddress: "SWIRM1S"})
	desk := New(gw, "BA", nil, Config{}, log)
	gw.Ground = desk
	ctx := context.Background()
	key := dcs.Key{Flight: "BA0117", Date: "16DEC", Board: "LHR"}
	send := func(number, item string) {
		raw := []byte("QU LHRKPBA\n.HDQRMZZ " + number + "\nPNL\nBA0117/16DEC LHR PART1\n-JFK001Y\n" + item + "\nENDPNL\n")
		if _, err := gw.IngestWith(ctx, "SW", raw, gateway.IngestOptions{Transport: "link"}); err != nil {
			t.Fatal(err)
		}
	}
	send("010000", "100000SMITH/JOHN")
	if f, err := desk.Station.Flight(key); err == nil {
		t.Fatalf("a list with a party of 100000 opened the flight with %d passengers", len(f.Passengers))
	}
	send("010001", "99SMITH/JOHN")
	f, err := desk.Station.Flight(key)
	if err != nil || len(f.Passengers) != 99 {
		t.Fatalf("a list with a party of 99: %v, %d passengers, want 99", err, len(f.Passengers))
	}
}
