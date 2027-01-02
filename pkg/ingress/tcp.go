package ingress

import (
	"bufio"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/transport"
)

// framer is the subset of transport.Framer this package needs.
type framer = transport.Framer

func lengthFramer(f config.Framing) (framer, error) {
	return transport.LengthPrefix{
		HeaderBytes:  f.HeaderBytes,
		LittleEndian: f.LittleEndian,
		Inclusive:    f.Inclusive,
		Max:          f.MaxBytes,
		Label:        fmt.Sprintf("length-prefix/%dB", f.HeaderBytes),
	}, nil
}

func sentinelFramer(f config.Framing) (framer, error) {
	if f.Terminator == "" {
		return nil, errors.New("ingress: sentinel framing needs a terminator")
	}
	return transport.Sentinel{
		Terminator: []byte(f.Terminator), Max: f.MaxBytes, Label: "sentinel",
	}, nil
}

// TCP accepts framed messages on a socket, optionally over TLS.
//
// Unlike the demo link server, there is no application handshake. A partner
// connects and starts sending; who they are was settled by the TLS handshake or
// by the network they came from. That is what makes this usable with a real
// carrier, whose front end will not speak a bespoke hello.
type TCP struct {
	// tokens are the peers' shared secrets, by peer name; see SetTokens.
	tokens map[string]string
	// NoWait and OutboxDepth shape every session's outbox (see
	// transport.Outbox.NoWait): a relaying node sets NoWait and a deeper
	// queue, so a reader never waits on a peer's window.
	NoWait      bool
	OutboxDepth int
	// OnUp, when it is set, is called each time that a peer has a new
	// link here, with the name of the peer, when Send can use the link.
	// A node gives it the LinkUp of its router, and the router then sends
	// what waits for the peer. It is set before Start. It runs on the
	// goroutine that reads the link, and it must not wait for the peer.
	OnUp func(peer string)

	rateLimit float64
	burst     int
	// shared caps the ingress as a whole. Each peer is paced by its own
	// bucket first, so a flooding peer exhausts its share and not the
	// others': the shared bucket only bites when the sum of the shares is
	// more than the node should take.
	shared *bucket
	// peerLimits are per-peer overrides of rateLimit/burst; see SetPeerLimit.
	peerLimits map[string]peerLimit

	name     string
	addr     string
	framer   framer
	tls      *tls.Config
	resolver *Resolver
	log      *slog.Logger

	// requireToken refuses peers with no token; idle reaps quiet links;
	// maxConns caps what the listener holds open. See config.Ingress.
	requireToken bool
	idle         time.Duration
	maxConns     int
	conns        atomic.Int64

	// sessions holds the open connection per peer, so a reply can go back down
	// the link the request arrived on.
	mu       sync.RWMutex
	sessions map[string]*session
	ln       net.Listener
	// inflight tracks handlers still running, so shutdown can drain.
	inflight inflight
}

type session struct {
	conn   net.Conn
	framer framer
	out    *transport.Outbox
	limit  *bucket
	// seq is the place of the session's connection in the order in which
	// the listener accepted its connections.
	seq uint64
}

// bucket is a token bucket: rate tokens a second, burst tokens deep. wait
// blocks the caller until a token is available, which on a read loop means
// the peer's writes back up into its own socket -- the flow control a Type
// B circuit always had, now with a number on it.
type bucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newBucket(rate float64, burst int) *bucket {
	if rate <= 0 {
		return nil
	}
	if burst <= 0 {
		burst = int(rate) + 1
	}
	return &bucket{rate: rate, burst: float64(burst), tokens: float64(burst), last: time.Now()}
}

func (b *bucket) wait(ctx context.Context) {
	if b == nil {
		return
	}
	for {
		b.mu.Lock()
		now := time.Now()
		b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
		b.last = now
		if b.tokens >= 1 {
			b.tokens--
			b.mu.Unlock()
			return
		}
		need := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(need):
		}
	}
}

// ErrNoSession is the error Send wraps when no session with the peer is
// open on this listener; callers holding several listeners use it to tell
// "not here" from "here but refused".
var ErrNoSession = errors.New("no open link to")

// newSession wires the connection to its outbox: writes go through one
// writer goroutine so the read loop never waits on the peer's window (see
// transport.Outbox). A failed write closes the connection and so ends the
// read loop, and the peer redials.
func newSession(conn net.Conn, f framer, log *slog.Logger, peer string, noWait bool, depth int) *session {
	s := &session{conn: conn, framer: f}
	if depth <= 0 {
		depth = transport.OutboxDepth
	}
	s.out = transport.NewOutboxFor(peer, noWait, depth, func(raw []byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return err
		}
		return f.WriteFrame(conn, raw)
	}, func(err error) {
		log.Warn("link write failed; closing", "peer", peer, "err", err)
		conn.Close()
	})
	return s
}

func (s *session) send(ctx context.Context, raw []byte) error { return s.out.SendFrom(ctx, raw) }

func (s *session) close() {
	s.out.Close()
	s.conn.Close()
}

// NewTCP builds a TCP ingress.
func NewTCP(c config.Ingress, log *slog.Logger) (*TCP, error) {
	f, err := FramerFor(c.Framing)
	if err != nil {
		return nil, err
	}
	tc, err := TLSConfig(c.TLS)
	if err != nil {
		return nil, err
	}
	r, err := NewResolver(c.Identify)
	if err != nil {
		return nil, err
	}
	maxConns := c.MaxConnections
	if maxConns <= 0 {
		maxConns = 4096
	}
	return &TCP{
		name: c.Name, addr: c.Addr, framer: f, tls: tc, resolver: r,
		rateLimit: c.RateLimit, burst: c.Burst,
		shared:       newBucket(c.TotalRateLimit, c.TotalBurst),
		requireToken: c.RequireToken, idle: c.IdleTimeout, maxConns: maxConns,
		log: log.With("ingress", c.Name), sessions: map[string]*session{},
	}, nil
}

func (t *TCP) Name() string { return t.name }

func (t *TCP) Addr() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.ln != nil {
		return t.ln.Addr().String()
	}
	return t.addr
}

// Listen binds the socket. Separated from Start so that a failure to bind is
// reported at startup rather than in a goroutine nobody is watching.
func (t *TCP) Listen() error {
	ln, err := net.Listen("tcp", t.addr)
	if err != nil {
		return fmt.Errorf("ingress %s: listen: %w", t.name, err)
	}
	if t.tls != nil {
		ln = tls.NewListener(ln, t.tls)
	}
	t.mu.Lock()
	t.ln = ln
	t.mu.Unlock()
	return nil
}

func (t *TCP) Start(ctx context.Context, h Handler) error {
	t.mu.RLock()
	ln := t.ln
	t.mu.RUnlock()
	if ln == nil {
		if err := t.Listen(); err != nil {
			return err
		}
		t.mu.RLock()
		ln = t.ln
		t.mu.RUnlock()
	}
	go func() { <-ctx.Done(); ln.Close() }()

	// seq counts the connections in the order in which they are accepted.
	var seq uint64
	var pause time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if !acceptAgain(ctx, err, &pause) {
				return err
			}
			t.log.Warn("accept failed; the listener goes on", "err", err, "pause", pause)
			continue
		}
		pause = 0
		// A full house closes the door rather than the process: sockets
		// and goroutines are what a stranger exhausts first.
		if t.conns.Load() >= int64(t.maxConns) {
			conn.Close()
			metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
				metrics.Labels{"ingress": t.name, "reason": "too_many_connections"})
			continue
		}
		t.conns.Add(1)
		seq++
		go func(seq uint64) {
			defer t.conns.Add(-1)
			t.serve(ctx, conn, h, seq)
		}(seq)
	}
}

func (t *TCP) serve(ctx context.Context, conn net.Conn, h Handler, seq uint64) {
	defer conn.Close()
	// Shutdown closes the socket under a blocked read, so no session
	// outlives the listener.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	// Complete the TLS handshake before resolving identity: the peer
	// certificate is not available until it has run.
	var state *tls.ConnectionState
	if tc, ok := conn.(*tls.Conn); ok {
		if err := tc.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
			return
		}
		if err := tc.HandshakeContext(ctx); err != nil {
			t.log.Warn("tls handshake failed", "remote", conn.RemoteAddr().String(), "err", err)
			metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
				metrics.Labels{"ingress": t.name, "reason": "tls_handshake"})
			return
		}
		s := tc.ConnectionState()
		state = &s
		if err := tc.SetDeadline(time.Time{}); err != nil {
			return
		}
	}

	r := bufio.NewReaderSize(conn, 64<<10)
	var peer, remote string
	var err error
	if t.resolver.ByHello() {
		// The first frame names the subscriber: one listener, a whole
		// population. The claim is trusted the way a source network would
		// be; a link that lies about its identity is a network problem,
		// not a parsing one.
		var hello transport.Hello
		hello, err = readHello(conn, r, t.framer)
		peer, remote = hello.Peer, conn.RemoteAddr().String()
		if err == nil {
			want, required := t.tokenFor(peer)
			switch {
			case !required && t.requireToken:
				// A listener the internet reaches takes nobody's word.
				err = &ErrUnidentified{Detail: peer + " has no token here, and this listener requires one"}
				metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
					metrics.Labels{"ingress": t.name, "reason": "no_token"})
			case required && subtle.ConstantTimeCompare([]byte(want), []byte(hello.Token)) != 1:
				// The claim is only as good as the secret behind it.
				err = &ErrUnidentified{Detail: "the hello frame's token is not " + peer + "'s"}
				metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
					metrics.Labels{"ingress": t.name, "reason": "bad_token"})
			}
		}
	} else {
		peer, remote, err = t.resolver.Resolve(state, conn.RemoteAddr())
	}
	if err != nil {
		t.log.Warn("refusing unidentified connection",
			"remote", conn.RemoteAddr().String(), "err", err)
		metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
			metrics.Labels{"ingress": t.name, "reason": "unidentified"})
		return
	}

	sess := newSession(conn, t.framer, t.log, peer, t.NoWait, t.OutboxDepth)
	sess.limit = t.limitFor(peer)
	sess.seq = seq
	defer sess.out.Close()
	// A peer has 1 link, and a connection that comes later takes it: a
	// peer that connects again has given the old connection up. Later is
	// by the order in which the listener accepted the 2, and not by which
	// of them was identified last. A connection is identified after its
	// handshake or its hello, on a goroutine of its own, and an older one
	// can be identified after a newer one. Until v0.1.124 it then closed
	// the newer link: a connection that was opened and closed with nothing
	// said, from a peer that is known by its network, could end the link
	// that the peer was using.
	t.mu.Lock()
	if prev := t.sessions[peer]; prev != nil {
		if prev.seq > seq {
			t.mu.Unlock()
			t.log.Info("an older connection does not take the link from a newer one", "peer", peer, "remote", remote)
			metrics.Counter("jetway_ingress_rejected_total", "connections refused before any message",
				metrics.Labels{"ingress": t.name, "reason": "older_connection"})
			return
		}
		prev.close()
	}
	t.sessions[peer] = sess
	t.mu.Unlock()

	t.log.Info("link up", "peer", peer, "remote", remote, "framing", t.framer.Name())
	metrics.Gauge("jetway_ingress_links", "open links per ingress",
		metrics.Labels{"ingress": t.name}, float64(t.linkCount()))
	if t.OnUp != nil {
		t.OnUp(peer)
	}

	defer func() {
		t.mu.Lock()
		if t.sessions[peer] == sess {
			delete(t.sessions, peer)
		}
		t.mu.Unlock()
		t.log.Info("link down", "peer", peer)
		metrics.Gauge("jetway_ingress_links", "open links per ingress",
			metrics.Labels{"ingress": t.name}, float64(t.linkCount()))
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		if t.idle > 0 {
			// A link that says nothing for this long is gone, or was never
			// a peer: the deadline rolls forward with every frame.
			conn.SetReadDeadline(time.Now().Add(t.idle)) //nolint:errcheck
		}
		raw, err := t.framer.ReadFrame(r)
		if len(raw) > 0 {
			sess.limit.wait(ctx)
			t.shared.wait(ctx)
			t.inflight.Add(1)
			// The handler runs on the goroutine that reads the link. What
			// it sends must not wait for a writer (transport.WithNoWait).
			_, herr := h(transport.WithNoWait(ctx), Message{Peer: peer, Transport: t.name, Remote: remote, Raw: raw})
			t.inflight.Done()
			if herr != nil {
				// The message was not made durable. Closing the link is the only
				// honest signal available on a raw stream: it makes the partner
				// retransmit rather than assume delivery.
				t.log.Error("could not accept message; closing link so it is retransmitted",
					"peer", peer, "err", herr)
				metrics.Counter("jetway_ingress_refused_total", "messages the pipeline would not accept",
					metrics.Labels{"ingress": t.name, "peer": peer})
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				t.log.Warn("link read ended", "peer", peer, "err", err)
			}
			return
		}
	}
}

// readHello reads the identification frame a by_hello listener opens with.
// The reader is the same one the session then reads from: a subscriber that
// pipelines its hello and its first message in one write must lose nothing.
func readHello(conn net.Conn, r *bufio.Reader, f framer) (transport.Hello, error) {
	var hello transport.Hello
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return hello, err
	}
	raw, err := helloFramer(f).ReadFrame(r)
	if err != nil {
		return hello, fmt.Errorf("reading the hello frame: %w", err)
	}
	if err := json.Unmarshal(raw, &hello); err != nil || hello.Peer == "" {
		return hello, &ErrUnidentified{Detail: "the hello frame does not name a peer"}
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return hello, err
	}
	return hello, nil
}

// SetTokens gives the listener the peers' shared secrets: a link that
// identifies itself by hello as one of these peers must present the token.
// Peers without one are accepted on their word, as before.
func (t *TCP) SetTokens(tokens map[string]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tokens = tokens
}

// SetToken sets or clears one peer's shared secret at runtime: a world
// handing a carrier to someone's own node gives the peer a token, and
// the next hello that names the peer has to carry it.
func (t *TCP) SetToken(peer, token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tokens == nil {
		t.tokens = map[string]string{}
	}
	if token == "" {
		delete(t.tokens, peer)
		return
	}
	t.tokens[peer] = token
}

// CloseSession cuts a peer's open link, if any, so the next node to
// identify as the peer takes its place cleanly.
func (t *TCP) CloseSession(peer string) bool {
	t.mu.Lock()
	sess := t.sessions[peer]
	t.mu.Unlock()
	if sess == nil {
		return false
	}
	sess.close()
	return true
}

// tokenFor is the secret a peer must present, if any.
func (t *TCP) tokenFor(peer string) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	want, ok := t.tokens[peer]
	return want, ok && want != ""
}

func (t *TCP) linkCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.sessions)
}

// Send delivers a message on the open session with a peer, which is how a reply
// goes back down the link its request arrived on.
func (t *TCP) Send(ctx context.Context, peer string, raw []byte) error {
	t.mu.RLock()
	s := t.sessions[peer]
	t.mu.RUnlock()
	if s == nil {
		return fmt.Errorf("ingress %s: %w %q", t.name, ErrNoSession, peer)
	}
	return s.send(ctx, raw)
}

// Peers lists the peers with an open link.
func (t *TCP) Peers() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]string, 0, len(t.sessions))
	for p := range t.sessions {
		out = append(out, p)
	}
	return out
}

// Drain waits for in-flight handlers to finish, then closes every link.
//
// Cutting sessions without draining loses whatever was mid-pipeline, which on a
// store-and-forward link means a partner believes a message was delivered that
// this process never finished writing.
func (t *TCP) Drain(ctx context.Context) error {
	if err := t.inflight.Wait(ctx); err != nil {
		t.log.Warn("drain deadline reached with work still in flight")
	}
	// Answers already queued for partners should reach them before the
	// sockets close: a reply that dies in an outbox is a partner
	// retransmitting a request this process already applied.
	if err := t.waitOutboxes(ctx); err != nil {
		t.log.Warn("drain deadline reached with answers still queued")
	}
	return t.Close()
}

// waitOutboxes returns when every session's outbox is empty or ctx ends.
func (t *TCP) waitOutboxes(ctx context.Context) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		pending := 0
		t.mu.Lock()
		for _, s := range t.sessions {
			pending += s.out.Depth()
		}
		t.mu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// SetPeerLimit gives one peer its own reader pace, overriding the ingress's
// rate_limit for that peer. A big partner and a small one on the same
// ingress do not want the same share.
func (t *TCP) SetPeerLimit(peer string, rate float64, burst int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.peerLimits == nil {
		t.peerLimits = map[string]peerLimit{}
	}
	t.peerLimits[peer] = peerLimit{rate: rate, burst: burst}
}

type peerLimit struct {
	rate  float64
	burst int
}

// limitFor is the bucket a new session for peer gets: its own if configured,
// the ingress's otherwise.
func (t *TCP) limitFor(peer string) *bucket {
	t.mu.Lock()
	l, ok := t.peerLimits[peer]
	t.mu.Unlock()
	if ok {
		return newBucket(l.rate, l.burst)
	}
	return newBucket(t.rateLimit, t.burst)
}

func (t *TCP) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.sessions {
		s.close()
	}
	t.sessions = map[string]*session{}
	if t.ln != nil {
		return t.ln.Close()
	}
	return nil
}

// maxHelloBytes is the bound of the hello frame. A hello is a name, a
// role, a format and a token: about 100 bytes.
const maxHelloBytes = 4096

// helloFramer is the listener's framing with the bound of a hello. The
// hello comes before the listener knows who sends it. With the bound of
// a message, 4 bytes of a stranger made the listener allocate 4 MiB and
// keep it for the 10 seconds that a hello may take, on each connection.
func helloFramer(f framer) framer {
	switch v := f.(type) {
	case transport.LengthPrefix:
		v.Max = maxHelloBytes
		return v
	case *transport.LengthPrefix:
		c := *v
		c.Max = maxHelloBytes
		return c
	case transport.Sentinel:
		v.Max = maxHelloBytes
		return v
	case *transport.Sentinel:
		c := *v
		c.Max = maxHelloBytes
		return c
	}
	return f
}

// acceptAgain says whether a listener goes on after an error of Accept,
// and waits before it does: 5 ms at first, 2 times as long after each
// error that follows, 1 s at the most. A listener that is closed does
// not go on. Until v0.1.146 each error but a timeout ended the
// listener for the life of the process, and the node went on with no
// listener: a stranger who held the process at its limit of open files
// for a moment closed its door to each partner.
func acceptAgain(ctx context.Context, err error, pause *time.Duration) bool {
	if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
		return false
	}
	switch {
	case *pause == 0:
		*pause = 5 * time.Millisecond
	case *pause < time.Second:
		*pause = min(2**pause, time.Second)
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(*pause):
		return true
	}
}
