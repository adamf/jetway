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
	"github.com/adamf/jetway/pkg/typeb"
)

// Router picks the sender for a peer and retries what does not go through.
//
// Retrying is durable in the sense that matters: every outbound message is
// already in the message log before a send is attempted, so a restart recovers
// the backlog by scanning for undeliverable messages rather than by trusting an
// in-memory queue to have survived.
type Router struct {
	store store.Store
	log   *slog.Logger

	mu      sync.RWMutex
	senders map[string]Sender
	policy  map[string]config.Retry
	formats map[string]store.Format

	// queue holds attempts waiting for their backoff to elapse.
	qmu   sync.Mutex
	queue []*attempt
	wake  chan struct{}
	// soonest is the earliest time at which an attempt of the queue is due.
	// A pass that comes before it has nothing to do, and does not read the
	// queue.
	soonest time.Time
	// reads counts the passes that read the queue.
	reads int
	// seq numbers each message in the order in which it first waited.
	seq uint64
	// gates has the peers whose link refused a message: see gate.
	gates map[string]gate

	// now is the clock. A test sets it.
	now func() time.Time
}

// gate is a link that refused a message, and the time before which the
// queue does not try it again.
//
// A link that is down or congested refuses each message, not one. Until
// v0.1.139 a pass of the redelivery tried each message that was due, so a
// peer that stopped reading for a minute had each message of its backlog
// sent at it again and again, with one line of the log for each. A switch
// that relayed a schedule of 105,000 flights to 5 distribution systems
// made 125,000 such attempts a minute, and the work of the attempts kept
// the peers from reading.
//
// Now the first failure closes the gate of the peer for the first backoff
// of its policy. A message that comes due while the gate is closed is not
// sent: the attempt counts as failed, with the error of the link, and the
// message waits for its next backoff or is given up, as it would be after
// a send that failed. The first message that is due after the gate's time
// is sent. If the link takes it, the gate opens.
type gate struct {
	until time.Time
	err   error
}

// ErrRejected marks a failure that is of the message and not of the link:
// the peer answered, and refused this message. A sender wraps it. Such a
// failure does not close the gate of the peer, and the messages behind it
// are sent.
var ErrRejected = errors.New("egress: the peer refused the message")

type attempt struct {
	messageID string
	peer      string
	format    store.Format
	// seq is the place of the message among those that waited: within a
	// service band, a pass sends the messages in this order.
	seq uint64
	// class is the service band from the Type B priority line. A link that has
	// been down comes back with a backlog, and the order that backlog goes out
	// in is the whole point of the priority code.
	class PriorityClass
	raw   []byte
	tries int
	next  time.Time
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

// classOf reads the service band for an outbound message. Only Type B carries
// a priority code; everything else is normal.
func classOf(format store.Format, raw []byte) PriorityClass {
	if format != store.FormatTypeB {
		return typeb.PriorityNormal
	}
	return typeb.ClassOf(typeb.PriorityOf(raw))
}

// NewRouter builds an empty router.
func NewRouter(st store.Store, log *slog.Logger) *Router {
	return &Router{
		store: st, log: log,
		senders: map[string]Sender{},
		policy:  map[string]config.Retry{},
		formats: map[string]store.Format{},
		wake:    make(chan struct{}, 1),
		gates:   map[string]gate{},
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

// redeliveryBytes returns what should go on the wire for a retry.
//
// Every attempt after the first is a retransmission, and the receiver is
// entitled to be told so rather than left to infer it from content. Marking is
// a textual edit to the envelope; the captured bytes in the log are not
// touched, so the audit trail still shows what was originally built.
func redeliveryBytes(a *attempt) ([]byte, bool) {
	if a.format != store.FormatTypeB {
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
// that retries can update its status.
func (r *Router) SendMessage(ctx context.Context, messageID, peer string, raw []byte) error {
	s, ok := r.Sender(peer)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNoRoute, peer)
	}
	err := s.Send(ctx, raw)
	recordAttempt(peer, err)
	if err == nil {
		r.open(peer)
		return nil
	}
	r.shut(peer, err)
	format := r.format(peer)
	r.enqueue(&attempt{
		messageID: messageID, peer: peer, format: format,
		class: classOf(format, raw), raw: raw, tries: 1,
		next: r.now().Add(r.backoff(peer, 1)),
	})
	return err
}

// shut closes the gate of a peer whose link failed a send, for the first
// backoff of the peer's policy. A failure that is of the message alone
// (ErrRejected) closes nothing.
func (r *Router) shut(peer string, err error) {
	if errors.Is(err, ErrRejected) {
		return
	}
	until := r.now().Add(r.backoff(peer, 1))
	r.qmu.Lock()
	r.gates[peer] = gate{until: until, err: err}
	r.qmu.Unlock()
}

// open takes the gate of a peer away: its link carried a message.
func (r *Router) open(peer string) {
	r.qmu.Lock()
	delete(r.gates, peer)
	r.qmu.Unlock()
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

func (r *Router) enqueue(a *attempt) {
	r.qmu.Lock()
	if a.seq == 0 {
		r.seq++
		a.seq = r.seq
	}
	if len(r.queue) == 0 || a.next.Before(r.soonest) {
		r.soonest = a.next
	}
	r.queue = append(r.queue, a)
	depth := len(r.queue)
	r.qmu.Unlock()
	metrics.Gauge("jetway_egress_retry_queue", "messages awaiting redelivery", nil, float64(depth))
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// QueueDepth reports how many messages are waiting for redelivery. A depth that
// stops falling means a partner is unreachable, and is the number to alert on.
func (r *Router) QueueDepth() int {
	r.qmu.Lock()
	defer r.qmu.Unlock()
	return len(r.queue)
}

// Run drives redelivery until ctx is cancelled.
func (r *Router) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.wake:
		}
		r.drain(ctx)
	}
}

func (r *Router) drain(ctx context.Context) {
	now := r.now()
	r.qmu.Lock()
	if len(r.queue) == 0 || now.Before(r.soonest) {
		// Nothing is due. Each message that fails wakes the loop, and
		// until v0.1.139 each wake read the whole queue.
		r.qmu.Unlock()
		return
	}
	r.reads++
	var due, keep []*attempt
	var soonest time.Time
	for _, a := range r.queue {
		if a.next.After(now) {
			keep = append(keep, a)
			if soonest.IsZero() || a.next.Before(soonest) {
				soonest = a.next
			}
			continue
		}
		due = append(due, a)
	}
	r.queue, r.soonest = keep, soonest
	r.qmu.Unlock()

	// Urgent before normal before deferred, and within a band in the order
	// in which the messages first waited, so that messages a partner sent
	// in order do not come back out of it.
	sort.SliceStable(due, func(i, j int) bool {
		if due[i].class != due[j].class {
			return due[i].class < due[j].class
		}
		return due[i].seq < due[j].seq
	})

	// behind counts, for each peer, the messages that were due and were
	// not sent because the link had refused a message.
	behind := map[string]int{}
	for _, a := range due {
		if ctx.Err() != nil {
			return
		}
		if g, shut := r.shutAt(a.peer, now); shut {
			// The link refused a message less than a backoff ago. This
			// attempt fails with that error, and the link is not touched.
			behind[a.peer]++
			r.again(ctx, a, g.err, false)
			continue
		}
		s, ok := r.Sender(a.peer)
		if !ok {
			r.fail(ctx, a, ErrNoRoute)
			continue
		}
		raw, marked := redeliveryBytes(a)
		err := s.Send(ctx, raw)
		recordAttempt(a.peer, err)
		if err == nil {
			r.open(a.peer)
			r.log.Info("redelivered", "peer", a.peer, "message", a.messageID,
				"attempt", a.tries+1, "marked_pdm", marked)
			r.mark(ctx, a.messageID, store.StatusSent, "", marked)
			continue
		}
		r.shut(a.peer, err)
		r.again(ctx, a, err, true)
	}
	for peer, n := range behind {
		r.log.Warn("messages wait for a link that refused a message", "peer", peer, "messages", n)
	}
	metrics.Gauge("jetway_egress_retry_queue", "messages awaiting redelivery", nil, float64(r.QueueDepth()))
}

// shutAt reports whether the gate of a peer is closed at a time, and the
// gate. The time is that of the start of a pass, so a gate that a pass
// closes stays closed for the rest of that pass.
func (r *Router) shutAt(peer string, at time.Time) (gate, bool) {
	r.qmu.Lock()
	g, ok := r.gates[peer]
	r.qmu.Unlock()
	return g, ok && at.Before(g.until)
}

// again counts an attempt that failed, and queues the message for its
// next backoff or gives it up. said is false for an attempt that was not
// sent because the gate of the peer was closed: one line of the log at the
// end of the pass has the count of those.
func (r *Router) again(ctx context.Context, a *attempt, err error, said bool) {
	a.tries++
	if a.tries >= r.maxAttempts(a.peer) {
		r.fail(ctx, a, err)
		return
	}
	a.next = r.now().Add(r.backoff(a.peer, a.tries))
	if said {
		r.log.Warn("redelivery failed, will retry",
			"peer", a.peer, "message", a.messageID, "attempt", a.tries,
			"next_in", a.next.Sub(r.now()).Round(time.Second), "err", err)
	}
	r.enqueue(a)
}

// fail gives up on a message. It stays in the log as undeliverable so an
// operator can see it and replay it deliberately; it is never silently dropped.
func (r *Router) fail(ctx context.Context, a *attempt, err error) {
	r.log.Error("giving up on delivery after the configured attempts",
		"peer", a.peer, "message", a.messageID, "attempts", a.tries, "err", err)
	metrics.Counter("jetway_egress_abandoned_total", "messages no longer being retried",
		metrics.Labels{"peer": a.peer})
	r.mark(ctx, a.messageID, store.StatusUndeliverable, err.Error(), false)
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

// Recover re-queues messages left undeliverable by a previous run.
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
	for _, m := range msgs {
		if m.Direction != store.Outbound {
			continue
		}
		if _, ok := r.Sender(m.Peer); !ok {
			continue
		}
		r.enqueue(&attempt{
			messageID: m.ID, peer: m.Peer, format: m.Format,
			class: classOf(m.Format, m.Raw), raw: m.Raw,
			tries: 0, next: r.now(),
		})
		n++
	}
	if n > 0 {
		r.log.Info("recovered undelivered messages from the log", "count", n)
	}
	return n, nil
}
