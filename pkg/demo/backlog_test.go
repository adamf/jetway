package demo

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
)

// lastLine is the last line of a message.
func lastLine(raw string) string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// A demo carrier answers a request on the goroutine that reads its link.
// The distribution system reads nothing, and the carrier has a burst of
// its own: its outbox of 8 frames is full. The distribution system then
// asks for a seat. The answer has no room, and the reader does not wait
// for room. The answer is in the backlog of the carrier's router, and the
// log says that it waits. When the distribution system reads, the link has
// room: the answer goes out, and the log has it as sent.
//
// Until v0.1.150 the gateway of the carrier had the client of the link
// as its sender, with no router. The answer was undeliverable in the log,
// and nothing sent it again.
func TestAnAnswerMadeWhileTheOutboxIsFullIsSentWhenTheLinkHasRoom(t *testing.T) {
	oldDepth := transport.OutboxDepth
	transport.OutboxDepth = 8
	defer func() { transport.OutboxDepth = oldDepth }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			conns <- conn
		}
	}()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n, err := StartCarrier(ctx, Fleet[0], ln.Addr().String(), gateway.NewBus(16), log)
	if err != nil {
		t.Fatal(err)
	}
	var conn net.Conn
	select {
	case conn = <-conns:
	case <-time.After(5 * time.Second):
		t.Fatal("the carrier did not dial")
	}
	defer conn.Close()
	within := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	within("the link of the carrier never came up", n.client.Connected)

	// The carrier's own burst, from a goroutine that is not its reader:
	// frames of 64 KiB for as long as the outbox has room. The outbox is
	// full when it has had its 8 frames for 300 milliseconds.
	big := make([]byte, 64<<10)
	var full time.Time
	within("the outbox of the carrier never stayed full", func() bool {
		p := transport.LinkPressure()
		if p.Peer != "BA" || p.Deepest < p.Size {
			full = time.Time{}
			if err := n.client.Send(context.Background(), "gds", big); err != nil {
				t.Fatalf("the burst: %v", err)
			}
			return false
		}
		if full.IsZero() {
			full = time.Now()
		}
		return time.Since(full) > 300*time.Millisecond
	})

	request := "QU LHRRMBA\r\n.LONRM1J 011200\r\n" +
		"BA0175Y" + pnr.FormatDate(time.Now().UTC().AddDate(0, 0, 30)) + "LHRJFKNN1\r\n" +
		"1SMITH/JOHNMR\r\n"
	if err := transport.DefaultFramer().WriteFrame(conn, []byte(request)); err != nil {
		t.Fatal(err)
	}
	answer := func() *store.Message {
		msgs, err := n.Store.ListMessages(ctx, store.MessageFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if m.Direction == store.Outbound && m.Kind != "AVS" {
				return m
			}
		}
		return nil
	}
	within("the carrier made no answer to the request", func() bool { return answer() != nil })
	within("the answer is not in the backlog of the carrier's router", func() bool { return n.router.QueueDepth() >= 1 })
	if a := answer(); !strings.Contains(a.Error, "the message waits") {
		t.Fatalf("the log has the answer as %q with %q, want an answer that waits for the link", a.Status, a.Error)
	}
	want := lastLine(string(answer().Raw))

	// The distribution system reads: the link has room.
	frames := make(chan string, 1024)
	go func() {
		r := bufio.NewReader(conn)
		for {
			raw, err := transport.DefaultFramer().ReadFrame(r)
			if err != nil {
				return
			}
			if len(raw) < len(big) {
				frames <- string(raw)
			}
		}
	}()
	deadline := time.After(5 * time.Second)
	for got := false; !got; {
		select {
		case f := <-frames:
			got = lastLine(f) == want
		case <-deadline:
			a := answer()
			t.Fatalf("the link had room and the answer %q did not go out: the log has it as %q with %q", want, a.Status, a.Error)
		}
	}
	within("the answer went out and the log does not have it as sent", func() bool {
		a := answer()
		return a.Status == store.StatusSent && a.Error == ""
	})
}

// A demo carrier whose link is down keeps a message for the distribution
// system, and the message goes out when the link is up. Nothing listens at
// the address of the link. The carrier sends 1 message: the router keeps
// it, and the next send is 1 hour later by the policy of this test. A
// listener then opens at the address. The carrier dials it at its next
// try, and the message follows at once.
func TestADemoCarrierHasItsBacklogWhenItsLinkIsUp(t *testing.T) {
	old := LinkRetry
	LinkRetry = config.Retry{Initial: time.Hour, Max: time.Hour}
	defer func() { LinkRetry = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n, err := StartCarrier(ctx, Fleet[0], addr, gateway.NewBus(16), log)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("QU LONRM1J\r\n.LHRRMBA 011200\r\nHELD FOR THE SYSTEM\r\n")
	if _, err := n.Gateway.Send(ctx, n.Gateway.Peer("gds"), raw, "TEST", "", ""); err == nil || n.router.QueueDepth() != 1 {
		t.Fatalf("a send on a link that is down: %v, and %d messages wait, want a message that waits", err, n.router.QueueDepth())
	}

	if ln, err = net.Listen("tcp", addr); err != nil {
		t.Skipf("the address %s was taken between 2 listens: %v", addr, err)
	}
	defer ln.Close()
	frames := make(chan string, 8)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			frame, err := transport.DefaultFramer().ReadFrame(r)
			if err != nil {
				return
			}
			frames <- string(frame)
		}
	}()
	deadline := time.After(5 * time.Second)
	for got := false; !got; {
		select {
		case f := <-frames:
			got = lastLine(f) == "HELD FOR THE SYSTEM"
		case <-deadline:
			t.Fatal("the link came up and the message that waited for it did not go out")
		}
	}
}
