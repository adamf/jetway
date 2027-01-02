package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
	"github.com/adamf/jetway/pkg/typeb"
)

// Router picks the sender for a peer, and keeps what a link does not take
// in a backlog for that peer.
//
// The backlog is durable in the sense that matters: every outbound message
// is already in the message log before a send is attempted, so a restart
// recovers the backlog by scanning for undeliverable messages rather than
// by trusting an in-memory queue to have survived.
//
// The backlog of a peer is 1 queue: the service bands in their order, and
// within a band the messages in the order in which they came. While a peer
// has a backlog, each new message for it goes behind the backlog and is
// not sent ahead of it. A pass sends from the front for as long as the
// link takes messages, and stops at the first that the link refuses. So a
// link is fed as fast as its peer reads, a message that a partner sent
// first goes first, and a link that refuses a message has 1 send in each
// pause and not 1 for each message that waits.
//
// What it was before. Until v0.1.138 each message that a link refused had
// its own timer, and a pass sent each message that was due: a peer that
// fell behind had each message of its backlog sent at it again and again,
// with a line of the log for each, and a new message went ahead of the old
// ones when the link had room. v0.1.139 stopped those sends with a gate
// for each peer, and counted the attempt of a message that came due while
// the gate was closed. A send outside the queue that failed closed the
// gate again, so on a link that stayed congested the queue was never
// sent, and each message of it was given up after its attempts: a switch
// that relayed a schedule of 103,688 flights to 5 distribution systems
// gave up 105,496 messages in 7 minutes. Do not run v0.1.139 on a switch.
type Router struct {
	store store.Store
	log   *slog.Logger

	mu      sync.RWMutex
	senders map[string]Sender
	policy  map[string]config.Retry
	formats map[string]store.Format

	// qmu guards the backlogs. It is taken before mu where both are held.
	qmu   sync.Mutex
	peers map[string]*backlog
	// depth is the messages of all the backlogs.
	depth int
	// seq numbers each message in the order in which it came to a backlog.
	seq  uint64
	wake chan struct{}

	// now is the clock. A test sets it.
	now func() time.Time
}

// backlog is the messages that wait for 1 peer.
type backlog struct {
	// bands has the messages that wait for the link, by service band,
	// each band in the order in which the messages came.
	bands [3][]*attempt
	// aside has the messages that the peer itself refused (ErrRejected).
	// Each is sent again at its own time, and does not hold the others.
	aside []*attempt
	// retryAt is when the link is tried again, fails the sends that a
	// link that is down failed one after another, and err what the link
	// last said.
	retryAt time.Time
	fails   int
	err     error
	// said is when the log last had a line for the messages that wait,
	// and refused the messages that the backlog did not take since that
	// line, because it was full.
	said    time.Time
	refused int
}

// waiting is the messages that wait for the link.
func (b *backlog) waiting() int {
	return len(b.bands[0]) + len(b.bands[1]) + len(b.bands[2])
}

// front is the message that the link has next: the first of the most
// urgent band that has one.
func (b *backlog) front() *attempt {
	for i := range b.bands {
		if len(b.bands[i]) > 0 {
			return b.bands[i][0]
		}
	}
	return nil
}

// take removes a message from its band.
func (b *backlog) take(a *attempt) bool {
	band := b.bands[bandOf(a.class)]
	for i, x := range band {
		if x == a {
			b.bands[bandOf(a.class)] = append(band[:i:i], band[i+1:]...)
			return true
		}
	}
	return false
}

// expired removes each message that has waited its whole time and is not
// in a send. A band is in the order of arrival, and the time that a
// message waits is the same for each message of a peer, so the messages
// that have waited longest are at the front.
func (b *backlog) expired(now time.Time) []*attempt {
	var out []*attempt
	for i := range b.bands {
		n := 0
		for n < len(b.bands[i]) && !b.bands[i][n].deadline.After(now) && !b.bands[i][n].sending {
			n++
		}
		if n > 0 {
			out = append(out, b.bands[i][:n]...)
			b.bands[i] = b.bands[i][n:]
		}
	}
	return out
}

type attempt struct {
	messageID string
	peer      string
	format    store.Format
	// class is the service band from the Type B priority line. A link that has
	// been down comes back with a backlog, and the order that backlog goes out
	// in is the whole point of the priority code.
	class PriorityClass
	raw   []byte
	// seq is the place of the message among those that came to a backlog.
	seq uint64
	// tries is the sends of this message that the peer itself refused
	// (ErrRejected). Such a message is given up after the attempts of the
	// policy. A message that waits for a link has no count of attempts:
	// it is given up when it has waited its whole time (deadline).
	tries int
	// offered is set when the message was given to the sender and not
	// taken. Such a message goes out again with the mark of a possible
	// duplicate. A message that waited behind others and was never given
	// to the sender goes out without it.
	offered bool
	// sending is set while a pass has the message at the sender.
	sending bool
	// next is when a message that the peer refused is sent again.
	next time.Time
	// deadline is when the message has waited its whole time. It is given
	// up when the link refuses a message at that time or later.
	deadline time.Time
}

// PriorityClass is re-exported so callers need not import pkg/typeb to talk
// about service bands.
type PriorityClass = typeb.PriorityClass

// Service bands, re-exported alongside the type.
const (
	PriorityUrgent   = typeb.PriorityUrgent
	PriorityNormal   = typeb.PriorityNormal
	PriorityDeferred = typeb.PriorityDeferred
)

// bandOf is the place of a service band in a backlog: 0 is sent first. A
// band that this package does not know is normal.
func bandOf(c PriorityClass) int {
	if c < PriorityUrgent || c > PriorityDeferred {
		return int(PriorityNormal)
	}
	return int(c)
}

// classOf reads the service band for an outbound message. Only Type B carries
// a priority code; everything else is normal.
func classOf(format store.Format, raw []byte) PriorityClass {
	if format != store.FormatTypeB {
		return typeb.PriorityNormal
	}
	return typeb.ClassOf(typeb.PriorityOf(raw))
}

// The pace of a backlog.
const (
	// tick is how often the loop looks at the backlogs while one has a
	// message.
	tick = 50 * time.Millisecond
	// congestionPause is how long a link that said that it is congested
	// is left alone. The peer reads, and its queue has room again soon.
	// A policy with a shorter first backoff has that backoff.
	congestionPause = 100 * time.Millisecond
	// passMessages is the most messages that 1 pass sends to 1 peer
	// before the other peers have their turn.
	passMessages = 512
	// sayEvery is the least time between 2 lines of the log for the
	// messages that wait for 1 peer.
	sayEvery = 10 * time.Second
	// defaultMaxQueue is the messages that wait for a peer whose policy
	// has no max_queue.
	defaultMaxQueue = 10000
)

// ErrRejected marks a failure that is of the message and not of the link:
// the peer answered, and refused this message. A sender wraps it. Such a
// message is put aside and sent again at its own time, and the messages
// behind it are sent.
var ErrRejected = errors.New("egress: the peer refused the message")

// Queued reports whether the error of a send says that the router has
// the message and sends it later: the link did not take it, or the peer
// has a backlog and the message is behind it. The message is not lost and
// the caller does not send it again. errors.Is finds the error of the link
// in such an error.
func Queued(err error) bool {
	var q interface{ Queued() bool }
	return errors.As(err, &q) && q.Queued()
}

// queued is the error of a send for a message that is in a backlog.
type queued struct {
	// behind is the messages that were in the backlog before it.
	behind int
	peer   string
	// cause is what the link last said. A backlog that the log gave back
	// after a restart has none until its first send.
	cause error
}

func (q *queued) Error() string {
	s := "egress: the message waits for the link to " + q.peer
	if q.behind > 0 {
		s = fmt.Sprintf("egress: the message waits behind %d others for the link to %s", q.behind, q.peer)
	}
	if q.cause != nil {
		s += ": " + q.cause.Error()
	}
	return s
}

func (q *queued) Unwrap() error { return q.cause }
func (q *queued) Queued() bool  { return true }

// ErrQueueFull is what a send returns for a message that the backlog of
// its peer did not take: the backlog has the most messages that the
// policy allows (max_queue), and none of them is less urgent than this
// one. The message is in the log as undeliverable and is not sent again.
var ErrQueueFull = errors.New("egress: the backlog of the peer is full")

// NewRouter builds an empty router.
func NewRouter(st store.Store, log *slog.Logger) *Router {
	return &Router{
		store: st, log: log,
		senders: map[string]Sender{},
		policy:  map[string]config.Retry{},
		formats: map[string]store.Format{},
		peers:   map[string]*backlog{},
		wake:    make(chan struct{}, 1),
		now:     time.Now,
	}
}

// Register adds a peer's sender, retry policy and wire format.
//
// The format is here because a redelivery has to be marked according to the
// format's own duplicate convention, and only the format says which one
// applies: Type B carries PDM in the envelope, while EDIFACT relies on the
// interchange control reference the receiver already holds.
func (r *Router) Register(peer string, s Sender, policy config.Retry, format store.Format) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.senders[peer] = s
	r.policy[peer] = policy
	r.formats[peer] = format
}

// format returns the registered wire format for a peer.
func (r *Router) format(peer string) store.Format {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.formats[peer]
	if !ok {
		return store.FormatUnknown
	}
	return f
}

// redeliveryBytes returns what should go on the wire for a message of a
// backlog.
//
// A message that was given to the sender before is a retransmission, and
// the receiver is entitled to be told so rather than left to infer it from
// content. Marking is a textual edit to the envelope; the captured bytes in
// the log are not touched, so the audit trail still shows what was
// originally built. A message that only waited behind others goes out for
// the first time, with no mark.
func redeliveryBytes(a *attempt) ([]byte, bool) {
	if !a.offered || a.format != store.FormatTypeB {
		return a.raw, false
	}
	return typeb.MarkPossibleDuplicate(a.raw)
}

// Sender returns the sender for a peer.
func (r *Router) Sender(peer string) (Sender, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.senders[peer]
	return s, ok
}

// Peers lists peers with a configured egress.
func (r *Router) Peers() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.senders))
	for p := range r.senders {
		out = append(out, p)
	}
	return out
}

// ErrNoRoute means nothing is configured to reach a peer.
var ErrNoRoute = errors.New("egress: no route to peer")

// Send attempts delivery once. On failure the message is queued for retry and
// the error is returned, so the caller can record it, but the message is not
// abandoned.
func (r *Router) Send(ctx context.Context, peer string, raw []byte) error {
	return r.SendMessage(ctx, "", peer, raw)
}

// SendMessage delivers raw bytes, tracking them against a stored message id so
// that the backlog can write the outcome to the log.
//
// A peer with no backlog has the message sent at once. A message that the
// link does not take begins the backlog. A peer with a backlog has the
// message put behind the backlog with no send. In both cases the error
// says so (Queued), with the error of the link in it, and the message is
// not abandoned: the loop sends it. ErrQueueFull says that the backlog did
// not take the message.
func (r *Router) SendMessage(ctx context.Context, messageID, peer string, raw []byte) error {
	s, ok := r.Sender(peer)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoRoute, peer)
	}
	format := r.format(peer)
	a := &attempt{messageID: messageID, peer: peer, format: format, class: classOf(format, raw), raw: raw}

	r.qmu.Lock()
	if b := r.peers[peer]; b != nil && b.waiting() > 0 {
		// The peer has messages that wait for its link. This one goes
		// behind them: sent now, it would go ahead of messages that came
		// before it, and it would take the room that the link has for
		// them.
		behind, cause := b.waiting(), b.err
		out, err := r.admit(b, a, r.now())
		if err != nil {
			b.refused++
		}
		r.qmu.Unlock()
		r.giveUp(ctx, peer, out, ErrQueueFull, "the backlog is full, and a more urgent message came")
		if err != nil {
			// The caller has the error and writes the message down as
			// undeliverable. The line of the log for the peer has the
			// count.
			metrics.Counter("jetway_egress_refused_total", "messages that a full backlog did not take",
				metrics.Labels{"peer": peer})
			return err
		}
		r.gauge()
		return &queued{behind: behind, peer: peer, cause: cause}
	}
	r.qmu.Unlock()

	err := s.Send(ctx, raw)
	recordAttempt(peer, err)
	if err == nil {
		return nil
	}
	a.offered = true
	now := r.now()
	r.qmu.Lock()
	b := r.backlogOf(peer)
	var out []*attempt
	var full error
	if errors.Is(err, ErrRejected) {
		r.seq++
		a.seq, a.tries, a.next = r.seq, 1, now.Add(r.backoff(peer, 1))
		b.aside = append(b.aside, a)
		r.depth++
	} else {
		out, full = r.admit(b, a, now)
		r.linkFailed(b, peer, err, now)
	}
	empty := r.depth == 1
	r.qmu.Unlock()
	r.giveUp(ctx, peer, out, ErrQueueFull, "the backlog is full, and a more urgent message came")
	r.gauge()
	if empty {
		r.wakeUp()
	}
	if full != nil {
		return fmt.Errorf("%w: %w", full, err)
	}
	return &queued{peer: peer, cause: err}
}

// backlogOf is the backlog of a peer. It makes one for a peer that has
// none. The caller holds qmu.
func (r *Router) backlogOf(peer string) *backlog {
	b := r.peers[peer]
	if b == nil {
		b = &backlog{}
		r.peers[peer] = b
	}
	return b
}

// admit puts a message at the end of its band. A backlog that has the
// most messages of its policy takes a message only in place of the newest
// message of a band that is less urgent: that message is returned, and
// the caller gives it up. If no band is less urgent, the message is not
// taken. The caller holds qmu.
func (r *Router) admit(b *backlog, a *attempt, now time.Time) (out []*attempt, err error) {
	if b.waiting() >= r.maxQueue(a.peer) {
		low := -1
		for i := len(b.bands) - 1; i > bandOf(a.class); i-- {
			if n := len(b.bands[i]); n > 0 && !b.bands[i][n-1].sending {
				low = i
				break
			}
		}
		if low < 0 {
			return nil, ErrQueueFull
		}
		n := len(b.bands[low])
		out = append(out, b.bands[low][n-1])
		b.bands[low] = b.bands[low][:n-1]
		r.depth--
	}
	r.seq++
	a.seq, a.deadline = r.seq, now.Add(r.patience(a.peer))
	b.bands[bandOf(a.class)] = append(b.bands[bandOf(a.class)], a)
	r.depth++
	return out, nil
}

// linkFailed writes down that the link of a peer did not take a message,
// and when the link is tried again. A link that is congested is tried
// again after a short pause: its peer reads. A link that is down is tried
// again after the backoff of the policy, which doubles with each send
// that fails. The caller holds qmu.
func (r *Router) linkFailed(b *backlog, peer string, err error, now time.Time) {
	b.err = err
	if errors.Is(err, transport.ErrCongested) {
		b.retryAt = now.Add(r.pause(peer))
		return
	}
	b.fails++
	b.retryAt = now.Add(r.backoff(peer, b.fails))
}

// LinkUp tells the router that the link of a peer is up again. What waits
// for the link goes out in the next pass, which starts at once, in the
// order of the backlog, and the backoff of the link starts again from its
// first step. This holds for the peer of the link and for each peer that
// is reached through it (via). A send that fails after that is a send on a
// link that is down: the backlog stays whole and waits the first backoff.
//
// The node calls it for each link that the router does not open: a link
// that a partner dials (tcp_accept, on a TCP or a MATIP listener) and a
// link that the node holds open (link_dial). The sender of a peer says
// which link has its messages (Linked). A peer that the router reaches
// with a send of its own (tcp_dial, https_post, filedrop) has no such
// link. A call for it changes nothing: a send at the time of the backoff
// is the only way in which the router learns that the partner is there.
//
// What it was before. Until v0.1.148 nothing told the router that a link
// was up. The backlog waited for the time that the last failed send had
// set, which is as much as 5 minutes after an outage of some minutes.
// Each new message went behind the backlog with no send. A busy peer
// filled its backlog in that time, and the backlog gave up its least
// urgent messages with the link up.
func (r *Router) LinkUp(link string) {
	r.mu.RLock()
	peers := r.carried(link)
	r.mu.RUnlock()
	var flushed []string
	messages := 0
	r.qmu.Lock()
	for _, peer := range peers {
		b := r.peers[peer]
		if b == nil || b.waiting() == 0 {
			continue
		}
		b.retryAt, b.fails, b.err = time.Time{}, 0, nil
		flushed = append(flushed, peer)
		messages += b.waiting()
	}
	r.qmu.Unlock()
	if len(flushed) == 0 {
		return
	}
	for _, peer := range flushed {
		metrics.Counter("jetway_egress_flushes_total", "backlogs that went out because the link came up",
			metrics.Labels{"peer": peer})
	}
	r.log.Info("a link is up: its backlog goes out", "link", link, "backlogs", len(flushed), "messages", messages)
	r.wakeUp()
}

// carried is the peers whose messages go on the link of 1 peer: the peer
// itself, when its sender says that it is on a link of its own, and each
// peer that is reached through a peer of the list (via). The caller holds
// mu.
func (r *Router) carried(link string) []string {
	on := func(peer string) string {
		if l, ok := r.senders[peer].(Linked); ok {
			return l.OnLink()
		}
		return ""
	}
	if link == "" || on(link) != link {
		return nil
	}
	in := map[string]bool{link: true}
	out := []string{link}
	for grew := true; grew; {
		grew = false
		for peer := range r.senders {
			if !in[peer] && in[on(peer)] {
				in[peer], grew = true, true
				out = append(out, peer)
			}
		}
	}
	return out
}

func (r *Router) backoff(peer string, tries int) time.Duration {
	r.mu.RLock()
	p := r.policy[peer]
	r.mu.RUnlock()
	if p.Initial <= 0 {
		p.Initial = 2 * time.Second
	}
	if p.Max <= 0 {
		p.Max = 5 * time.Minute
	}
	d := p.Initial
	for i := 1; i < tries; i++ {
		d *= 2
		if d >= p.Max {
			return p.Max
		}
	}
	return d
}

func (r *Router) maxAttempts(peer string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if n := r.policy[peer].MaxAttempts; n > 0 {
		return n
	}
	return 8
}

// maxQueue is the most messages that wait for the link of a peer.
func (r *Router) maxQueue(peer string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if n := r.policy[peer].MaxQueue; n > 0 {
		return n
	}
	return defaultMaxQueue
}

// patience is how long a message waits for a link: the backoffs of the
// attempts of the policy, one after another. With 8 attempts from 2
// seconds it is 254 seconds. It is the time after which each message had
// been given up when each message had its own attempts.
func (r *Router) patience(peer string) time.Duration {
	var d time.Duration
	for i := 1; i < r.maxAttempts(peer); i++ {
		d += r.backoff(peer, i)
	}
	return d
}

// pause is how long a link that said that it is congested is left alone.
func (r *Router) pause(peer string) time.Duration {
	if d := r.backoff(peer, 1); d < congestionPause {
		return d
	}
	return congestionPause
}

func (r *Router) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Router) gauge() {
	metrics.Gauge("jetway_egress_retry_queue", "messages awaiting redelivery", nil, float64(r.QueueDepth()))
}

// QueueDepth reports how many messages are waiting for redelivery. A depth that
// stops falling means a partner is unreachable, and is the number to alert on.
func (r *Router) QueueDepth() int {
	r.qmu.Lock()
	defer r.qmu.Unlock()
	return r.depth
}

// Run drives the backlogs until ctx is cancelled.
func (r *Router) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if r.QueueDepth() == 0 {
			// Nothing waits. The first message of a backlog wakes the
			// loop.
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-r.wake:
			}
		}
		r.drain(ctx)
	}
}

// drain is 1 pass: each peer whose link is due has messages sent from the
// front of its backlog.
func (r *Router) drain(ctx context.Context) {
	// 1 goroutine serves the backlogs of all peers. A send of a pass must
	// not wait for the writer of 1 link: the link refuses the message, and
	// the pass goes on with the next peer.
	ctx = transport.WithNoWait(ctx)
	now := r.now()
	r.qmu.Lock()
	var due []string
	for peer, b := range r.peers {
		if b.waiting() == 0 && len(b.aside) == 0 {
			delete(r.peers, peer)
			continue
		}
		if b.waiting() > 0 && !now.Before(b.retryAt) {
			due = append(due, peer)
			continue
		}
		for _, a := range b.aside {
			if !a.next.After(now) {
				due = append(due, peer)
				break
			}
		}
	}
	r.qmu.Unlock()
	if len(due) == 0 {
		return
	}
	// The peers in 1 order, so that 2 runs of a test are 1 run.
	sort.Strings(due)
	for _, peer := range due {
		if ctx.Err() != nil {
			return
		}
		r.pump(ctx, peer)
	}
	r.gauge()
}

// pump sends the messages of 1 peer: first each message that the peer
// refused and whose time has come, then the backlog from its front, for as
// long as the link takes messages.
func (r *Router) pump(ctx context.Context, peer string) {
	s, ok := r.Sender(peer)
	if !ok {
		r.qmu.Lock()
		var out []*attempt
		if b := r.peers[peer]; b != nil {
			for i := range b.bands {
				out = append(out, b.bands[i]...)
				b.bands[i] = nil
			}
			out = append(out, b.aside...)
			b.aside = nil
			r.depth -= len(out)
		}
		r.qmu.Unlock()
		r.giveUp(ctx, peer, out, ErrNoRoute, "the peer has no route")
		return
	}
	sent := 0
	defer func() {
		if sent > 0 {
			r.log.Info("redelivered", "peer", peer, "messages", sent)
		}
	}()

	// The messages that the peer itself refused, each at its own time.
	for ctx.Err() == nil {
		now := r.now()
		r.qmu.Lock()
		b := r.peers[peer]
		var a *attempt
		if b != nil {
			for i, x := range b.aside {
				if !x.next.After(now) {
					a = x
					b.aside = append(b.aside[:i:i], b.aside[i+1:]...)
					break
				}
			}
		}
		r.qmu.Unlock()
		if a == nil {
			break
		}
		raw, marked := redeliveryBytes(a)
		err := s.Send(ctx, raw)
		recordAttempt(peer, err)
		if err == nil {
			r.qmu.Lock()
			r.depth--
			r.qmu.Unlock()
			r.mark(ctx, a.messageID, store.StatusSent, "", marked)
			sent++
			continue
		}
		now = r.now()
		r.qmu.Lock()
		b = r.backlogOf(peer)
		var out []*attempt
		if errors.Is(err, ErrRejected) {
			a.tries++
			if a.tries >= r.maxAttempts(peer) {
				out = append(out, a)
				r.depth--
			} else {
				a.next = now.Add(r.backoff(peer, a.tries))
				b.aside = append(b.aside, a)
			}
			r.qmu.Unlock()
			r.giveUp(ctx, peer, out, err, "the peer refused it at each attempt")
			continue
		}
		// The link did not take it. It is the oldest message of its band:
		// it waits at the front for the link.
		band := bandOf(a.class)
		b.bands[band] = append([]*attempt{a}, b.bands[band]...)
		r.linkFailed(b, peer, err, now)
		r.qmu.Unlock()
		return
	}

	for sent < passMessages && ctx.Err() == nil {
		now := r.now()
		r.qmu.Lock()
		b := r.peers[peer]
		if b == nil || b.waiting() == 0 || now.Before(b.retryAt) {
			r.qmu.Unlock()
			return
		}
		a := b.front()
		a.sending = true
		r.qmu.Unlock()

		raw, marked := redeliveryBytes(a)
		err := s.Send(ctx, raw)
		recordAttempt(peer, err)

		now = r.now()
		r.qmu.Lock()
		a.sending = false
		if err == nil {
			if b.take(a) {
				r.depth--
			}
			b.fails, b.err = 0, nil
			r.qmu.Unlock()
			r.mark(ctx, a.messageID, store.StatusSent, "", marked)
			sent++
			continue
		}
		a.offered = true
		if errors.Is(err, ErrRejected) {
			// The peer answered: the link works. This message goes
			// aside, and the next one is sent.
			var out []*attempt
			if b.take(a) {
				a.tries++
				if a.tries >= r.maxAttempts(peer) {
					out = append(out, a)
					r.depth--
				} else {
					a.next = now.Add(r.backoff(peer, a.tries))
					b.aside = append(b.aside, a)
				}
			}
			r.qmu.Unlock()
			r.giveUp(ctx, peer, out, err, "the peer refused it at each attempt")
			continue
		}
		r.linkFailed(b, peer, err, now)
		// The link has just refused a message. Each message that has
		// waited its whole time is given up now, and not before a send
		// that could have taken it.
		late := b.expired(now)
		r.depth -= len(late)
		waiting, next, refused := b.waiting(), b.retryAt.Sub(now), b.refused
		say := waiting > 0 && now.Sub(b.said) >= sayEvery
		if say {
			b.said, b.refused = now, 0
		}
		r.qmu.Unlock()
		r.giveUp(ctx, peer, late, err, "it waited its whole time for the link")
		if say {
			r.log.Warn("messages wait for a link", "peer", peer, "messages", waiting,
				"refused", refused, "next_in", next.Round(time.Millisecond), "err", err)
		}
		return
	}
}

// giveUp gives up on messages of 1 peer. They stay in the log as
// undeliverable so an operator can see them and replay them deliberately;
// they are never silently dropped. The log of the process has 1 line for
// the messages of a call, with the id of the first.
func (r *Router) giveUp(ctx context.Context, peer string, out []*attempt, err error, why string) {
	if len(out) == 0 {
		return
	}
	r.log.Error("giving up on delivery", "peer", peer, "messages", len(out),
		"message", out[0].messageID, "why", why, "err", err)
	metrics.Add("jetway_egress_abandoned_total", "messages no longer being retried",
		metrics.Labels{"peer": peer}, uint64(len(out)))
	for _, a := range out {
		r.mark(ctx, a.messageID, store.StatusUndeliverable, err.Error(), false)
	}
}

func (r *Router) mark(ctx context.Context, messageID string, st store.Status, detail string, pdm bool) {
	if messageID == "" || r.store == nil {
		return
	}
	m, err := r.store.GetMessage(ctx, messageID)
	if err != nil {
		return
	}
	m.Status = st
	m.Error = detail
	if pdm {
		m.PossibleDuplicate = true
	}
	if err := r.store.UpdateMessage(ctx, m); err != nil {
		r.log.Error("could not record delivery outcome", "message", messageID, "err", err)
	}
}

// Recover puts the messages that a previous run left undeliverable in the
// backlogs of their peers.
//
// Without this a restart quietly abandons everything that was mid-retry, which
// is exactly the traffic most likely to matter: the confirmations a partner is
// still waiting on.
func (r *Router) Recover(ctx context.Context) (int, error) {
	if r.store == nil {
		return 0, nil
	}
	msgs, err := r.store.ListMessages(ctx, store.MessageFilter{
		Status: store.StatusUndeliverable, Limit: 1000,
	})
	if err != nil {
		return 0, err
	}
	n := 0
	now := r.now()
	for _, m := range msgs {
		if m.Direction != store.Outbound {
			continue
		}
		if _, ok := r.Sender(m.Peer); !ok {
			continue
		}
		// A message of the log was given to the sender in the run before.
		a := &attempt{messageID: m.ID, peer: m.Peer, format: m.Format, class: classOf(m.Format, m.Raw), raw: m.Raw, offered: true}
		r.qmu.Lock()
		out, err := r.admit(r.backlogOf(m.Peer), a, now)
		r.qmu.Unlock()
		r.giveUp(ctx, m.Peer, out, ErrQueueFull, "the backlog is full, and a more urgent message came")
		if err == nil {
			n++
		}
	}
	if n > 0 {
		r.log.Info("recovered undelivered messages from the log", "count", n)
		r.gauge()
		r.wakeUp()
	}
	return n, nil
}
