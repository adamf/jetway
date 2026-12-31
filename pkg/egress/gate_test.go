package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
)

// link is a sender that a test tells what to answer. It counts each send
// and keeps what went through.
type link struct {
	mu    sync.Mutex
	err   func(raw string) error
	calls int
	sent  []string
}

func (l *link) Send(ctx context.Context, raw []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.err != nil {
		if err := l.err(string(raw)); err != nil {
			return err
		}
	}
	l.sent = append(l.sent, string(raw))
	return nil
}

func (l *link) Describe() string { return "link" }

func (l *link) answer(err func(raw string) error) {
	l.mu.Lock()
	l.err = err
	l.mu.Unlock()
}

func (l *link) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// texts is the last line of each message that went through, in order.
func (l *link) texts() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, raw := range l.sent {
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		out = append(out, lines[len(lines)-1])
	}
	return strings.Join(out, " ")
}

// lines counts the records of a log by level and message.
type lines struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *lines) Enabled(context.Context, slog.Level) bool { return true }
func (l *lines) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *lines) WithGroup(string) slog.Handler            { return l }
func (l *lines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n == nil {
		l.n = map[string]int{}
	}
	l.n[r.Level.String()+" "+r.Message]++
	return nil
}

func (l *lines) of(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n[key]
}

// clocked is a router with 1 peer and a clock that the test moves. The
// policy has a first backoff of 2 seconds that doubles.
func clocked(t *testing.T, attempts int, max time.Duration) (*Router, *link, *lines, func(seconds int)) {
	t.Helper()
	logged := &lines{}
	r := NewRouter(nil, slog.New(logged))
	start := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)
	at := start
	r.now = func() time.Time { return at }
	l := &link{}
	r.Register("1G", l, config.Retry{MaxAttempts: attempts, Initial: 2 * time.Second, Max: max}, store.FormatTypeB)
	return r, l, logged, func(seconds int) { at = start.Add(time.Duration(seconds) * time.Second) }
}

var congested = func(string) error { return transport.ErrCongested }

// passes is how many passes of the redelivery read the queue.
func passes(r *Router) int {
	r.qmu.Lock()
	defer r.qmu.Unlock()
	return r.reads
}

// A peer that has stopped reading refuses each message. 1,000 messages
// wait for it. When they come due, the queue sends 1 of them, the link
// refuses it, and the other 999 are not sent: 1,001 sends, where each
// message was sent again before, which is 2,000. The log has 1 line for
// the send that failed and 1 line for the 999, not 1,000 lines.
func TestALinkThatRefusesIsTriedOnceInAPass(t *testing.T) {
	r, l, logged, at := clocked(t, 8, 5*time.Minute)
	l.answer(congested)
	for i := 0; i < 1000; i++ {
		if err := r.Send(context.Background(), "1G", typeB("QK", fmt.Sprintf("m%d", i))); !errors.Is(err, transport.ErrCongested) {
			t.Fatalf("send %d: %v, want the link's refusal", i, err)
		}
	}
	if got := l.count(); got != 1000 {
		t.Fatalf("%d sends for 1,000 messages, want 1,000", got)
	}

	// A pass before the first backoff has nothing to do.
	at(1)
	r.drain(context.Background())
	if got := l.count(); got != 1000 {
		t.Fatalf("a pass 1 second after the failures made %d sends, want none", got-1000)
	}
	if got := passes(r); got != 0 {
		t.Errorf("%d passes read the queue before a message was due, want none", got)
	}

	at(2)
	r.drain(context.Background())
	if got := l.count(); got != 1001 {
		t.Errorf("the pass in which 1,000 messages came due made %d sends, want 1", got-1000)
	}
	if got := r.QueueDepth(); got != 1000 {
		t.Errorf("%d messages wait, want 1,000: none is given up after 2 of 8 attempts", got)
	}
	if got := logged.of("WARN redelivery failed, will retry"); got != 1 {
		t.Errorf("%d lines for a redelivery that failed, want 1", got)
	}
	if got := logged.of("WARN messages wait for a link that refused a message"); got != 1 {
		t.Errorf("%d lines for the messages that wait, want 1", got)
	}

	// The second backoff is 4 seconds, so each message is due at second 6
	// and none before. The gate of second 2 is open again at second 4.
	at(5)
	r.drain(context.Background())
	if got := l.count(); got != 1001 {
		t.Errorf("a pass at second 5 made %d sends, want none: no message is due", got-1001)
	}
	if got := passes(r); got != 1 {
		t.Errorf("%d passes read the queue of 1,000 messages to second 5, want 1: that of second 2", got)
	}
	at(6)
	r.drain(context.Background())
	if got := l.count(); got != 1002 {
		t.Errorf("the pass at second 6 made %d sends, want 1", got-1001)
	}
}

// A message that waits behind a link that is down is given up when its
// own attempts are done, as it was when each attempt was a send. With 3
// attempts and backoffs of 2 and 4 seconds, 2 messages that fail at
// second 0 are due at second 2 and at second 6, and are given up at
// second 6. The link has 4 sends: 2 at second 0, 1 at second 2 and 1 at
// second 6. It had 6.
func TestAMessageThatWaitsIsGivenUpAfterItsAttempts(t *testing.T) {
	r, l, logged, at := clocked(t, 3, 5*time.Minute)
	l.answer(congested)
	for _, text := range []string{"a", "b"} {
		_ = r.Send(context.Background(), "1G", typeB("QK", text))
	}
	at(2)
	r.drain(context.Background())
	if got := r.QueueDepth(); got != 2 {
		t.Fatalf("after the second attempt %d messages wait, want 2", got)
	}
	at(6)
	r.drain(context.Background())
	if got := r.QueueDepth(); got != 0 {
		t.Errorf("after the third attempt %d messages wait, want none", got)
	}
	if got := logged.of("ERROR giving up on delivery after the configured attempts"); got != 2 {
		t.Errorf("%d messages were given up, want 2", got)
	}
	if got := l.count(); got != 4 {
		t.Errorf("the link had %d sends, want 4", got)
	}
}

// The link carries traffic again, and the messages that wait go in the
// order in which they first waited. The backoff is 2 seconds each time.
// k1 fails at second 0 and k2 at second 1. At second 2 k1 is due, and
// the link refused k2 a second ago, so k1 waits to second 4 and is now
// behind k2 in the queue. At second 4 both are due and the link is up:
// k1 goes, and then k2.
func TestMessagesGoInTheOrderInWhichTheyFirstWaited(t *testing.T) {
	r, l, _, at := clocked(t, 8, 2*time.Second)
	l.answer(congested)
	_ = r.Send(context.Background(), "1G", typeB("QK", "k1"))
	at(1)
	_ = r.Send(context.Background(), "1G", typeB("QK", "k2"))
	at(2)
	r.drain(context.Background())
	if got := l.count(); got != 2 {
		t.Fatalf("the pass at second 2 made %d sends, want none: the link refused a message at second 1", got-2)
	}
	l.answer(nil)
	at(4)
	r.drain(context.Background())
	if got := l.texts(); got != "k1 k2" {
		t.Errorf("the messages went as %q, want %q", got, "k1 k2")
	}
	if got := r.QueueDepth(); got != 0 {
		t.Errorf("%d messages wait, want none", got)
	}
}

// A link that takes a message is open: the messages behind it are sent in
// the same pass. 3 messages fail at second 0. At second 2 the link is up,
// and the pass sends all 3.
func TestALinkThatCarriesAgainGetsEachMessageThatIsDue(t *testing.T) {
	r, l, logged, at := clocked(t, 8, 5*time.Minute)
	l.answer(congested)
	for _, text := range []string{"a", "b", "c"} {
		_ = r.Send(context.Background(), "1G", typeB("QK", text))
	}
	l.answer(nil)
	at(2)
	r.drain(context.Background())
	if got := l.texts(); got != "a b c" {
		t.Errorf("the messages went as %q, want %q", got, "a b c")
	}
	if got := logged.of("WARN messages wait for a link that refused a message"); got != 0 {
		t.Errorf("%d lines for messages that wait, want none", got)
	}
}

// A message that the peer itself refuses does not close the link. At
// second 0 the link is down for "bad" and for "good". At second 2 the
// peer answers: it refuses "bad" and takes each other message. The pass
// sends both, and "good" goes through.
func TestAMessageThatThePeerRefusesDoesNotCloseTheLink(t *testing.T) {
	r, l, _, at := clocked(t, 8, 5*time.Minute)
	l.answer(congested)
	_ = r.Send(context.Background(), "1G", typeB("QK", "bad"))
	_ = r.Send(context.Background(), "1G", typeB("QK", "good"))
	l.answer(func(raw string) error {
		if strings.Contains(raw, "bad") {
			return fmt.Errorf("%w: 400", ErrRejected)
		}
		return nil
	})
	at(2)
	r.drain(context.Background())
	if got := l.count(); got != 4 {
		t.Errorf("the pass made %d sends, want 2", got-2)
	}
	if got := l.texts(); got != "good" {
		t.Errorf("%q went through, want %q", got, "good")
	}
	if got := r.QueueDepth(); got != 1 {
		t.Errorf("%d messages wait, want 1: the message that the peer refused", got)
	}
}

// A send that goes through opens the link for the queue. "a" fails at
// second 0, and the link is closed to second 2. "b" fails at second 1,
// which closes it to second 3. A direct send of "c" at second 2 goes
// through. The pass at second 2 then sends "a".
func TestASendThatGoesThroughOpensTheLink(t *testing.T) {
	r, l, _, at := clocked(t, 8, 5*time.Minute)
	l.answer(congested)
	_ = r.Send(context.Background(), "1G", typeB("QK", "a"))
	at(1)
	_ = r.Send(context.Background(), "1G", typeB("QK", "b"))
	l.answer(nil)
	at(2)
	if err := r.Send(context.Background(), "1G", typeB("QK", "c")); err != nil {
		t.Fatal(err)
	}
	r.drain(context.Background())
	if got := l.texts(); got != "c a" {
		t.Errorf("the messages went as %q, want %q", got, "c a")
	}
}

// An HTTP answer of 400 is a refusal of the request, and 503 and 429 are
// of the server or of its load.
func TestAnHTTPClientErrorIsARefusalOfTheMessage(t *testing.T) {
	status := http.StatusBadRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	h, err := NewHTTPSPost(config.Egress{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status   int
		rejected bool
	}{{400, true}, {404, true}, {422, true}, {408, false}, {425, false}, {429, false}, {500, false}, {503, false}} {
		status = c.status
		err := h.Send(context.Background(), []byte("x"))
		if err == nil {
			t.Fatalf("status %d: no error", c.status)
		}
		if got := errors.Is(err, ErrRejected); got != c.rejected {
			t.Errorf("status %d: a refusal of the message is %v, want %v (%v)", c.status, got, c.rejected, err)
		}
	}
}

// A message that fails now is due before a message that has failed 3
// times. "a" fails at seconds 0, 2 and 6, and is due again at second 14.
// "b" fails at second 7 and is due at second 9. The link is up at second
// 9, and the pass of that second sends "b".
func TestANewMessageIsDueBeforeAnOldOne(t *testing.T) {
	r, l, _, at := clocked(t, 8, 5*time.Minute)
	l.answer(congested)
	_ = r.Send(context.Background(), "1G", typeB("QK", "a"))
	for _, second := range []int{2, 6} {
		at(second)
		r.drain(context.Background())
	}
	if got := l.count(); got != 3 {
		t.Fatalf("the link had %d sends of the first message, want 3", got)
	}
	at(7)
	_ = r.Send(context.Background(), "1G", typeB("QK", "b"))
	l.answer(nil)
	at(9)
	r.drain(context.Background())
	if got := l.texts(); got != "b" {
		t.Errorf("at second 9 %q went through, want %q", got, "b")
	}
	// 3 passes read the queue, at seconds 2, 6 and 9. The message that
	// waits is due at second 14, so a pass at second 10 does not read it.
	at(10)
	r.drain(context.Background())
	if got := passes(r); got != 3 {
		t.Errorf("%d passes read the queue to second 10, want 3", got)
	}
	at(14)
	r.drain(context.Background())
	if got := l.texts(); got != "b a" {
		t.Errorf("at second 14 %q went through, want %q", got, "b a")
	}
}
