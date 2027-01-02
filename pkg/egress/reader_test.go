package egress

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
)

// wired is what the writer of a test's link put on the wire.
type wired struct {
	mu     sync.Mutex
	frames []string
}

// texts is the last line of each frame on the wire, in order.
func (w *wired) texts() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, raw := range w.frames {
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		out = append(out, lines[len(lines)-1])
	}
	return strings.Join(out, " ")
}

func (w *wired) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.frames)
}

// outboxed is a router on a clock that the test holds, with 1 peer, "1G",
// whose sender is the outbox of a link. The writer of the link holds each
// frame until the test closes release, and says on taken that it has one.
// The send timeout is 1 minute: a send that waits for room does not come
// back in the time of the test.
func outboxed(t *testing.T, places int, policy config.Retry) (r *Router, o *transport.Outbox, w *wired, logged *lines, taken chan struct{}, release chan struct{}, at func(time.Duration)) {
	t.Helper()
	old := transport.SendTimeout
	transport.SendTimeout = time.Minute
	t.Cleanup(func() { transport.SendTimeout = old })
	r, _, logged, at = clocked(t, policy)
	if policy.Initial == 0 {
		policy.Initial = 2 * time.Second
	}
	w, taken, release = &wired{}, make(chan struct{}, 64), make(chan struct{})
	o = transport.NewOutboxFor("1G", false, places, func(raw []byte) error {
		taken <- struct{}{}
		<-release
		w.mu.Lock()
		w.frames = append(w.frames, string(raw))
		w.mu.Unlock()
		return nil
	}, func(error) {})
	t.Cleanup(o.Close)
	r.Register("1G", SenderFunc{
		Fn:   func(ctx context.Context, raw []byte) error { return o.SendFrom(ctx, raw) },
		Desc: "the outbox of a link",
	}, policy, store.FormatTypeB)
	return r, o, w, logged, taken, release, at
}

// flush makes passes of the router, 100 milliseconds of the held clock
// apart, until no message waits and the writer has taken each frame.
func flush(t *testing.T, r *Router, o *transport.Outbox, w *wired, at func(time.Duration), from time.Duration, frames int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for pass := 0; r.QueueDepth() > 0 || w.count() < frames; pass++ {
		if time.Now().After(deadline) {
			t.Fatalf("%d messages wait and the wire has %d of %d frames after %d passes", r.QueueDepth(), w.count(), frames, pass)
		}
		at(from + time.Duration(pass)*100*ms)
		r.drain(context.Background())
		for o.Depth() > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
}

// The cost of a reader that never waits, with the counts. A node with no
// spool answers a burst of 20 messages from the goroutine that reads a
// link. The link takes 5: its writer holds 1, and its outbox has 4
// places. The backlog of the peer takes 6 (max_queue). Of the 20:
//
//	m1 to m5 (normal)      the link takes them
//	m6 (normal)            the outbox refuses it at once: it begins the backlog
//	m7 m8 (normal), m9 m10 (deferred), m11 (normal)   behind it: 6 wait
//	m12 (normal)           takes the place of m10, which is given up
//	m13 (deferred)         refused: no band is less urgent
//	m14 (urgent)           takes the place of m9
//	m15 (normal)           refused
//	m16 (urgent)           takes the place of m12
//	m17 to m20 (normal)    refused
//
// So 5 are sent, 6 wait, 6 are refused by the full backlog and 3 are given
// up for a more urgent one: 20. No send waits. A send is counted as sent
// only when the link took the message. A pass of the router on the full
// link is refused at once and sends nothing. When the writer goes on, the
// wire has the 5, then the urgent band, then the normal band in the order
// in which its messages came.
//
// Until v0.1.150 the send of m6 waited the whole send timeout for room,
// and the reader read nothing in that time: the peer was slowed, and no
// message was refused while the peer could wait.
func TestAReaderThatAnswersABurstHasTheRestRefusedByBand(t *testing.T) {
	r, o, w, logged, taken, release, at := outboxed(t, 4, config.Retry{MaxQueue: 6})
	const (
		congestions = `jetway_outbox_congested_total{peer="1G"}`
		sentOK      = `jetway_egress_attempts_total{peer="1G",result="ok"}`
		sentError   = `jetway_egress_attempts_total{peer="1G",result="error"}`
	)
	before := map[string]float64{}
	for _, m := range []string{congestions, sentOK, sentError, refusals, abandoned} {
		before[m] = metric(m)
	}
	rose := func(m string) float64 { return metric(m) - before[m] }

	reader := transport.WithNoWait(context.Background())
	burst := []struct{ prio, text, want string }{
		{"QK", "m1", "sent"}, {"QK", "m2", "sent"}, {"QK", "m3", "sent"}, {"QK", "m4", "sent"}, {"QK", "m5", "sent"},
		{"QK", "m6", "waits"}, {"QK", "m7", "waits"}, {"QK", "m8", "waits"}, {"QD", "m9", "waits"}, {"QD", "m10", "waits"},
		{"QK", "m11", "waits"}, {"QK", "m12", "waits"}, {"QD", "m13", "full"}, {"QU", "m14", "waits"}, {"QK", "m15", "full"},
		{"QU", "m16", "waits"}, {"QK", "m17", "full"}, {"QK", "m18", "full"}, {"QK", "m19", "full"}, {"QK", "m20", "full"},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i, m := range burst {
			err := r.SendMessage(reader, "", "1G", typeB(m.prio, m.text))
			got := "sent"
			switch {
			case errors.Is(err, ErrQueueFull):
				got = "full"
			case Queued(err):
				got = "waits"
			case err != nil:
				got = err.Error()
			}
			if got != m.want {
				t.Errorf("%s: %s (%v), want %s", m.text, got, err, m.want)
			}
			if i == 0 {
				// The writer has m1, and the 4 places of the outbox are free.
				<-taken
			}
			if m.text == "m6" && !errors.Is(err, transport.ErrCongested) {
				t.Errorf("m6: %v, want the refusal of the link in the error", err)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a send of the reader waited for the writer of the link")
	}
	if got := r.QueueDepth(); got != 6 {
		t.Errorf("%d messages wait, want 6", got)
	}
	for _, c := range []struct {
		name string
		want float64
	}{{sentOK, 5}, {sentError, 1}, {congestions, 1}, {refusals, 6}, {abandoned, 3}} {
		if got := rose(c.name); got != c.want {
			t.Errorf("%s went up by %v, want %v", c.name, got, c.want)
		}
	}
	if got := metric(waitGauge); got != 6 {
		t.Errorf("jetway_egress_retry_queue is %v, want 6", got)
	}
	if got := logged.messagesOf(giveUpLine); got != 3 {
		t.Errorf("%d messages were given up for a more urgent one, want 3: m10, m9 and m12", got)
	}

	// A pass on the link that is full: m14 is refused at once, and the 6
	// wait.
	at(100 * ms)
	pass := make(chan struct{})
	go func() { r.drain(context.Background()); close(pass) }()
	select {
	case <-pass:
	case <-time.After(10 * time.Second):
		t.Fatal("a pass of the router waited for the writer of the link")
	}
	if r.QueueDepth() != 6 || rose(sentError) != 2 || rose(congestions) != 2 || rose(sentOK) != 5 {
		t.Errorf("after a pass on the full link %d messages wait, and the sends that failed, the refusals of the outbox and the sends that went rose by %v, %v and %v, want 6, 2, 2 and 5",
			r.QueueDepth(), rose(sentError), rose(congestions), rose(sentOK))
	}

	close(release)
	flush(t, r, o, w, at, 200*ms, 11)
	if got, want := w.texts(), "m1 m2 m3 m4 m5 m14 m16 m6 m7 m8 m11"; got != want {
		t.Errorf("the wire has %q, want %q", got, want)
	}
	if got := rose(sentOK); got != 11 {
		t.Errorf("%v sends are counted as sent, want 11: the frames on the wire", got)
	}
}

// A message that the link refused keeps its place. The writer holds "k1"
// and the outbox has 1 place, which "k2" takes. "k3" is refused at once
// and begins the backlog. The writer then goes on, and the link has room.
// "k4" comes: it goes behind "k3" with no send, though the link has room.
// The passes send "k3" and then "k4": the wire has the 4 in the order in
// which they came.
func TestAMessageOfAReaderThatIsRefusedKeepsItsPlace(t *testing.T) {
	r, o, w, _, taken, release, at := outboxed(t, 1, config.Retry{})
	reader := transport.WithNoWait(context.Background())
	send := func(text string) error { return r.SendMessage(reader, "", "1G", typeB("QK", text)) }
	if err := send("k1"); err != nil {
		t.Fatalf("k1: %v, want a send", err)
	}
	<-taken
	if err := send("k2"); err != nil {
		t.Fatalf("k2: %v, want a send", err)
	}
	if err := send("k3"); !Queued(err) || !errors.Is(err, transport.ErrCongested) {
		t.Fatalf("k3: %v, want a message that waits, with the refusal of the link", err)
	}
	close(release)
	for deadline := time.Now().Add(5 * time.Second); w.count() < 2; {
		if time.Now().After(deadline) {
			t.Fatalf("the wire has %d frames, want 2", w.count())
		}
		time.Sleep(time.Millisecond)
	}
	if err := send("k4"); !Queued(err) {
		t.Fatalf("k4: %v, want a message that waits behind k3", err)
	}
	if got := w.count() + o.Depth(); got != 2 {
		t.Fatalf("the link has %d frames, want 2: k4 is not sent ahead of k3", got)
	}
	flush(t, r, o, w, at, 100*ms, 4)
	if got := w.texts(); got != "k1 k2 k3 k4" {
		t.Errorf("the wire has %q, want %q", got, "k1 k2 k3 k4")
	}
}
