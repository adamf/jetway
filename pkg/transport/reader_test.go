package transport

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// longTimeout sets the outboxes of a test to 8 frames and a send timeout
// of 1 minute. A send that waits for room then waits longer than the test
// allows: 1 wait of a reader fails the test, and no test sleeps for it.
func longTimeout(t *testing.T) {
	t.Helper()
	oldDepth, oldTimeout := OutboxDepth, SendTimeout
	OutboxDepth, SendTimeout = 8, time.Minute
	t.Cleanup(func() { OutboxDepth, SendTimeout = oldDepth, oldTimeout })
}

// linked starts a server and a client of 1 link in this process, and
// gives back the link of each end.
func linked(t *testing.T, ctx context.Context, srv *Server, cli *Client) (*Link, *Link) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv.Addr, srv.Framer, srv.Log = "127.0.0.1:0", DefaultFramer(), log
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ctx) //nolint:errcheck
	cli.Addr, cli.Framer, cli.Log = srv.Addr, DefaultFramer(), log
	cli.Hello = Hello{Peer: "XX", Role: "carrier", Format: "typeb"}
	go cli.Run(ctx) //nolint:errcheck
	var sl, cl *Link
	deadline := time.Now().Add(5 * time.Second)
	for sl == nil || cl == nil {
		if time.Now().After(deadline) {
			t.Fatal("the link never came up")
		}
		time.Sleep(2 * time.Millisecond)
		srv.mu.RLock()
		sl = srv.links["XX"]
		srv.mu.RUnlock()
		cli.mu.Lock()
		cl = cli.link
		cli.mu.Unlock()
	}
	return sl, cl
}

// fill gives a link frames from a goroutine that is not its reader, for as
// long as its queue has room. It returns when the queue has been full for
// 300 milliseconds: the writer then waits for the peer to read. No send
// waits, so the outbox is full and is not marked as congested.
func fill(t *testing.T, l *Link, frame []byte) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var full time.Time
	for time.Now().Before(deadline) {
		if l.Queued() < OutboxDepth {
			if err := l.Send(frame); err != nil {
				t.Errorf("fill: %v", err)
				return
			}
			full = time.Time{}
			continue
		}
		if full.IsZero() {
			full = time.Now()
		}
		if time.Since(full) > 300*time.Millisecond {
			if l.out.Congested() {
				t.Errorf("fill: the outbox is marked as congested, and the test needs it full and not marked")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Errorf("fill: the outbox never stayed full")
}

// 2 ends of 1 link. Each has a handler that answers what it reads on the
// same link, and each has a burst of its own: both outboxes are full, 8
// frames each, and both writers wait for the other end to read. Each
// reader then has a frame to answer. A reader never waits for a writer:
// each answer comes back at once, queued or refused, and each end reads
// on.
//
// Until v0.1.150 each reader waited the whole send timeout for room in
// its own outbox, and for that time neither end read: 2.01 seconds at each
// end with a timeout of 2 seconds. With the timeout of 1 minute of this
// test, such a wait does not end in the 10 seconds that the test allows.
func TestTwoEndsThatAnswerWithFullOutboxesDoNotWaitForEachOther(t *testing.T) {
	longTimeout(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	big := make([]byte, 64<<10)

	gate := make(chan struct{})
	type end struct {
		once sync.Once
		done chan struct{}
	}
	s, c := &end{done: make(chan struct{})}, &end{done: make(chan struct{})}
	srv, cli := &Server{}, &Client{}
	srv.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		<-gate
		srv.Send(ctx, peer, big) //nolint:errcheck
		s.once.Do(func() { close(s.done) })
		return nil
	}
	cli.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		<-gate
		cli.Send(ctx, "", big) //nolint:errcheck
		c.once.Do(func() { close(c.done) })
		return nil
	}
	sl, cl := linked(t, ctx, srv, cli)

	// Both readers are at the gate with their first frame, and nothing is
	// read: the sockets fill, and then the outboxes.
	var wg sync.WaitGroup
	for _, l := range []*Link{sl, cl} {
		wg.Add(1)
		go func(l *Link) { defer wg.Done(); fill(t, l, big) }(l)
	}
	wg.Wait()
	if sl.Queued() != 8 || cl.Queued() != 8 {
		t.Fatalf("the outboxes have %d and %d frames, want 8 and 8", sl.Queued(), cl.Queued())
	}
	close(gate)
	for name, e := range map[string]*end{"listening": s, "dialling": c} {
		select {
		case <-e.done:
		case <-time.After(10 * time.Second):
			t.Fatalf("the reader of the %s end waited for its own writer: its answer did not come back in 10 seconds", name)
		}
	}
	if sl.out.Congested() || cl.out.Congested() {
		t.Errorf("an outbox is marked as congested, and no send waited its whole timeout")
	}
}

// The dialling end has a burst of its own in its outbox, and the listening
// end reads it at a pace: 1 frame each second, as a listener with a rate
// limit does. The listening end sends 10 small frames, and the dialling
// end answers each. Its reader reads the 10 at its own pace, in less than
// 2 seconds.
//
// Until v0.1.150 each answer waited for room in the outbox, and room came
// when the other end had read 1 frame. The reader read at the pace of its
// own writer, and no send was refused: 10 frames in 810 milliseconds
// against a pace of 100 milliseconds, which is 7 to 9 seconds here.
func TestAReaderThatAnswersIsNotPacedByItsOwnWriter(t *testing.T) {
	longTimeout(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	big := make([]byte, 64<<10)

	gate := make(chan struct{})
	var read, first, tenth atomic.Int64
	srv, cli := &Server{}, &Client{}
	srv.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
		return nil
	}
	cli.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		switch read.Add(1) {
		case 1:
			first.Store(time.Now().UnixNano())
		case 10:
			tenth.Store(time.Now().UnixNano())
		}
		cli.Send(ctx, "", big) //nolint:errcheck
		return nil
	}
	sl, cl := linked(t, ctx, srv, cli)
	fill(t, cl, big)
	close(gate)
	for i := 0; i < 10; i++ {
		if err := sl.Send([]byte("small")); err != nil {
			t.Fatalf("small frame %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for tenth.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if tenth.Load() == 0 {
		t.Fatalf("the dialling end read %d of 10 small frames in 5 seconds: its reader waited for its own writer", read.Load())
	}
	if took := time.Duration(tenth.Load() - first.Load()); took > 2*time.Second {
		t.Errorf("the reader took %v for 10 small frames: it read at the pace of its own writer", took.Round(10*time.Millisecond))
	}
}

// The dialling end of a link answers each frame that it reads, and the
// listening end has stopped reading: its handler does not come back. The
// listening end sends 200 frames. The answers of 64 KiB fill the socket
// and then the 8 places of the outbox of the dialling end. The dialling
// end reads all 200: its reader does not wait for its writer. This is the
// carrier of the fault, which did not read its link while its own burst
// waited. With the send timeout of 1 minute, 1 wait of the reader is
// longer than the 15 seconds that the test allows.
func TestTheReaderOfADiallingEndNeverWaitsOnAPeerThatStoppedReading(t *testing.T) {
	longTimeout(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	big := make([]byte, 64<<10)

	stuck := make(chan struct{})
	defer close(stuck)
	var read atomic.Int64
	srv, cli := &Server{}, &Client{}
	srv.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		<-stuck
		return nil
	}
	cli.OnMessage = func(ctx context.Context, peer string, raw []byte) error {
		read.Add(1)
		cli.Send(ctx, "", big) //nolint:errcheck
		return nil
	}
	sl, _ := linked(t, ctx, srv, cli)
	const n = 200
	go func() {
		for i := 0; i < n; i++ {
			if err := sl.Send([]byte("frame")); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(15 * time.Second)
	for read.Load() < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := read.Load(); got < n {
		t.Fatalf("the dialling end read %d of %d frames while its answers were not read: its reader waited for its writer", got, n)
	}
}

// A send with the mark of a reader does not wait, and a send with no mark
// waits as before. The writer holds 1 frame and the queue has its 2. A
// send with the mark is refused at once, and the outbox is not marked as
// congested. A send with no mark waits: it has not come back after 100
// milliseconds. When the writer goes on, that send has its room and is
// queued. That wait is the back-pressure of a program that makes traffic.
func TestASendWithNoMarkWaitsAndASendOfAReaderDoesNot(t *testing.T) {
	longTimeout(t)
	release := make(chan struct{})
	taken := make(chan struct{}, 8)
	o := NewOutbox(2, func(raw []byte) error { taken <- struct{}{}; <-release; return nil }, func(error) {})
	defer o.Close()
	if err := o.Send([]byte("x")); err != nil {
		t.Fatal(err)
	}
	<-taken
	for i := 0; i < 2; i++ {
		if err := o.Send([]byte("x")); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	marked := make(chan error, 1)
	go func() { marked <- o.SendFrom(WithNoWait(context.Background()), []byte("x")) }()
	select {
	case err := <-marked:
		if !errors.Is(err, ErrCongested) {
			t.Fatalf("a send of a reader on a full queue: %v, want ErrCongested", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a send of a reader waited for room in a full queue")
	}
	if o.Congested() {
		t.Errorf("the outbox is marked as congested, and no send waited its whole timeout")
	}

	plain := make(chan error, 1)
	go func() { plain <- o.SendFrom(context.Background(), []byte("x")) }()
	select {
	case err := <-plain:
		t.Fatalf("a send with no mark came back at once from a full queue (%v): it has no back-pressure", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-plain:
		if err != nil {
			t.Errorf("a send with no mark, when the queue had room again: %v, want a frame that is queued", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a send with no mark did not come back when the queue had room")
	}
}
