package gateway_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/egress"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/store"
)

// downOnce is a link that fails its first send and takes each send after
// it.
type downOnce struct{ sends atomic.Int32 }

func (d *downOnce) Send(context.Context, []byte) error {
	if d.sends.Add(1) == 1 {
		return errors.New("link down")
	}
	return nil
}

func (d *downOnce) Describe() string { return "down once" }

// A message whose first send fails is undeliverable in the log. The
// router sends it again, the link takes it, and the log then says sent,
// with the mark of a possible duplicate and no error.
func TestAMessageThatIsSentAgainIsSentInTheLog(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := store.NewMem()
	gw := gateway.New(gateway.Identity{Designator: "BA", TTYAddress: "LHRRMBA", Name: "BA-res"}, st, gateway.NewBus(64), log, []byte("BA"))
	router := egress.NewRouter(st, log)
	link := &downOnce{}
	router.Register("LH", link, config.Retry{MaxAttempts: 5, Initial: 10 * time.Millisecond}, store.FormatTypeB)
	gw.Sender = router
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go router.Run(ctx)

	raw := []byte("QU FRARMLH\n.LHRRMBA 121430\nSSR VGML LH HK1\n")
	id, err := gw.Send(ctx, &gateway.Peer{Name: "LH", Carrier: "LH", Format: store.FormatTypeB}, raw, "AIRIMP/ssr", "", "")
	if err == nil {
		t.Fatal("the link is down: the send should say so")
	}
	m, err := st.GetMessage(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != store.StatusUndeliverable {
		t.Fatalf("after the send that failed the log has %q, want undeliverable", m.Status)
	}

	// The loop of the router passes each second.
	until := time.Now().Add(10 * time.Second)
	for link.sends.Load() < 2 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := link.sends.Load(); got != 2 {
		t.Fatalf("the link had %d sends, want 2", got)
	}
	for time.Now().Before(until) {
		if m, err = st.GetMessage(ctx, id); err == nil && m.Status == store.StatusSent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m.Status != store.StatusSent || m.Error != "" || !m.PossibleDuplicate {
		t.Errorf("after the second send the log has status %q, error %q, possible duplicate %v; want sent, no error, and the mark", m.Status, m.Error, m.PossibleDuplicate)
	}
}
