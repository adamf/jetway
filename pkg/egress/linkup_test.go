package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/store"
)

// accepted is a router with 1 peer, "1G", that dials this node: its
// messages go back on the link that it opened (tcp_accept). The sender is
// the one that the node builds for such a peer. The test moves the clock
// and tells the link what to answer. The first backoff is 2 seconds, and
// it doubles.
func accepted(t *testing.T, policy config.Retry) (*Router, *link, *lines, func(time.Duration)) {
	t.Helper()
	r, l, logged, at := clocked(t, policy)
	if policy.Initial == 0 {
		policy.Initial = 2 * time.Second
	}
	s, err := Build(config.Peer{Name: "1G", Egress: config.Egress{Type: "tcp_accept"}},
		func(ctx context.Context, _ string, raw []byte) error { return l.Send(ctx, raw) }, slog.New(logged))
	if err != nil {
		t.Fatal(err)
	}
	r.Register("1G", s, policy, store.FormatTypeB)
	return r, l, logged, at
}

// outage sends the messages on a link that is down, and makes the passes
// of seconds 2, 6, 14, 30 and 62. The link has then refused 6 sends. The
// backoffs were 2, 4, 8, 16 and 32 seconds, the sixth is 64 seconds, and
// the next send is at second 126.
func outage(t *testing.T, r *Router, l *link, at func(time.Duration), msgs ...[2]string) {
	t.Helper()
	l.answer(down)
	for _, m := range msgs {
		if err := send(r, m[0], m[1]); !Queued(err) {
			t.Fatalf("%s: %v, want a message that waits", m[1], err)
		}
	}
	for _, s := range []int{2, 6, 14, 30, 62} {
		at(time.Duration(s) * time.Second)
		r.drain(context.Background())
	}
	if l.count() != 6 || r.QueueDepth() != len(msgs) {
		t.Fatalf("after 62 seconds of a link that is down it had %d sends and %d messages wait, want 6 and %d", l.count(), r.QueueDepth(), len(msgs))
	}
}

// metric is the value of 1 line of the metrics of the process, and 0 when
// the line is not there.
func metric(line string) float64 {
	for _, l := range strings.Split(metrics.Default.String(), "\n") {
		if rest, ok := strings.CutPrefix(l, line+" "); ok {
			v, _ := strconv.ParseFloat(rest, 64)
			return v
		}
	}
	return 0
}

const (
	flushes   = `jetway_egress_flushes_total{peer="1G"}`
	refusals  = `jetway_egress_refused_total{peer="1G"}`
	abandoned = `jetway_egress_abandoned_total{peer="1G"}`
	waitGauge = `jetway_egress_retry_queue`
)

// rest empties the signal of the loop. The test then sees the next one.
func rest(r *Router) {
	select {
	case <-r.wake:
	default:
	}
}

// A partner's link drops at second 0 with 3 messages of 2 bands for it:
// "k1" and "k2" (normal) and "u1" (urgent). The link refuses the sends of
// seconds 0, 2, 6, 14, 30 and 62, and the next send is at second 126. The
// partner dials again at second 85. A pass with no word of the link sends
// nothing: the backoff holds. When the router is told that the link is
// up, the 3 go in the pass of that second, the urgent one first: 41
// seconds before second 126. A send that fails at second 90 is then tried
// again at second 92, after the first backoff of 2 seconds, and not after
// the seventh of 128.
func TestALinkThatIsUpAgainHasItsBacklogAtOnce(t *testing.T) {
	r, l, _, at := accepted(t, config.Retry{})
	outage(t, r, l, at, [2]string{"QK", "k1"}, [2]string{"QU", "u1"}, [2]string{"QK", "k2"})
	before := metric(flushes)

	l.answer(nil)
	at(85 * time.Second)
	r.drain(context.Background())
	if got := l.count(); got != 6 {
		t.Fatalf("a pass at second 85 with no word of the link made %d sends, want none", got-6)
	}
	rest(r)
	r.LinkUp("1G")
	if len(r.wake) != 1 {
		t.Errorf("the loop is not woken when the link is up: the backlog waits for the next tick")
	}
	r.drain(context.Background())
	if got := l.texts(); got != "u1 k1 k2" {
		t.Fatalf("at second 85, with the link up, %q went through, want %q", got, "u1 k1 k2")
	}
	if l.count() != 9 || r.QueueDepth() != 0 {
		t.Errorf("the link had %d sends and %d messages wait, want 9 and none", l.count(), r.QueueDepth())
	}
	if got := metric(flushes) - before; got != 1 {
		t.Errorf("the count of the backlogs that a link sent when it came up went up by %v, want 1", got)
	}

	l.answer(down)
	at(90 * time.Second)
	if err := send(r, "QK", "k3"); !Queued(err) {
		t.Fatalf("k3: %v, want a message that waits", err)
	}
	l.answer(nil)
	at(91900 * ms)
	r.drain(context.Background())
	if got := l.count(); got != 10 {
		t.Fatalf("the link had %d sends before second 92, want 10", got)
	}
	at(92 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "u1 k1 k2 k3" {
		t.Errorf("%q went through at second 92, want %q", got, "u1 k1 k2 k3")
	}
}

// The measure of a day of 8 carriers, at a small scale. The backlog takes
// 20 messages. The link drops with 5 messages for the partner and is up
// again at second 85. 1 message comes in that second, before the pass: it
// goes behind the 5 and is sent after them. Then 1 message comes each
// second from second 86 to second 125: 40 messages. Each is sent when it
// comes, no message waits after a pass, and none is given up.
//
// Before v0.1.148 the backlog held to second 126: the 6 and the next 14
// messages filled it to 20 at second 99, the 26 messages of seconds 100 to
// 125 were refused, and no message went through.
func TestMessagesThatComeAfterALinkIsUpAreSentAndNotGivenUp(t *testing.T) {
	r, l, logged, at := accepted(t, config.Retry{MaxQueue: 20})
	outage(t, r, l, at, [2]string{"QU", "u1"}, [2]string{"QK", "k1"}, [2]string{"QK", "k2"}, [2]string{"QK", "k3"}, [2]string{"QK", "k4"})
	refusedBefore, abandonedBefore := metric(refusals), metric(abandoned)

	l.answer(nil)
	at(85 * time.Second)
	r.LinkUp("1G")
	want := "egress: the message waits behind 5 others for the link to 1G"
	if err := send(r, "QK", "n85"); !Queued(err) || err.Error() != want {
		t.Errorf("n85: %v, want %q: the link said nothing since it came up", err, want)
	}
	r.drain(context.Background())
	if got := l.texts(); got != "u1 k1 k2 k3 k4 n85" {
		t.Errorf("at second 85 %q went through, want %q", got, "u1 k1 k2 k3 k4 n85")
	}

	sent, behind, full, deepest := 0, 0, 0, 0
	texts := []string{"u1", "k1", "k2", "k3", "k4", "n85"}
	for s := 86; s <= 125; s++ {
		at(time.Duration(s) * time.Second)
		text := fmt.Sprintf("n%d", s)
		texts = append(texts, text)
		switch err := send(r, "QK", text); {
		case err == nil:
			sent++
		case errors.Is(err, ErrQueueFull):
			full++
		case Queued(err):
			behind++
		}
		r.drain(context.Background())
		deepest = max(deepest, r.QueueDepth())
	}
	if sent != 40 || behind != 0 || full != 0 {
		t.Errorf("of the 40 messages of seconds 86 to 125, %d were sent when they came, %d went behind a backlog and %d were refused by a full backlog, want 40, 0 and 0", sent, behind, full)
	}
	if deepest != 0 {
		t.Errorf("as many as %d messages waited after a pass, want none", deepest)
	}
	if got := l.texts(); got != strings.Join(texts, " ") {
		t.Errorf("%d messages went through as %q, want the 46 in the order in which they came", len(l.raws()), got)
	}
	if got := metric(refusals) - refusedBefore; got != 0 {
		t.Errorf("jetway_egress_refused_total went up by %v, want 0", got)
	}
	if got := metric(abandoned) - abandonedBefore; got != 0 {
		t.Errorf("jetway_egress_abandoned_total went up by %v, want 0", got)
	}
	if got := metric(waitGauge); got != 0 {
		t.Errorf("jetway_egress_retry_queue is %v, want 0", got)
	}
	if got := logged.messagesOf(giveUpLine); got != 0 {
		t.Errorf("%d messages were given up, want none", got)
	}
}

// A link that comes up and is down again before the first send. The
// backlog has 3 messages, and the next send was at second 126. At second
// 85 the router is told that the link is up: it makes 1 send, which fails.
// The backlog is whole, and the backoff is that of a link that is down,
// from its first step: the next sends are at second 87 and at second 91,
// and not at second 213, which is 128 seconds after the seventh failure.
// At second 91 the link takes the 3.
func TestALinkThatIsUpAndFailsAtTheFirstSendKeepsItsBacklog(t *testing.T) {
	r, l, logged, at := accepted(t, config.Retry{})
	outage(t, r, l, at, [2]string{"QK", "k1"}, [2]string{"QU", "u1"}, [2]string{"QK", "k2"})

	at(85 * time.Second)
	r.LinkUp("1G")
	r.drain(context.Background())
	if l.count() != 7 || r.QueueDepth() != 3 || l.texts() != "" {
		t.Fatalf("at second 85 the link had %d sends, %d messages wait and %q went through, want 7, 3 and nothing", l.count(), r.QueueDepth(), l.texts())
	}
	for _, c := range []struct {
		at    time.Duration
		sends int
	}{{86900 * ms, 7}, {87 * time.Second, 8}, {90900 * ms, 8}} {
		at(c.at)
		r.drain(context.Background())
		if got := l.count(); got != c.sends {
			t.Fatalf("at %v the link had %d sends, want %d", c.at, got, c.sends)
		}
	}
	l.answer(nil)
	at(91 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "u1 k1 k2" {
		t.Errorf("%q went through at second 91, want %q", got, "u1 k1 k2")
	}
	if got := logged.messagesOf(giveUpLine); got != 0 {
		t.Errorf("%d messages were given up, want none", got)
	}
}

// A peer that the router reaches with a send of its own has no link that
// another part of the node sees come up. A word that its link is up
// changes nothing, and a word of a link with no name changes nothing: the
// send of second 126 is the first that the partner takes.
func TestAPeerThatTheRouterDialsKeepsItsBackoff(t *testing.T) {
	r, l, _, at := clocked(t, config.Retry{})
	outage(t, r, l, at, [2]string{"QK", "k1"}, [2]string{"QU", "u1"}, [2]string{"QK", "k2"})
	before := metric(flushes)

	l.answer(nil)
	for _, c := range []time.Duration{85 * time.Second, 125900 * ms} {
		at(c)
		r.LinkUp("1G")
		r.LinkUp("")
		r.drain(context.Background())
		if got := l.count(); got != 6 {
			t.Fatalf("at %v the router made %d sends to a peer that it dials, want none before second 126", c, got-6)
		}
	}
	if got := metric(flushes) - before; got != 0 {
		t.Errorf("the count of the backlogs that a link sent went up by %v, want 0", got)
	}
	at(126 * time.Second)
	r.drain(context.Background())
	if got := l.texts(); got != "u1 k1 k2" {
		t.Errorf("%q went through at second 126, want %q", got, "u1 k1 k2")
	}
}

// A peer that is reached through another peer has its messages on the
// link of that peer. "YY" is reached through "1G", and "ZZ" through "YY".
// "DD" is a peer that the router dials. Each has 1 message that its link
// refused at seconds 0 and 2: the next sends are at second 6. At second 3
// a word that the link of "YY" is up changes nothing, because "YY" has no
// link of its own. A word that the link of "1G" is up sends the messages
// of "1G", "YY" and "ZZ" in that second. The message of "DD" goes at
// second 6.
func TestAPeerThatIsReachedThroughALinkGoesOutWithIt(t *testing.T) {
	r, l, logged, at := accepted(t, config.Retry{})
	policy := config.Retry{Initial: 2 * time.Second}
	for _, p := range [][2]string{{"YY", "1G"}, {"ZZ", "YY"}} {
		s, err := BuildWith(config.Peer{Name: p[0], Egress: config.Egress{Type: "via", Via: p[1]}}, nil, r, slog.New(logged))
		if err != nil {
			t.Fatal(err)
		}
		r.Register(p[0], s, policy, store.FormatTypeB)
	}
	dialled := &link{}
	r.Register("DD", dialled, policy, store.FormatTypeB)
	l.answer(down)
	dialled.answer(down)
	for _, m := range [][2]string{{"1G", "m1"}, {"YY", "m2"}, {"ZZ", "m3"}, {"DD", "m4"}} {
		if err := r.Send(context.Background(), m[0], typeB("QK", m[1])); !Queued(err) {
			t.Fatalf("%s: %v, want a message that waits", m[1], err)
		}
	}
	at(2 * time.Second)
	r.drain(context.Background())
	if l.count() != 6 || dialled.count() != 2 {
		t.Fatalf("at second 2 the link had %d sends and the dialled peer %d, want 6 and 2", l.count(), dialled.count())
	}

	l.answer(nil)
	dialled.answer(nil)
	at(3 * time.Second)
	r.LinkUp("YY")
	r.drain(context.Background())
	if l.count() != 6 || dialled.count() != 2 {
		t.Fatalf("a word of the link of a peer that has none made %d sends, want none", l.count()+dialled.count()-8)
	}
	r.LinkUp("1G")
	r.drain(context.Background())
	if got := l.texts(); got != "m1 m2 m3" {
		t.Errorf("at second 3 %q went on the link, want %q", got, "m1 m2 m3")
	}
	if dialled.count() != 2 || r.QueueDepth() != 1 {
		t.Errorf("the dialled peer had %d sends and %d messages wait, want 2 and 1", dialled.count(), r.QueueDepth())
	}
	at(6 * time.Second)
	r.drain(context.Background())
	if got := dialled.texts(); got != "m4" {
		t.Errorf("%q went to the dialled peer at second 6, want %q", got, "m4")
	}
}

// A link that comes up with nothing that waits for it changes nothing: no
// backlog is counted, the loop is not woken, and the next message is sent
// when it comes. A message that the peer itself refused waits for its own
// time, and not for the link: the link that is up does not send it.
func TestALinkThatIsUpWithNoBacklogChangesNothing(t *testing.T) {
	r, l, logged, at := accepted(t, config.Retry{})
	before := metric(flushes)
	r.LinkUp("1G")
	if len(r.wake) != 0 {
		t.Errorf("the loop is woken for a link with no backlog")
	}
	if err := send(r, "QK", "a"); err != nil {
		t.Fatalf("a: %v, want a send", err)
	}

	l.answer(func(raw string) error {
		if strings.Contains(raw, "bad") {
			return fmt.Errorf("%w: 400", ErrRejected)
		}
		return nil
	})
	if err := send(r, "QK", "bad"); !Queued(err) {
		t.Fatalf("bad: %v, want a message that waits", err)
	}
	rest(r)
	at(time.Second)
	r.LinkUp("1G")
	r.drain(context.Background())
	if l.count() != 2 || len(r.wake) != 0 {
		t.Errorf("the link had %d sends and the loop has %d signals, want 2 and 0: a message that the peer refused waits 2 seconds", l.count(), len(r.wake))
	}
	if got := metric(flushes) - before; got != 0 {
		t.Errorf("the count of the backlogs that a link sent went up by %v, want 0", got)
	}
	if got := logged.of("INFO a link is up: its backlog goes out"); got != 0 {
		t.Errorf("the log has %d lines for a backlog that went out, want none", got)
	}
}
