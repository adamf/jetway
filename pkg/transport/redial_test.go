package transport

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"
)

// The wait before a dial for a link that never comes up: 200 milliseconds,
// then 2 times as long each time, and 15 seconds at the most. The eighth
// wait would be 25.6 seconds.
func TestTheWaitBeforeADialDoublesToItsMost(t *testing.T) {
	r := Redial{First: RedialFirst, Max: RedialMax}
	for i, want := range []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond,
		1600 * time.Millisecond, 3200 * time.Millisecond, 6400 * time.Millisecond, 12800 * time.Millisecond,
		15 * time.Second, 15 * time.Second} {
		if got := r.Wait(0); got != want {
			t.Fatalf("wait %d is %v, want %v", i+1, got, want)
		}
	}
}

// A link that was up for as long as the wait before its dial starts the
// wait again. 3 dials fail: the waits are 200, 400 and 800 milliseconds.
// The fourth dial, after the wait of 800, has a link for 799 milliseconds:
// the wait doubles to 1,600. The fifth has a link for 1,600 milliseconds,
// which is the wait before it: the wait starts again at 200. A listener
// that closes the sixth link after 1 millisecond has the wait of 400. A
// link of 1 hour has the wait of 200.
func TestALinkThatWasUpAsLongAsTheWaitBeforeItStartsTheWaitAgain(t *testing.T) {
	r := Redial{First: RedialFirst, Max: RedialMax}
	ms := time.Millisecond
	for i, c := range []struct{ up, want time.Duration }{
		{0, 200 * ms}, {0, 400 * ms}, {0, 800 * ms}, {799 * ms, 1600 * ms},
		{1600 * ms, 200 * ms}, {1 * ms, 400 * ms}, {time.Hour, 200 * ms},
	} {
		if got := r.Wait(c.up); got != c.want {
			t.Fatalf("step %d: after a link of %v the wait is %v, want %v", i+1, c.up, got, c.want)
		}
	}
}

// held is a clock that a test moves.
type held struct {
	mu sync.Mutex
	at time.Time
}

func (h *held) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.at
}

func (h *held) add(d time.Duration) {
	h.mu.Lock()
	h.at = h.at.Add(d)
	h.mu.Unlock()
}

// The client of a link measures how long each link was up, on a clock
// that the test holds, and waits by the rule. The listener closes each
// link when the test says so. The first link is up for 1 hour: the wait
// is 200 milliseconds. The second is closed at once: 400. The third is up
// for 400 milliseconds, the wait before it: 200 again. The fourth is
// closed at once: 400. Before v0.1.150 the waits were 200, 400, 800 and
// 1,600, whatever the links did.
func TestAClientWaitsByHowLongItsLinkWasUp(t *testing.T) {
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
			conns <- conn
		}
	}()

	clock := &held{at: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
	ups, waits := make(chan struct{}, 8), make(chan time.Duration, 8)
	cli := &Client{
		Addr: ln.Addr().String(), Framer: DefaultFramer(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Hello:     Hello{Peer: "XX", Role: "carrier", Format: "typeb"},
		OnMessage: func(context.Context, string, []byte) error { return nil },
		OnUp:      func() { ups <- struct{}{} },
		now:       clock.now,
		after: func(d time.Duration) <-chan time.Time {
			waits <- d
			done := make(chan time.Time, 1)
			done <- time.Time{}
			return done
		},
	}
	go cli.Run(ctx) //nolint:errcheck

	ms := time.Millisecond
	for i, c := range []struct{ up, want time.Duration }{
		{time.Hour, 200 * ms}, {0, 400 * ms}, {400 * ms, 200 * ms}, {0, 400 * ms},
	} {
		var conn net.Conn
		select {
		case conn = <-conns:
		case <-time.After(5 * time.Second):
			t.Fatalf("link %d: the client did not dial", i+1)
		}
		select {
		case <-ups:
		case <-time.After(5 * time.Second):
			t.Fatalf("link %d never came up", i+1)
		}
		clock.add(c.up)
		conn.Close()
		select {
		case got := <-waits:
			if got != c.want {
				t.Fatalf("link %d was up for %v, and the wait before the next dial is %v, want %v", i+1, c.up, got, c.want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("link %d: the client did not see its link close", i+1)
		}
	}
}
