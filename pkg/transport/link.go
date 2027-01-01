package transport

import (
	"bufio"
	"context"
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
)

// Handler receives one inbound message from a link.
//
// Returning an error does not drop the message: the caller has already made it
// durable. The error is logged and the link stays up, because a message the
// pipeline could not handle is a reason to inspect that message, not a reason
// to disconnect a carrier.
type Handler func(ctx context.Context, peer string, raw []byte) error

// Hello is the identification frame exchanged when a link opens.
//
// Real carrier links identify the peer out of band, by the address on the leased
// circuit or by the credentials on the TLS session. This handshake stands in
// for that so a demo can run many peers over loopback. It is not authentication
// and must not be used as such: bind identity to the transport's own
// credentials before putting a link into production.
type Hello struct {
	Peer   string `json:"peer"`
	Role   string `json:"role"`
	Format string `json:"format"`
	// Token is the peer's shared secret, when the listener requires one.
	Token string `json:"token,omitempty"`
}

// Link is one open, bidirectional session with a peer.
type Link struct {
	// idle, when set, is the server's IdleTimeout for this link.
	idle time.Duration
	// r is the reader the handshake left mid-stream; see newLinkReading.
	r      *bufio.Reader
	Peer   string
	Format string

	conn   net.Conn
	framer Framer
	log    *slog.Logger

	mu     sync.Mutex
	closed bool
	out    *Outbox
}

// newLink wires a connection to its outbox. A write failure closes the
// connection, which ends the read loop, which is how both sides learn.
func newLink(peer, format string, conn net.Conn, framer Framer, log *slog.Logger) *Link {
	return newLinkReading(peer, format, conn, nil, framer, log)
}

// newLinkReading builds a link that continues reading through r, the
// buffered reader a handshake already used on conn. Frames a peer sends in
// the same burst as its hello sit in that buffer; a fresh reader on the
// connection would never see them, and a frame split across the two would
// come out as garbage and close the link. Nil r starts a new reader.
func newLinkReading(peer, format string, conn net.Conn, r *bufio.Reader, framer Framer, log *slog.Logger) *Link {
	return newLinkDepth(peer, format, conn, r, framer, log, OutboxDepth)
}

// newLinkDepth is newLinkReading with the outbox depth chosen: a trunk
// between switches queues more than a subscriber's circuit.
func newLinkDepth(peer, format string, conn net.Conn, r *bufio.Reader, framer Framer, log *slog.Logger, depth int) *Link {
	if depth <= 0 {
		depth = OutboxDepth
	}
	l := &Link{Peer: peer, Format: format, conn: conn, r: r, framer: framer, log: log}
	l.out = NewOutboxFor(peer, false, depth, func(raw []byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return err
		}
		return framer.WriteFrame(conn, raw)
	}, func(err error) {
		log.Warn("link write failed; closing", "peer", peer, "err", err)
		l.Close()
	})
	return l
}

// Send queues one message for the link's writer. It is safe for concurrent
// use; it returns ErrCongested when the queue has been full for
// SendTimeout, and an error naming the link once it is closed.
func (l *Link) Send(raw []byte) error {
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return fmt.Errorf("transport: link to %s is closed", l.Peer)
	}
	return l.out.Send(raw)
}

// Queued reports how many frames wait to be written on this link.
func (l *Link) Queued() int { return l.out.Depth() }

// Close shuts the link down.
func (l *Link) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	l.out.Close()
	return l.conn.Close()
}

// serve reads frames until the connection ends.
func (l *Link) serve(ctx context.Context, h Handler) {
	r := l.r
	if r == nil {
		r = bufio.NewReaderSize(l.conn, 64<<10)
	}
	for {
		if ctx.Err() != nil {
			return
		}
		if l.idle > 0 {
			// The deadline rolls forward with every frame; a link that says
			// nothing for this long is gone, or was never a peer.
			l.conn.SetReadDeadline(time.Now().Add(l.idle)) //nolint:errcheck
		}
		raw, err := l.framer.ReadFrame(r)
		if len(raw) > 0 {
			if herr := h(ctx, l.Peer, raw); herr != nil {
				l.log.Error("handler failed", "peer", l.Peer, "err", herr)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				l.log.Warn("link read ended", "peer", l.Peer, "err", err)
			}
			return
		}
	}
}

// Server accepts inbound links.
type Server struct {
	Addr   string
	Framer Framer
	Log    *slog.Logger
	// OnMessage handles every message received on any link.
	OnMessage Handler
	// OnConnect and OnDisconnect report link lifecycle for the console.
	OnConnect    func(peer, format string)
	OnDisconnect func(peer string)

	// IdleTimeout closes a link that has sent nothing for this long, so a
	// peer that vanished or a stranger holding a socket does not keep a
	// goroutine and a frame buffer for ever. Zero keeps quiet links open.
	IdleTimeout time.Duration
	// MaxConnections caps what the server holds open at once; beyond it a
	// new connection is closed as it arrives. Zero is 4096.
	MaxConnections int

	mu    sync.RWMutex
	links map[string]*Link
	ln    net.Listener
	conns atomic.Int64
}

// Listen binds the server's address.
func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	s.Addr = ln.Addr().String()
	s.initLinks()
	return nil
}

// initLinks prepares the link table under the lock. Doing it lazily and
// unguarded races with Peers and Send, which may be called from another
// goroutine before the first connection ever arrives.
func (s *Server) initLinks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.links == nil {
		s.links = map[string]*Link{}
	}
}

// Serve accepts connections until ctx is cancelled. Listen must be called first.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	s.initLinks()
	go func() { <-ctx.Done(); s.ln.Close() }()

	maxConns := s.MaxConnections
	if maxConns <= 0 {
		maxConns = 4096
	}
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if s.conns.Load() >= int64(maxConns) {
			// A full house closes the door, not the process.
			conn.Close()
			continue
		}
		s.conns.Add(1)
		go func() {
			defer s.conns.Add(-1)
			s.handle(ctx, conn)
		}()
	}
}

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	// The same promise the client makes: when the context ends, idle inbound
	// links close rather than lingering blocked in read.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	r := bufio.NewReaderSize(conn, 64<<10)
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		conn.Close()
		return
	}
	raw, err := s.Framer.ReadFrame(r)
	if err != nil {
		s.Log.Warn("link handshake failed", "err", err)
		conn.Close()
		return
	}
	var hello Hello
	if err := json.Unmarshal(raw, &hello); err != nil || hello.Peer == "" {
		s.Log.Warn("link sent an unusable hello", "err", err)
		conn.Close()
		return
	}
	// Clear the handshake deadline: sessions are long lived and idle for long
	// stretches between bookings.
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		conn.Close()
		return
	}

	l := newLinkReading(hello.Peer, hello.Format, conn, r, s.Framer, s.Log)
	l.idle = s.IdleTimeout
	s.mu.Lock()
	if prev := s.links[hello.Peer]; prev != nil {
		prev.Close()
	}
	s.links[hello.Peer] = l
	s.mu.Unlock()

	s.Log.Info("link up", "peer", hello.Peer, "role", hello.Role, "format", hello.Format,
		"remote", conn.RemoteAddr().String())
	if s.OnConnect != nil {
		s.OnConnect(hello.Peer, hello.Format)
	}

	l.serve(ctx, s.OnMessage)

	s.mu.Lock()
	if s.links[hello.Peer] == l {
		delete(s.links, hello.Peer)
	}
	s.mu.Unlock()
	l.Close()
	s.Log.Info("link down", "peer", hello.Peer)
	if s.OnDisconnect != nil {
		s.OnDisconnect(hello.Peer)
	}
}

// Send delivers a message to a named peer.
func (s *Server) Send(ctx context.Context, peer string, raw []byte) error {
	s.mu.RLock()
	l := s.links[peer]
	s.mu.RUnlock()
	if l == nil {
		return fmt.Errorf("transport: no link to %q", peer)
	}
	return l.Send(raw)
}

// Peers lists the currently connected peers.
func (s *Server) Peers() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.links))
	for p := range s.links {
		out = append(out, p)
	}
	return out
}

// Close stops the listener and every link.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.links {
		l.Close()
	}
	if s.ln != nil {
		return s.ln.Close()
	}
	return nil
}

// Client maintains an outbound link with automatic reconnection.
type Client struct {
	Addr  string
	Hello Hello
	// TLS, when set, is the TLS of the link: the client does the
	// handshake before it sends the hello.
	TLS       *tls.Config
	Framer    Framer
	Log       *slog.Logger
	OnMessage Handler
	// OnUp is called each time the link is established.
	OnUp func()
	// SkipHello suppresses the identification frame. Set it when connecting to
	// a listener that identifies peers from the transport itself -- a client
	// certificate or the circuit -- which is what a real link does. The hello
	// exists only for the demo handshake server.
	SkipHello bool
	// NoWait and OutboxDepth shape the link's outbox (see Outbox.NoWait): a
	// relaying node sets NoWait and a deeper queue.
	NoWait      bool
	OutboxDepth int

	mu   sync.Mutex
	link *Link
}

// Run dials and keeps the link up until ctx is cancelled.
//
// Reconnection backs off to a ceiling rather than retrying immediately.
// A carrier restarting its front end should see a link come back promptly, not
// a connection storm from every gateway that was attached to it.
func (c *Client) Run(ctx context.Context) error {
	backoff := 200 * time.Millisecond
	const maxBackoff = 15 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := c.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			c.Log.Warn("link session ended", "addr", c.Addr, "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Client) session(ctx context.Context) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	if c.TLS != nil {
		// The hello has the token of the link. With TLS configured it
		// goes after the handshake, or it does not go.
		tc := tls.Client(conn, c.TLS)
		hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			conn.Close()
			return fmt.Errorf("transport: tls handshake with %s: %w", c.Addr, err)
		}
		conn = tc
	}
	// serve only notices cancellation between frames, and an idle link sees no
	// frames. Closing the conn is what actually takes a quiet link down.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if !c.SkipHello {
		hello, err := json.Marshal(c.Hello)
		if err != nil {
			conn.Close()
			return err
		}
		if err := c.Framer.WriteFrame(conn, hello); err != nil {
			conn.Close()
			return err
		}
	}
	l := newLinkDepth(c.Hello.Peer, c.Hello.Format, conn, nil, c.Framer, c.Log, c.OutboxDepth)
	l.out.NoWait = c.NoWait
	c.mu.Lock()
	c.link = l
	c.mu.Unlock()
	c.Log.Info("link up", "addr", c.Addr, "as", c.Hello.Peer)
	if c.OnUp != nil {
		c.OnUp()
	}

	l.serve(ctx, c.OnMessage)

	c.mu.Lock()
	if c.link == l {
		c.link = nil
	}
	c.mu.Unlock()
	l.Close()
	return nil
}

// Connected reports whether the link is up right now.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.link != nil
}

// Send writes a message on the current link.
func (c *Client) Send(ctx context.Context, peer string, raw []byte) error {
	c.mu.Lock()
	l := c.link
	c.mu.Unlock()
	if l == nil {
		return fmt.Errorf("transport: link to %s is not up", c.Addr)
	}
	return l.Send(raw)
}
