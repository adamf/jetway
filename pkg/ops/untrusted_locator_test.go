package ops

import (
	"context"
	"io"
	"log/slog"
	"runtime/debug"
	"testing"

	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/store"
)

// sec2 parsers 1. A PNL whose name item has the element ".L/" with no
// locator after it. pnl.Parse takes it. The departure control then reads
// the first field of an empty list (dcs.elementValue) and the goroutine
// panics. The bytes go in at gateway.IngestWith, which is what each
// listener and the spool's drain call. The test recovers and fails with
// the panic: no code of jetway recovers.
func TestSec2Parsers1PNLEmptyLocatorPanics(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: "BA", TTYAddress: "LHRKPBA", Name: "BA"},
		st, gateway.NewBus(16), log, []byte("sec2"))
	gw.AddPeer(&gateway.Peer{Name: "SW", Format: store.FormatTypeB, TTYAddress: "SWIRM1S"})
	desk := New(gw, "BA", nil, Config{}, log)
	gw.Ground = desk

	raw := []byte("QU LHRKPBA\n.HDQRMZZ 010000\nPNL\nBA0117/16DEC LHR PART1\n-JFK001Y\n1SMITH/JOHN .L/\nENDPNL\n")

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("1 message of %d bytes made the handler panic: %v\n%s", len(raw), r, debug.Stack())
		}
	}()
	res, err := gw.IngestWith(context.Background(), "SW", raw, gateway.IngestOptions{Transport: "link"})
	t.Logf("no panic: result %+v err %v", res, err)
}
