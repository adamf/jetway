package node

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// A node whose configuration names a sink tells the passengers of a
// schedule change, and a node whose configuration names none is as it was.
//
// The node posts to a service. A record holds BA0117 on 16 December with
// 1 passenger, who has a phone number. BA's ASM CNL comes in on the link:
// the service has the notice, with the key that the configuration reads
// from the environment.
func TestTheNodeTellsPassengersWhenItsConfigurationNamesASink(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	cfg := leasedConfig("host-a")
	cfg.Lease.Enabled = false
	plain, err := Build(ctx, cfg, log, Options{Store: store.NewMem(), LocatorSecret: []byte("s"), SkipConsole: true})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Notify != nil || plain.Gateway.Notify != nil {
		t.Error("a node with no sink in its configuration has a notifier")
	}
	plain.Close()

	var got notify.Notice
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("X-Key")
		json.NewDecoder(r.Body).Decode(&got) //nolint:errcheck
	}))
	defer srv.Close()
	t.Setenv("JETWAY_TEST_NOTIFY_KEY", "from the environment")
	cfg = leasedConfig("host-a")
	cfg.Lease.Enabled = false
	cfg.Notify = config.Notify{Sink: "http", URL: srv.URL, Headers: map[string]string{"X-Key": "$JETWAY_TEST_NOTIFY_KEY"}}
	// The cancellation of BA's flight comes over the link of 1G, which
	// passes on what the carriers send, and says so.
	for i := range cfg.Peers {
		if cfg.Peers[i].Name == "1G" {
			cfg.Peers[i].SpeaksFor = []string{"*"}
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	n, err := Build(ctx, cfg, log, Options{Store: store.NewMem(), LocatorSecret: []byte("s"), SkipConsole: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	contact, err := pnr.ContactSSR(pnr.SSRContactMobile, pnr.AnyCarrier, 1, "+1 202 555 0143", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := &pnr.PNR{RecordLocator: "NODE01", Status: pnr.StatusOpen, CreatedAt: now, UpdatedAt: now,
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "SMITH", Given: "JOHN", Title: "MR"}},
		Segments:   []pnr.Segment{{Ref: 1, Type: pnr.SegmentAir, Carrier: "BA", FlightNum: "0117", Class: "Y", Board: "LHR", Off: "JFK", Status: "HK", Seats: 1, WireDate: "16DEC"}},
		SSRs:       []pnr.SSR{contact}}
	if err := n.Store.CreatePNR(ctx, rec, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Gateway.Ingest(ctx, "1G", []byte("QU "+cfg.Identity.TTYAddress+"\n.LHRRMBA 121430\nASM\nUTC\nCNL\nBA0117/16DEC\nLHR JFK\n")); err != nil {
		t.Fatal(err)
	}
	if got.Locator != "NODE01" || got.Kind != notify.Cancelled || got.Channel != notify.SMS || got.To != "+12025550143" || key != "from the environment" {
		t.Errorf("the service had %+v with the key %q\nwant the cancellation for NODE01 by text message", got, key)
	}
	if st := n.Notify.Stats(); st.Sent[notify.SMS] != 1 {
		t.Errorf("the node's notifier counts %+v, want 1 text message", st)
	}

	// The log sink.
	if nf := notifierFor(config.Notify{Sink: "log"}, log); nf == nil {
		t.Error("the log sink makes no notifier")
	} else if _, ok := nf.Sink.(notify.LogSink); !ok {
		t.Errorf("the log sink is %T", nf.Sink)
	}
}
