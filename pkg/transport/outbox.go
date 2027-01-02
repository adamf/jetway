package transport

import (
	"context"
	"errors"

	"github.com/adamf/jetway/pkg/metrics"
	"sync"
	"sync/atomic"
	"time"
)

// ErrCongested is what Send returns when a link's outbound queue has been
// full for the send timeout: the peer is not reading. The message is not
// on the wire; the caller decides whether that is undeliverable or a retry.
var ErrCongested = errors.New("transport: link congested: the peer is not reading")

// ErrLinkClosed is what Send returns once the link's writer has stopped.
var ErrLinkClosed = errors.New("transport: link is closed")

// OutboxDepth is how many frames a link queues before Send waits, and
// SendTimeout how long it waits before giving up with ErrCongested. Both
// are variables so a deployment with fatter bursts or thinner memory can
// move them; the defaults hold a departure bank's name lists for one link.
var (
	OutboxDepth = 512
	SendTimeout = 5 * time.Second
)

// Outbox is the outbound half of a link: a bounded queue drained by one
// writer goroutine, with the write deadline in the writer.
//
// Why it exists. Both ends of a link run their handler inside the read
// loop, and a handler often answers what it read -- a ticket-control reply,
// a relay back to the same link. With writes done inline under a mutex,
// a reader that answers waits for the socket, the socket waits for the
// peer to read, and the peer's reader is waiting for its own answer to
// leave. Two full TCP windows and nobody reading is a deadlock that only
// the write deadline breaks, thirty seconds and one torn-down link later.
// Filling a recorded day to a holiday load found it in the first departure
// bank. With the queue, a reader hands its answer over and reads on; only
// when the queue itself has been full for the timeout does a sender learn
// that the peer has stopped, and it learns it as an error rather than a
// stall.
type Outbox struct {
	// Peer labels the link's metrics: queue depth and congestion per peer.
	// NewOutboxFor sets it. LinkPressure names an outbox by the label that
	// it was made with: a write to Peer after that changes the label of
	// the metrics and not the name that LinkPressure gives.
	Peer string
	// NoWait makes a full queue an immediate ErrCongested rather than a
	// wait. A node that relays -- a switch -- sets it on every link: its
	// readers answer what they read by sending on other links, and two
	// switches joined by a trunk each waiting on the other's full queue is
	// the deadlock the queue exists to prevent, one level up. A relay's
	// congestion belongs to the store-and-forward router, which retries,
	// not to the reader, which must keep reading.
	NoWait bool

	// label is Peer as it was when the outbox was made. LinkPressure
	// reads it and not Peer: an owner can write Peer after the outbox is
	// in the list of the live outboxes, and another goroutine reads that
	// list at any moment.
	label string

	write func(raw []byte) error
	q     chan []byte
	stop  chan struct{}
	once  sync.Once
	mu    sync.Mutex
	err   error
	// congested is set when a Send has waited its whole timeout, and
	// cleared by the writer once the queue is half drained. While it is
	// set, Send fails at once: a peer that has stopped reading must not
	// cost every message five seconds, or the reader that answers into
	// this link is as stalled as it was before the queue existed.
	congested atomic.Bool
}

// Pressure is how full this process's links are: the outbound queues that
// its outboxes hold. It is for a program that makes the traffic and can
// make less of it. A relay cannot slow what it relays, and its full
// queue refuses a frame. A program that feeds many gateways in one
// process -- a simulator, a load generator -- reads Pressure and slows
// before a queue is full, and Refused tells it what it did not prevent.
type Pressure struct {
	// Links is how many outboxes have a writer running.
	Links int
	// Deepest is the number of frames that wait on the fullest link, Size
	// the frames that link's queue holds, and Peer its label.
	Deepest int
	Size    int
	Peer    string
	// Refused counts the sends that ended with ErrCongested since the
	// process began.
	Refused uint64
}

var (
	// live is every outbox whose writer runs.
	live    sync.Map
	refused atomic.Uint64
)

// LinkPressure reads the outboxes of this process.
func LinkPressure() Pressure {
	p := Pressure{Refused: refused.Load()}
	live.Range(func(k, _ any) bool {
		o := k.(*Outbox)
		p.Links++
		if d := len(o.q); d > p.Deepest || p.Size == 0 {
			p.Deepest, p.Size, p.Peer = d, cap(o.q), o.label
		}
		return true
	})
	return p
}

// NewOutbox starts the writer. write puts one frame on the wire, deadline
// included; when it fails, the outbox closes and onFail runs once, which
// is where the owner closes the connection so its reader ends too.
//
// The outbox has no label and waits when its queue is full. An owner that
// wants a label for LinkPressure and the metrics, or a queue that refuses
// at once, uses NewOutboxFor.
func NewOutbox(depth int, write func(raw []byte) error, onFail func(err error)) *Outbox {
	return NewOutboxFor("", false, depth, write, onFail)
}

// NewOutboxFor is NewOutbox with the label of the peer and the rule of a
// full queue (NoWait), both set before another goroutine can see the
// outbox.
//
// Until v0.1.141 an owner made the outbox and then wrote Peer and NoWait.
// The outbox was in the list that LinkPressure reads from the moment that
// it was made, so a goroutine that read the pressure of the links while a
// link came up read Peer while the owner wrote it. A program that reads
// the pressure 4 times a second met it seldom. A program in which each
// carrier reads it before each broadcast met it in each run under the
// race detector.
func NewOutboxFor(peer string, noWait bool, depth int, write func(raw []byte) error, onFail func(err error)) *Outbox {
	if depth <= 0 {
		depth = OutboxDepth
	}
	o := &Outbox{Peer: peer, NoWait: noWait, label: peer, write: write, q: make(chan []byte, depth), stop: make(chan struct{})}
	live.Store(o, struct{}{})
	go func() {
		for {
			select {
			case <-o.stop:
				return
			case raw := <-o.q:
				if err := o.write(raw); err != nil {
					o.fail(err)
					if onFail != nil {
						onFail(err)
					}
					return
				}
				// Congestion clears only when the writer has caught up
				// completely. Clearing at half left a slowly draining peer
				// flapping between congested and not, and every flap cost
				// the next sender -- a read loop, usually -- a full
				// SendTimeout wait; the Linux kernel accepting a frame at a
				// time from a peer that had stopped reading was enough.
				if o.congested.Load() && len(o.q) == 0 {
					o.congested.Store(false)
				}
				metrics.Gauge("jetway_outbox_depth", "frames waiting to be written on a link",
					metrics.Labels{"peer": o.Peer}, float64(len(o.q)))
			}
		}
	}()
	return o
}

func (o *Outbox) fail(err error) {
	o.once.Do(func() {
		o.mu.Lock()
		o.err = err
		o.mu.Unlock()
		close(o.stop)
		live.Delete(o)
	})
}

// noWait is the key of the mark of a context whose sends do not wait.
type noWait struct{}

// WithNoWait gives back a context with the mark of a goroutine that must
// not wait for the writer of a link. A send that has the mark (SendFrom)
// is queued if the queue of the link has room, and is refused at once
// with ErrCongested if it has none.
//
// The rule. A goroutine that reads a link never waits for a writer of any
// link. Each read loop of a link gives its handler a context with the
// mark: Link, the TCP and the MATIP listener of pkg/ingress, and the MATIP
// client. The loop of the router of pkg/egress has the mark too, because
// 1 goroutine serves the backlogs of all peers. What a link refuses goes
// to the backlog of the router, which sends it when the link has room.
//
// What it was before. Until v0.1.150 a handler that answered on a link
// with a full queue waited for room, as much as SendTimeout. For that
// time its link was not read. 2 ends of a link that both answered, each
// with a full queue, waited for each other for the whole timeout. When
// room came before the timeout, the reader read at the pace at which the
// other end read, with no bound: a switch that paces its readers then
// did not write 1 frame to such a peer in 30 seconds, and closed the link.
func WithNoWait(ctx context.Context) context.Context {
	return context.WithValue(ctx, noWait{}, true)
}

// IsNoWait reports whether a context has the mark of WithNoWait.
func IsNoWait(ctx context.Context) bool {
	marked, _ := ctx.Value(noWait{}).(bool)
	return marked
}

// Send queues one frame, waiting up to SendTimeout for room.
func (o *Outbox) Send(raw []byte) error { return o.send(raw, false) }

// SendFrom is Send for a caller that has a context. A caller whose
// context has the mark of WithNoWait does not wait for room: a full queue
// refuses the frame at once with ErrCongested, and the outbox is not
// marked as congested. A caller with no mark waits as in Send. That wait
// is the back-pressure of a program that makes traffic, and of the drain
// of a spool.
func (o *Outbox) SendFrom(ctx context.Context, raw []byte) error {
	return o.send(raw, IsNoWait(ctx))
}

func (o *Outbox) send(raw []byte, now bool) error {
	select {
	case <-o.stop:
		return o.closedErr()
	default:
	}
	if now || o.congested.Load() || o.NoWait {
		select {
		case o.q <- raw:
			return nil
		default:
			refused.Add(1)
			metrics.Counter("jetway_outbox_congested_total", "sends refused because the peer stopped reading",
				metrics.Labels{"peer": o.Peer})
			return ErrCongested
		}
	}
	timer := time.NewTimer(SendTimeout)
	defer timer.Stop()
	select {
	case o.q <- raw:
		return nil
	case <-o.stop:
		return o.closedErr()
	case <-timer.C:
		o.congested.Store(true)
		refused.Add(1)
		metrics.Counter("jetway_outbox_congested_total", "sends refused because the peer stopped reading",
			metrics.Labels{"peer": o.Peer})
		return ErrCongested
	}
}

func (o *Outbox) closedErr() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	return ErrLinkClosed
}

// Close stops the writer. Frames still queued are not written: the link is
// going away and the store's ledger says what was never sent.
func (o *Outbox) Close() { o.fail(ErrLinkClosed) }

// Congested reports whether the peer has stopped taking frames: a Send
// waited its whole timeout and the queue has not half drained since.
func (o *Outbox) Congested() bool { return o.congested.Load() }

// Depth reports how many frames are waiting, for instruments.
func (o *Outbox) Depth() int { return len(o.q) }
