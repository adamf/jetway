package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/adamf/jetway/pkg/store"
)

// A switch sends 1 copy of a message for each address that it names, 1
// time, and takes no message with more addresses than the bound. Until
// v0.1.146 a repeat was a second copy and the count had no bound: 1
// message of 200 KB that named HDQRMAA 10,000 times made 10,000 sends
// to the link of AA, 1.9 GiB, with 10,001 lines of the log.
func TestASwitchSendsOneCopyForAnAddressAndBoundsTheAddresses(t *testing.T) {
	relay := func() (*Gateway, *atomic.Int64) {
		st := store.NewMem()
		g := New(Identity{Designator: "1S", TTYAddress: "SWIRM1S", Name: "switch"},
			st, NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("addresses"))
		g.Relay = true
		g.AddPeer(&Peer{Name: "ZZ", Carrier: "ZZ", Format: store.FormatTypeB, TTYAddress: "HDQRMZZ"})
		g.AddPeer(&Peer{Name: "AA", Carrier: "AA", Format: store.FormatTypeB, TTYAddress: "HDQRMAA"})
		sends := &atomic.Int64{}
		g.Sender = SenderFunc(func(context.Context, string, []byte) error { sends.Add(1); return nil })
		return g, sends
	}
	message := func(number int, addresses []string) []byte {
		var b strings.Builder
		b.WriteString("QU")
		for i, a := range addresses {
			if i > 0 && i%8 == 0 {
				b.WriteString("\n")
			} else {
				b.WriteString(" ")
			}
			b.WriteString(a)
		}
		fmt.Fprintf(&b, "\n.HDQRMZZ %06d\nFREE TEXT\n", number)
		return []byte(b.String())
	}
	distinct := func(n int) []string {
		var out []string
		for i := 0; i < n; i++ {
			out = append(out, fmt.Sprintf("A%02dRMAA", i))
		}
		return out
	}
	ctx := context.Background()

	// 1 address 20 times is 1 copy.
	g, sends := relay()
	repeats := make([]string, 20)
	for i := range repeats {
		repeats[i] = "HDQRMAA"
	}
	res, err := g.IngestWith(ctx, "ZZ", message(1, repeats), IngestOptions{Transport: "link"})
	if err != nil || sends.Load() != 1 {
		t.Fatalf("a message that names 1 address 20 times: %v, status %s, %d sends; want 1", err, res.Status, sends.Load())
	}
	// 32 addresses are 32 copies, and 33 are none.
	g, sends = relay()
	if res, err := g.IngestWith(ctx, "ZZ", message(2, distinct(32)), IngestOptions{Transport: "link"}); err != nil || sends.Load() != 32 {
		t.Fatalf("a message with 32 addresses: %v, status %s, %d sends; want 32", err, res.Status, sends.Load())
	}
	g, sends = relay()
	res, err = g.IngestWith(ctx, "ZZ", message(3, distinct(33)), IngestOptions{Transport: "link"})
	if err != nil || sends.Load() != 0 || res.Err == nil || !strings.Contains(res.Err.Error(), "33 addresses is over the bound of 32") {
		t.Fatalf("a message with 33 addresses: %v, status %s, %v, %d sends; want a refusal and 0 sends", err, res.Status, res.Err, sends.Load())
	}
	// A gateway with a bound of its own.
	g, sends = relay()
	g.MaxAddresses = 4
	if res, _ := g.IngestWith(ctx, "ZZ", message(4, distinct(5)), IngestOptions{Transport: "link"}); sends.Load() != 0 || res.Err == nil {
		t.Fatalf("5 addresses with a bound of 4: status %s, %d sends; want a refusal", res.Status, sends.Load())
	}
	if res, _ := g.IngestWith(ctx, "ZZ", message(5, distinct(4)), IngestOptions{Transport: "link"}); sends.Load() != 4 {
		t.Fatalf("4 addresses with a bound of 4: status %s, %d sends; want 4", res.Status, sends.Load())
	}
}

// A message has the bound of its format. The bound of a frame is 4 MiB
// for each format, and the work of a Type B message is not linear in
// its size. A Type B message over 64 KiB and an AFTN message over 16 KiB
// are refused before they are parsed, and a gateway can set the 4,096
// and 2,100 bytes that the formats give.
func TestAMessageHasTheBoundOfItsFormat(t *testing.T) {
	g := New(Identity{Designator: "1S", TTYAddress: "SWIRM1S", Name: "switch"},
		store.NewMem(), NewBus(16), slog.New(slog.NewTextHandler(io.Discard, nil)), []byte("bounds"))
	g.AddPeer(&Peer{Name: "ZZ", Carrier: "ZZ", Format: store.FormatTypeB, TTYAddress: "HDQRMZZ"})
	ctx := context.Background()
	typeB := func(number, size int) []byte {
		head := fmt.Sprintf("QU SWIRM1S\n.HDQRMZZ %06d\n", number)
		return []byte(head + strings.Repeat("FREE TEXT OF 31 CHARACTERS HERE\n", (size-len(head))/32+1)[:size-len(head)])
	}
	refused := func(raw []byte) bool {
		res, err := g.IngestWith(ctx, "ZZ", raw, IngestOptions{Transport: "link"})
		if err != nil {
			t.Fatal(err)
		}
		return res.Err != nil && strings.Contains(res.Err.Error(), "is over the bound of")
	}
	if refused(typeB(1, DefaultMaxTypeBBytes)) {
		t.Errorf("a Type B message of %d bytes is refused", DefaultMaxTypeBBytes)
	}
	if !refused(typeB(2, DefaultMaxTypeBBytes+1)) {
		t.Errorf("a Type B message of %d bytes is taken", DefaultMaxTypeBBytes+1)
	}
	g.MaxTypeBBytes = 4096
	if refused(typeB(3, 4096)) || !refused(typeB(4, 4097)) {
		t.Error("a gateway with a bound of 4096 bytes: want 4096 taken and 4097 refused")
	}
	aftnMsg := func(size int) []byte {
		head := "ZCZC ABC001\nFF EGLLZTZX\n010000 EGKKZPZX\n"
		tail := "\nNNNN\n"
		return []byte(head + strings.Repeat("X", size-len(head)-len(tail)) + tail)
	}
	if refused(aftnMsg(DefaultMaxAFTNBytes)) {
		t.Errorf("an AFTN message of %d bytes is refused by its size", DefaultMaxAFTNBytes)
	}
	if !refused(aftnMsg(DefaultMaxAFTNBytes + 1)) {
		t.Errorf("an AFTN message of %d bytes is taken", DefaultMaxAFTNBytes+1)
	}
}
