package matip

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/transport"
)

// The client of a MATIP session answers each message that it reads, and
// the other end receives nothing. The other end sends 400 messages. The
// answers of 30,000 bytes fill the socket and then the 8 places of the
// outbox of the session. The client reads all 400: its reader does not
// wait for its writer. The send timeout is 1 minute, and 1 wait of the
// reader is longer than the 10 seconds that the test allows.
func TestTheReaderOfAMATIPClientNeverWaitsForItsWriter(t *testing.T) {
	oldDepth, oldTimeout := transport.OutboxDepth, transport.SendTimeout
	transport.OutboxDepth, transport.SendTimeout = 8, time.Minute
	defer func() { transport.OutboxDepth, transport.SendTimeout = oldDepth, oldTimeout }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		context.AfterFunc(ctx, func() { conn.Close() })
		sess, err := Accept(conn, Config{}, nil)
		if err != nil {
			return
		}
		for i := 0; i < 400; i++ {
			if err := sess.Send([]byte("ZCZC FRAME NNNN")); err != nil {
				return
			}
		}
	}()

	big := bytes.Repeat([]byte("A"), 30000)
	var read atomic.Int64
	cl := &Client{Addr: ln.Addr().String(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cl.OnMessage = func(ctx context.Context, raw []byte) error {
		read.Add(1)
		cl.Send(ctx, "", big) //nolint:errcheck
		return nil
	}
	go cl.Run(ctx) //nolint:errcheck
	for read.Load() < 400 {
		select {
		case <-ctx.Done():
			t.Fatalf("the client read %d of 400 messages in 10 seconds while its answers were not read: its reader waited for its writer", read.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// heldClock is a clock that a test moves.
type heldClock struct {
	mu sync.Mutex
	at time.Time
}

func (h *heldClock) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.at
}

func (h *heldClock) add(d time.Duration) {
	h.mu.Lock()
	h.at = h.at.Add(d)
	h.mu.Unlock()
}

// The client of a MATIP session waits before a dial by the rule of the
// client of a link (transport.Redial), on a clock that the test holds.
// The listener closes each session when the test says so. The first
// session is up for 1 hour: the wait is 200 milliseconds. The second is
// closed at once: 400. The third is up for 400 milliseconds, the wait
// before it: 200 again. The fourth is closed at once: 400. Before
// v0.1.150 the waits were 200, 400, 800 and 1,600.
func TestAMATIPClientWaitsByHowLongItsSessionWasUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if _, err := Accept(conn, Config{}, nil); err != nil {
				conn.Close()
				continue
			}
			conns <- conn
		}
	}()

	clock := &heldClock{at: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
	ups, waits := make(chan struct{}, 8), make(chan time.Duration, 8)
	cl := &Client{
		Addr: ln.Addr().String(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnUp: func() { ups <- struct{}{} },
		now:  clock.now,
		after: func(d time.Duration) <-chan time.Time {
			waits <- d
			done := make(chan time.Time, 1)
			done <- time.Time{}
			return done
		},
	}
	go cl.Run(ctx) //nolint:errcheck

	ms := time.Millisecond
	for i, c := range []struct{ up, want time.Duration }{
		{time.Hour, 200 * ms}, {0, 400 * ms}, {400 * ms, 200 * ms}, {0, 400 * ms},
	} {
		var conn net.Conn
		select {
		case conn = <-conns:
		case <-time.After(5 * time.Second):
			t.Fatalf("session %d: the client did not dial", i+1)
		}
		select {
		case <-ups:
		case <-time.After(5 * time.Second):
			t.Fatalf("session %d never came up", i+1)
		}
		clock.add(c.up)
		conn.Close()
		select {
		case got := <-waits:
			if got != c.want {
				t.Fatalf("session %d was up for %v, and the wait before the next dial is %v, want %v", i+1, c.up, got, c.want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("session %d: the client did not see its session close", i+1)
		}
	}
}
