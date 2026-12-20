package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/demo"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/store"
)

// The booking form lists what the node knows. The console listed the
// simulated fleet's 10 flights on every node: a carrier's node in another
// system's world offered BA0175 from LHR to JFK, which that world does
// not fly. A node with no simulated fleet lists the flights that it
// holds availability for, and says so when it holds none.
func TestTheBookingFormListsWhatTheNodeKnows(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: "UA", TTYAddress: "DENRMUA", Name: "a carrier's node"},
		st, gateway.NewBus(16), log, []byte("flights-test"))
	s := &Server{Gateway: gw, Store: st, Bus: gw.Bus, Log: log}
	ask := func() (flights []heldFlight, out map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/flights", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/flights: %d %s", rec.Code, rec.Body.String())
		}
		var raw struct {
			Flights []heldFlight `json:"flights"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		json.Unmarshal(rec.Body.Bytes(), &out) //nolint:errcheck
		return raw.Flights, out
	}

	// No availability held: no flight, and the reason.
	flights, out := ask()
	if len(flights) != 0 {
		t.Fatalf("a node with no fleet and no availability lists %d flights: %+v", len(flights), flights)
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "no availability") {
		t.Errorf("the note for an empty list: %q", note)
	}
	if _, ok := out["flights"].([]any); !ok {
		t.Errorf("the empty list is not a list: %v", out["flights"])
	}

	// A partner broadcasts 2 classes of 1 flight and 1 class of another.
	s.Gateway.Avail = avail.NewCache()
	depart := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	for _, k := range []avail.Key{
		avail.NewKey("QF", "0011", depart, "SYD", "LAX", "Y"),
		avail.NewKey("QF", "0011", depart, "SYD", "LAX", "J"),
		avail.NewKey("NZ", "0002", depart.AddDate(0, 0, 1), "AKL", "LAX", "Y"),
	} {
		s.Gateway.Avail.Put(avail.Entry{Key: k, Status: avail.Open, Seats: 4, SeatsKnown: true, Source: avail.SourceAVS, AsOf: time.Now()})
	}
	flights, out = ask()
	if len(flights) != 2 {
		t.Fatalf("%d flights listed, want the 2 that the node holds availability for: %+v", len(flights), flights)
	}
	nz, qf := flights[0], flights[1]
	if nz.Carrier != "NZ" || nz.FlightNum != "0002" || nz.Board != "AKL" || nz.Off != "LAX" || nz.Date != "16JUN" || strings.Join(nz.Classes, "") != "Y" {
		t.Errorf("the first flight: %+v", nz)
	}
	if qf.Carrier != "QF" || qf.FlightNum != "0011" || qf.Date != "15JUN" || strings.Join(qf.Classes, "") != "JY" {
		t.Errorf("the second flight: %+v", qf)
	}
	if out["default_date"] != "16JUN" || out["note"] != nil {
		t.Errorf("the date and the note with flights listed: %v, %v", out["default_date"], out["note"])
	}
	for _, f := range flights {
		for _, d := range demo.Flights() {
			if f.Carrier == d.Carrier && f.FlightNum == d.FlightNum {
				t.Errorf("a flight of the simulated fleet is listed on a node that does not run it: %+v", f)
			}
		}
	}

	// With the simulated fleet running, its schedule is the list.
	s.Fleet = &demo.RunningFleet{}
	flights, _ = ask()
	if len(flights) != len(demo.Flights()) {
		t.Errorf("with the simulated fleet %d flights are listed, want its %d", len(flights), len(demo.Flights()))
	}
}
