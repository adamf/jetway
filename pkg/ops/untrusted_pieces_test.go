package ops

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/dcs"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/store"
)

// sec2 parsers 6. The number of bags of a passenger in a through check-in
// request (DCQCKI, segment PBD) is the sender's number with no bound
// (iatci.ParseDCQCKI: strconv.Atoi with the error dropped, so a number
// that is too long is math.MaxInt). dcs.(*Station).ThroughCheckIn appends
// 1 weight for each piece, and Accept then makes 1 bag with 1 tag for
// each. The sender lists the passenger with a PNL of its own first.
//
// The gateway of the test has the station as its through check-in
// handler, as the carrier host of wholesky has (internal/host/host.go).
// The test sends 300,000 pieces.
func TestSec2Parsers6ThroughCheckInBagPiecesAllocate(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: "BA", TTYAddress: "LHRKPBA", Name: "BA"},
		st, gateway.NewBus(16), log, []byte("sec2"))
	gw.AddPeer(&gateway.Peer{Name: "SW", Format: store.FormatTypeB, TTYAddress: "SWIRM1S"})
	gw.Sender = gateway.SenderFunc(func(context.Context, string, []byte) error { return nil })
	desk := New(gw, "BA", nil, Config{}, log)
	gw.Ground = desk
	gw.ThroughCheckIn = desk.Station
	ctx := context.Background()

	open := []byte("QU LHRKPBA\n.HDQRMZZ 010000\nPNL\nBA0117/26NOV LHR PART1\n-JFK001Y\n1SMITH/JOHN\nENDPNL\n")
	if _, err := gw.IngestWith(ctx, "SW", open, gateway.IngestOptions{Transport: "link"}); err != nil {
		t.Fatal(err)
	}
	raw := []byte("UNA:+.? 'UNB+UNOA:3+ZZ:ZZ+BA:ZZ+251126:0900+1++DCQCKI'" +
		"UNH+1+DCQCKI:01:1:IA'" +
		"LOR+ZZ:CDG'" +
		"FDQ+BA+0117+2611251400+LHR+JFK++ZZ+0001+2611250830+2611251130+CDG+LHR'" +
		"PPD+SMITH+A:N+P1+JOHN'" +
		"PRD+Y+OK'" +
		"PBD+300000:31'" +
		"UNT+7+1'UNZ+1+1'")

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	res, err := gw.IngestWith(ctx, "SW", raw, gateway.IngestOptions{Transport: "link"})
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	f, ferr := desk.Station.Flight(dcs.Key{Flight: "BA0117", Date: "26NOV", Board: "LHR"})
	if ferr != nil {
		t.Fatal(ferr)
	}
	bags := 0
	for _, p := range f.Passengers {
		bags += len(p.Bags)
	}
	alloc := float64(after.TotalAlloc-before.TotalAlloc) / (1 << 20)
	t.Logf("message of %d bytes, status %s, error %v: %d bags on the passenger, %.0f MiB allocated, %s",
		len(raw), res.Status, res.Err, bags, alloc, took.Round(time.Millisecond))
	if bags > 1000 {
		t.Fatalf("1 DCQCKI of %d bytes made %d bags (%.0f MiB allocated, %s): the number of pieces is the sender's and has no bound",
			len(raw), bags, alloc, took.Round(time.Millisecond))
	}
}
