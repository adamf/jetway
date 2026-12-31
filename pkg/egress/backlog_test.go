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

// raws is each message that went through, as it was on the wire.
func (l *link) raws() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.sent...)
}

// texts is the last line of each message that went through, in order.
func (l *link) texts() string {
	var out []string
	for _, raw := range l.raws() {
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		out = append(out, lines[len(lines)-1])
	}
	return strings.Join(out, " ")
}

// lines counts the records of a log by level and message, and adds up the
// "messages" of each.
type lines struct {
	mu       sync.Mutex
	n        map[string]int
	messages map[string]int
}

func (l *lines) Enabled(context.Context, slog.Level) bool { return true }
func (l *lines) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *lines) WithGroup(string) slog.Handler            { return l }
func (l *lines) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n == nil {
		l.n, l.messages = map[string]int{}, map[string]int{}
	}
	key := r.Level.String() + " " + r.Message
	l.n[key]++
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "messages" {
			l.messages[key] += int(a.Value.Int64())
		}
		if a.Key == "refused" {
			l.messages[key+" refused"] += int(a.Value.Int64())
		}
		return true
	})
	return nil
}

func (l *lines) of(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n[key]
}

func (l *lines) messagesOf(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.messages[key]
}

const (
	waitLine   = "WARN messages wait for a link"
	giveUpLine = "ERROR giving up on delivery"
)

// clocked is a router with 1 peer and a clock that the test moves. The
// policy has a first backoff of 2 seconds that doubles.
func clocked(t *testing.T, policy config.Retry) (*Router, *link, *lines, func(time.Duration)) {
	t.Helper()
	logged := &lines{}
	r := NewRouter(nil, slog.New(logged))
	start := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	at := start
	r.now = func() time.Time { return at }
	l := &link{}
	if policy.Initial == 0 {
		policy.Initial = 2 * time.Second
	}
	r.Register("1G", l, policy, store.FormatTypeB)
	return r, l, logged, func(d time.Duration) { at = start.Add(d) }
}

var (
	congested = func(string) error { return transport.ErrCongested }
	down      = func(string) error { return errors.New("link down") }
	ms        = time.Millisecond
)

func send(r *Router, prio, text string) error {
	return r.Send(context.Background(), "1G", typeB(prio, text))
}

// A peer that has fallen behind refuses a message. 1,000 messages come for
// it. The first is sent and refused. The other 999 go behind it with no
// send. While the link is congested it has 1 send each 100 milliseconds:
// 11 sends in 1.1 seconds after the first, where each message was sent
// again before. When the link takes messages, the 1,000 go in the order
// in which they came, 512 in the first pass and 488 in the next. Only the
// first, which was given to the link before, has the mark of a possible
// duplicate.
func TestALinkThatIsCongestedHasOneSendInAPause(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{})
	l.answer(congested)
	for i := 0; i < 1000; i++ {
		err := send(r, "QK", fmt.Sprintf("m%d", i))
		if !Queued(err) || !errors.Is(err, transport.ErrCongested) {
			t.Fatalf("send %d: %v, want a message that waits, with the link's refusal", i, err)
		}
	}
	if got := l.count(); got != 1 {
		t.Fatalf("the link had %d sends for 1,000 messages, want 1: the others go behind the first", got)
	}
	if got := r.QueueDepth(); got != 1000 {
		t.Fatalf("%d messages wait, want 1,000", got)
	}

	at(50 * ms)
	r.drain(context.Background())
	if got := l.count(); got != 1 {
		t.Errorf("a pass 50 milliseconds after the refusal made %d sends, want none", got-1)
	}
	for i := 1; i <= 11; i++ {
		at(time.Duration(i) * 100 * ms)
		r.drain(context.Background())
	}
	if got := l.count(); got != 12 {
		t.Errorf("the link had %d sends in 1.1 seconds, want 12: the first and 1 each 100 milliseconds", got)
	}
	if got := r.QueueDepth(); got != 1000 {
		t.Errorf("%d messages wait, want 1,000: a congested link gives no message up", got)
	}
	if got := logged.of(waitLine); got != 1 {
		t.Errorf("%d lines for the messages that wait, want 1", got)
	}
	if got := logged.of(giveUpLine); got != 0 {
		t.Errorf("%d lines for messages given up, want none", got)
	}

	l.answer(nil)
	at(1200 * ms)
	r.drain(context.Background())
	if got := len(l.raws()); got != 512 {
		t.Errorf("the first pass on the open link sent %d messages, want 512", got)
	}
	r.drain(context.Background())
	sent := l.raws()
	if len(sent) != 1000 || r.QueueDepth() != 0 {
		t.Fatalf("%d messages went and %d wait, want 1,000 and none", len(sent), r.QueueDepth())
	}
	for i, raw := range sent {
		if !strings.HasSuffix(strings.TrimSpace(raw), fmt.Sprintf("m%d", i)) {
			t.Fatalf("message %d on the wire is %q, want m%d: the messages go in the order in which they came", i, raw, i)
		}
	}
	if !strings.Contains(sent[0], "PDM") {
		t.Errorf("the first message was given to the link 2 times and has no mark of a possible duplicate: %q", sent[0])
	}
	if strings.Contains(sent[1], "PDM") {
		t.Errorf("the second message went for the first time and has the mark of a possible duplicate: %q", sent[1])
	}
}

// A link that is down. The policy has 3 attempts and backoffs of 2 and 4
// seconds, so a message waits 6 seconds. "a" is sent at second 0 and
// refused, and "b" goes behind it. The link is tried at second 2 and at
// second 6 with "a". At second 6 both have waited their 6 seconds and
// the link has just refused "a": both are given up. The link had 3 sends.
// Before v0.1.139 it had 6.
func TestALinkThatIsDownGivesUpAfterTheTimeOfItsAttempts(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{MaxAttempts: 3})
	l.answer(down)
	for _, text := range []string{"a", "b"} {
		if err := send(r, "QK", text); !Queued(err) {
			t.Fatalf("%s: %v, want a message that waits", text, err)
		}
	}
	at(1900 * ms)
	r.drain(context.Background())
	if got := l.count(); got != 1 {
		t.Fatalf("the link had %d sends before second 2, want 1", got)
	}
	at(2 * time.Second)
	r.drain(context.Background())
	if l.count() != 2 || r.QueueDepth() != 2 {
		t.Fatalf("at second 2 the link had %d sends and %d messages wait, want 2 and 2", l.count(), r.QueueDepth())
	}
	at(5900 * ms)
	r.drain(context.Background())
	if got := l.count(); got != 2 {
		t.Fatalf("the link had %d sends before second 6, want 2: the second backoff is 4 seconds", got)
	}
	at(6 * time.Second)
	r.drain(context.Background())
	if got := l.count(); got != 3 {
		t.Errorf("the link had %d sends, want 3", got)
	}
	if got := r.QueueDepth(); got != 0 {
		t.Errorf("%d messages wait at second 6, want none", got)
	}
	if got := logged.messagesOf(giveUpLine); got != 2 {
		t.Errorf("%d messages were given up, want 2", got)
	}
}

// A message for a peer that has a backlog goes behind the backlog. "a" is
// refused at 0. The link has room again at once. "b" comes 50
// milliseconds later: it is not sent, because "a" waits. The pass at 100
// milliseconds sends "a" and then "b". Before v0.1.140 "b" went at once,
// ahead of "a".
func TestANewMessageGoesBehindTheBacklog(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	l.answer(congested)
	_ = send(r, "QK", "a")
	l.answer(nil)
	at(50 * ms)
	if err := send(r, "QK", "b"); !Queued(err) {
		t.Fatalf("b: %v, want a message that waits behind the backlog", err)
	}
	if got := l.count(); got != 1 {
		t.Fatalf("the link had %d sends, want 1: b is not sent while a waits", got)
	}
	at(100 * ms)
	r.drain(context.Background())
	if got := l.texts(); got != "a b" {
		t.Errorf("the messages went as %q, want %q", got, "a b")
	}
	// "a" was given to the link before, and "b" was not.
	if sent := l.raws(); len(sent) == 2 && (!strings.Contains(sent[0], "PDM") || strings.Contains(sent[1], "PDM")) {
		t.Errorf("the mark of a possible duplicate is on %v, want it on the first only", []bool{strings.Contains(sent[0], "PDM"), strings.Contains(sent[1], "PDM")})
	}
	// The backlog is gone: the next message is sent at once.
	if err := send(r, "QK", "c"); err != nil {
		t.Errorf("c after the backlog: %v, want a send", err)
	}
}

// A backlog goes out by service band, and a band in the order in which
// its messages came.
func TestUrgentGoesFirstAndABandInTheOrderOfArrival(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	l.answer(congested)
	for _, m := range [][2]string{{"QN", "n1"}, {"QK", "k1"}, {"QU", "u1"}, {"QK", "k2"}, {"QD", "d1"}, {"QS", "s1"}} {
		_ = send(r, m[0], m[1])
	}
	l.answer(nil)
	at(100 * ms)
	r.drain(context.Background())
	if got := l.texts(); got != "u1 s1 k1 k2 n1 d1" {
		t.Errorf("the backlog went as %q, want %q", got, "u1 s1 k1 k2 n1 d1")
	}
}

// A message that the peer itself refuses is put aside, and does not hold
// the others. With 3 attempts and backoffs of 2 and 4 seconds, "bad" is
// refused at seconds 0, 2 and 6, and is given up at second 6. "good"
// comes at second 0 and is sent at once.
func TestAMessageThatThePeerRefusesGoesAside(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{MaxAttempts: 3})
	l.answer(func(raw string) error {
		if strings.Contains(raw, "bad") {
			return fmt.Errorf("%w: 400", ErrRejected)
		}
		return nil
	})
	if err := send(r, "QK", "bad"); !Queued(err) || !errors.Is(err, ErrRejected) {
		t.Fatalf("bad: %v, want a message that waits, with the peer's refusal", err)
	}
	if err := send(r, "QK", "good"); err != nil {
		t.Fatalf("good: %v, want a send: a message that the peer refused holds no other", err)
	}
	at(2 * time.Second)
	r.drain(context.Background())
	if l.count() != 3 || r.QueueDepth() != 1 {
		t.Fatalf("at second 2 the link had %d sends and %d messages wait, want 3 and 1", l.count(), r.QueueDepth())
	}
	at(5900 * ms)
	r.drain(context.Background())
	if got := l.count(); got != 3 {
		t.Fatalf("the link had %d sends before second 6, want 3", got)
	}
	at(6 * time.Second)
	r.drain(context.Background())
	if l.count() != 4 || r.QueueDepth() != 0 {
		t.Errorf("at second 6 the link had %d sends and %d messages wait, want 4 and none", l.count(), r.QueueDepth())
	}
	if got := logged.messagesOf(giveUpLine); got != 1 {
		t.Errorf("%d messages were given up, want 1", got)
	}
	if got := l.texts(); got != "good" {
		t.Errorf("%q went through, want %q", got, "good")
	}
}

// A message of a backlog that the peer refuses goes aside, and the next
// one is sent in the same pass. The link is down at second 0 for "bad"
// and "good". At second 2 the peer answers: it refuses "bad" and takes
// "good".
func TestAMessageOfABacklogThatThePeerRefusesDoesNotHoldTheNext(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	l.answer(down)
	_ = send(r, "QK", "bad")
	_ = send(r, "QK", "good")
	l.answer(func(raw string) error {
		if strings.Contains(raw, "bad") {
			return fmt.Errorf("%w: 400", ErrRejected)
		}
		return nil
	})
	at(2 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "good" {
		t.Errorf("%q went through, want %q", got, "good")
	}
	if got := r.QueueDepth(); got != 1 {
		t.Errorf("%d messages wait, want 1: the message that the peer refused", got)
	}
}

// A backlog has at most the messages of its policy: 3 here. With "d1" and
// "d2" (deferred) and "k1" (normal) in it:
//   - "k2" (normal) takes the place of "d2", the newest of the band that is
//     less urgent, and "d2" is given up;
//   - "d3" (deferred) is refused: no band is less urgent;
//   - "u1" (urgent) takes the place of "d1";
//   - "u2" (urgent) takes the place of "k2", the newest of the normal band.
//
// The link then takes "u1", "u2" and "k1".
func TestABacklogThatIsFullTakesAMoreUrgentMessage(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{MaxQueue: 3})
	l.answer(congested)
	for _, m := range [][2]string{{"QD", "d1"}, {"QD", "d2"}, {"QK", "k1"}} {
		if err := send(r, m[0], m[1]); !Queued(err) {
			t.Fatalf("%s: %v, want a message that waits", m[1], err)
		}
	}
	if err := send(r, "QK", "k2"); !Queued(err) {
		t.Fatalf("k2: %v, want a message that waits in the place of d2", err)
	}
	if err := send(r, "QD", "d3"); !errors.Is(err, ErrQueueFull) || Queued(err) {
		t.Fatalf("d3: %v, want the refusal of a backlog that is full", err)
	}
	if err := send(r, "QU", "u1"); !Queued(err) {
		t.Fatalf("u1: %v, want a message that waits in the place of d1", err)
	}
	if err := send(r, "QU", "u2"); !Queued(err) {
		t.Fatalf("u2: %v, want a message that waits in the place of k2", err)
	}
	if got := r.QueueDepth(); got != 3 {
		t.Errorf("%d messages wait, want 3", got)
	}
	if got := logged.messagesOf(giveUpLine); got != 3 {
		t.Errorf("%d messages were given up for a more urgent one, want 3: d2, d1 and k2", got)
	}
	if got := l.count(); got != 1 {
		t.Errorf("the link had %d sends, want 1", got)
	}
	// The line of the log for the messages that wait has the count of
	// the messages that the backlog did not take: 1, "d3".
	at(100 * ms)
	r.drain(context.Background())
	if got := logged.messagesOf(waitLine + " refused"); got != 1 {
		t.Errorf("the log has %d messages that the full backlog did not take, want 1", got)
	}
	l.answer(nil)
	at(200 * ms)
	r.drain(context.Background())
	if got := l.texts(); got != "u1 u2 k1" {
		t.Errorf("the backlog went as %q, want %q", got, "u1 u2 k1")
	}
}

// A message waits its whole time on a link that stays congested, and no
// less. The policy has 3 attempts and backoffs of 2 and 4 seconds: 6
// seconds. The link has 1 send each 100 milliseconds: 60 sends to second
// 5.9, and the message still waits. The send of second 6 is refused, and
// the message is given up. A congested link does not count as an attempt:
// the peer is there.
func TestAMessageWaitsItsWholeTimeOnACongestedLink(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{MaxAttempts: 3})
	l.answer(congested)
	_ = send(r, "QK", "a")
	for i := 1; i <= 59; i++ {
		at(time.Duration(i) * 100 * ms)
		r.drain(context.Background())
	}
	if l.count() != 60 || r.QueueDepth() != 1 {
		t.Fatalf("at second 5.9 the link had %d sends and %d messages wait, want 60 and 1", l.count(), r.QueueDepth())
	}
	at(6 * time.Second)
	r.drain(context.Background())
	if l.count() != 61 || r.QueueDepth() != 0 {
		t.Errorf("at second 6 the link had %d sends and %d messages wait, want 61 and none", l.count(), r.QueueDepth())
	}
	if got := logged.messagesOf(giveUpLine); got != 1 {
		t.Errorf("%d messages were given up, want 1", got)
	}
}

// The log has 1 line each 10 seconds for the messages that wait for a
// peer, and not 1 for each send that the link refuses. In 25 seconds on a
// congested link there are 250 sends after the first, and 3 lines: at 0.1,
// 10.1 and 20.1 seconds.
func TestTheLogHasOneLineInTenSecondsForMessagesThatWait(t *testing.T) {
	r, l, logged, at := clocked(t, config.Retry{})
	l.answer(congested)
	_ = send(r, "QK", "a")
	_ = send(r, "QK", "b")
	for i := 1; i <= 250; i++ {
		at(time.Duration(i) * 100 * ms)
		r.drain(context.Background())
	}
	if got := l.count(); got != 251 {
		t.Errorf("the link had %d sends, want 251", got)
	}
	if got := logged.of(waitLine); got != 3 {
		t.Errorf("%d lines for the messages that wait, want 3", got)
	}
}

// A link that comes back after it was down takes its messages at once:
// the count of the sends that failed starts again. "a" is refused at
// seconds 0 and 2. The link is up at second 6 and takes "a". "b" is then
// refused at second 7, and the link is tried again 2 seconds later, not 8.
func TestALinkThatCameBackStartsItsBackoffAgain(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	l.answer(down)
	_ = send(r, "QK", "a")
	at(2 * time.Second)
	r.drain(context.Background())
	l.answer(nil)
	at(6 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "a" {
		t.Fatalf("%q went through at second 6, want %q", got, "a")
	}
	l.answer(down)
	at(7 * time.Second)
	_ = send(r, "QK", "b")
	l.answer(nil)
	at(8900 * ms)
	r.drain(context.Background())
	if got := l.texts(); got != "a" {
		t.Fatalf("%q went through before second 9, want %q", got, "a")
	}
	at(9 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "a b" {
		t.Errorf("%q went through at second 9, want %q", got, "a b")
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

// A message that a pass gave to the link, and that the link refused, goes
// out the next time with the mark of a possible duplicate. "a" is refused
// at 0 and "b" goes behind it. At 100 milliseconds the link takes "a" and
// refuses "b". At 200 milliseconds it takes "b", which was given to it 1
// time before.
func TestAMessageThatAPassOfferedHasTheMark(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	l.answer(congested)
	_ = send(r, "QK", "a")
	_ = send(r, "QK", "b")
	l.answer(func(raw string) error {
		if strings.HasSuffix(strings.TrimSpace(raw), "b") {
			return transport.ErrCongested
		}
		return nil
	})
	at(100 * ms)
	r.drain(context.Background())
	if got := l.texts(); got != "a" {
		t.Fatalf("%q went through at 100 milliseconds, want %q", got, "a")
	}
	l.answer(nil)
	at(200 * ms)
	r.drain(context.Background())
	sent := l.raws()
	if len(sent) != 2 || !strings.Contains(sent[1], "PDM") {
		t.Errorf("the second message went as %q, want it with the mark of a possible duplicate", sent)
	}
}
