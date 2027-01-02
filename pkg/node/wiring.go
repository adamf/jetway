package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/adamf/jetway/pkg/config"
	"github.com/adamf/jetway/pkg/demo"
	"github.com/adamf/jetway/pkg/egress"
	"github.com/adamf/jetway/pkg/gateway"
	"github.com/adamf/jetway/pkg/ingress"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/spool"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/transport"
)

func openStore(ctx context.Context, cfg *config.Config, log *slog.Logger) (store.Store, error) {
	switch cfg.Store.Backend {
	case "mem":
		m := store.NewMem()
		m.MaxMessages, m.MaxRecords = cfg.Store.MaxMessages, cfg.Store.MaxRecords
		if m.MaxMessages == 0 && m.MaxRecords == 0 {
			log.Warn("using the in-memory store unbounded; nothing survives a restart and memory grows with traffic")
		} else {
			log.Info("using the in-memory store", "max_messages", m.MaxMessages, "max_records", m.MaxRecords)
		}
		return m, nil
	case "postgres":
		pg, err := store.OpenPostgres(ctx, cfg.Store.DSN)
		if err != nil {
			return nil, err
		}
		if cfg.Store.Migrate {
			if err := store.MigrateSchema(ctx, pg); err != nil {
				pg.Close()
				return nil, fmt.Errorf("apply schema: %w", err)
			}
		}
		log.Info("connected to postgres")
		return pg, nil
	}
	return nil, fmt.Errorf("unknown store backend %q", cfg.Store.Backend)
}

// buildIngress constructs and binds every listener.
func (n *Node) buildIngress() ([]ingress.Ingress, map[string]*ingress.TCP, error) {
	cfg, log := n.Config, n.Log
	var out []ingress.Ingress
	tcps := map[string]*ingress.TCP{}
	matips := map[string]*ingress.MATIP{}
	for _, ic := range cfg.Ingress {
		switch ic.Type {
		case "tcp":
			t, err := ingress.NewTCP(ic, log)
			if err != nil {
				return nil, nil, err
			}
			t.SetTokens(peerTokens(cfg.Peers))
			t.OnUp = n.linkUp
			if cfg.Routing.Relay {
				// A switch's readers relay what they read onto other links;
				// waiting on a full one would stall the reading (see
				// transport.Outbox.NoWait). Refusals go to the router's
				// redelivery, and the queue is deep enough for a bank.
				t.NoWait, t.OutboxDepth = true, RelayOutboxDepth
			}
			if err := t.Listen(); err != nil {
				return nil, nil, err
			}
			tcps[ic.Name] = t
			out = append(out, t)
		case "matip":
			mp, err := ingress.NewMATIP(ic, log)
			if err != nil {
				return nil, nil, err
			}
			mp.OnUp = n.linkUp
			if err := mp.Listen(); err != nil {
				return nil, nil, err
			}
			n.matip[ic.Name] = mp
			out = append(out, mp)
		case "https":
			h, err := ingress.NewHTTPS(ic, log)
			if err != nil {
				return nil, nil, err
			}
			if err := h.Listen(); err != nil {
				return nil, nil, err
			}
			out = append(out, h)
		case "filedrop":
			f, err := ingress.NewFileDrop(ic, log)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, f)
		}
	}
	// Replies on a MATIP session go back down that session, so those listeners
	// join the same reply path as the plain TCP ones.
	for name, mp := range matips {
		n.matip[name] = mp
	}
	return out, tcps, nil
}

// registerPeers wires each configured partner into routing and egress.
func (n *Node) registerPeers() error {
	for _, p := range n.Config.Peers {
		if err := n.registerPeer(p); err != nil {
			return err
		}
	}
	return nil
}

// ReloadPeers adds the peers in the new list that this node does not have
// yet, without a restart: a partner onboarded while the links stay up.
// Peers already configured are left as they are; removing one is a restart,
// because a link that is open is a promise.
func (n *Node) ReloadPeers(peers []config.Peer) (added int, err error) {
	for _, p := range peers {
		if n.Gateway.Peer(p.Name) != nil {
			continue
		}
		if err := n.registerPeer(p); err != nil {
			return added, err
		}
		added++
	}
	return added, nil
}

func (n *Node) registerPeer(p config.Peer) error {
	if p.RateLimit > 0 {
		for _, in := range n.listeners {
			if l, ok := in.(interface{ SetPeerLimit(string, float64, int) }); ok {
				l.SetPeerLimit(p.Name, p.RateLimit, p.Burst)
			}
		}
	}
	gw, router, tcps, log := n.Gateway, n.Router, n.tcp, n.Log

	// Replies on an inbound link go back down whichever TCP listener currently
	// holds a session with that peer.
	sessions := func(ctx context.Context, peer string, raw []byte) error {
		// A listener that holds the session but could not take the frame
		// -- congested -- says so; only when no listener holds one is the
		// link not open. Reporting the latter for the former sent a
		// saturated trunk's refusals to the log as a link that was down.
		var last error
		for _, t := range tcps {
			err := t.Send(ctx, peer, raw)
			if err == nil {
				return nil
			}
			if !errors.Is(err, ingress.ErrNoSession) {
				last = err
			}
		}
		for _, m := range n.matip {
			if err := m.Send(ctx, peer, raw); err == nil {
				return nil
			}
		}
		if last != nil {
			return last
		}
		return fmt.Errorf("no open link to %q", peer)
	}

	format := store.FormatTypeB
	switch p.Format {
	case "edifact":
		format = store.FormatEDIFACT
	case "aftn":
		format = store.FormatAFTN
	}
	gw.AddPeer(&gateway.Peer{
		Name: p.Name, Carrier: p.Carrier, Format: format,
		TTYAddress: p.TTYAddress, Addresses: p.Addresses, CONTRL: p.CONTRL,
		ICAO: p.ICAO, AFTN: p.AFTN, Via: p.Egress.Via,
		Trunk:     p.Trunk || p.Egress.Type == "link_dial" && p.Egress.Role == "switch",
		SpeaksFor: p.SpeaksFor,
	})
	if p.Token != "" {
		for _, t := range tcps {
			t.SetToken(p.Name, p.Token)
		}
	}
	var s egress.Sender
	var err error
	if p.Egress.Type == "link_dial" {
		s, err = n.dialLink(p)
		if err == nil {
			// Added while running: dial now, the way Start would have.
			n.runMu.Lock()
			ctx := n.runCtx
			n.runMu.Unlock()
			if ctx != nil && n.holding.Load() {
				if c := n.linkClients()[p.Name]; c != nil {
					go func() {
						if err := c.Run(ctx); err != nil && ctx.Err() == nil {
							log.Error("link stopped", "peer", p.Name, "err", err)
						}
					}()
					log.Info("link dialling", "peer", p.Name, "addr", c.Addr, "role", c.Hello.Role)
				}
			}
		}
	} else {
		s, err = egress.BuildWith(p, sessions, router, log)
	}
	if err != nil {
		return err
	}
	router.Register(p.Name, s, p.Egress.Retry, format)
	log.Info("peer configured", "name", p.Name, "carrier", p.Carrier,
		"format", p.Format, "egress", s.Describe())
	return nil
}

// RelayOutboxDepth is how many frames a relaying node queues per link
// before refusing a send: eight times a subscriber's, because a switch's
// links -- a trunk above all -- carry many subscribers' traffic at once.
const RelayOutboxDepth = 4096

// dialLink builds the persistent link this node holds open to a peer: it
// dials the peer's listener, says who it is, and reads what comes back as
// that peer's traffic through the same handler every listener uses, so a
// message that arrives down a trunk is captured, decoded and routed like
// one that arrived on a circuit the peer dialled. The link is started with
// the listeners, when this node holds the lease.
func (n *Node) dialLink(p config.Peer) (egress.Sender, error) {
	framer, err := egress.FramerFor(p.Egress.Framing)
	if err != nil {
		return nil, err
	}
	// A tls block on a link that this node dials is the TLS of that link.
	// Until v0.1.146 the block was read and not used: the node dialled
	// in the clear and sent the hello, with the token of the link in it.
	linkTLS, err := egress.ClientTLS(p.Egress.TLS, p.Egress.Addr)
	if err != nil {
		return nil, fmt.Errorf("peer %s: %w", p.Name, err)
	}
	handler := n.Handler()
	name := p.Name
	c := &transport.Client{
		TLS:    linkTLS,
		Addr:   p.Egress.Addr,
		Hello:  transport.Hello{Peer: n.Config.Identity.Designator, Role: p.Egress.Role, Format: p.Format, Token: p.Token},
		Framer: framer,
		Log:    n.Log.With("link", name),
		OnUp:   func() { n.linkUp(name) },
		NoWait: n.Config.Routing.Relay,
		OutboxDepth: func() int {
			if n.Config.Routing.Relay {
				return RelayOutboxDepth
			}
			return 0
		}(),
		OnMessage: func(ctx context.Context, _ string, raw []byte) error {
			_, err := handler(ctx, ingress.Message{Peer: name, Transport: "link_dial", Remote: p.Egress.Addr, Raw: raw})
			return err
		},
	}
	n.linksMu.Lock()
	n.links[name] = c
	n.linksMu.Unlock()
	return egress.SenderFunc{
		Fn:   func(ctx context.Context, raw []byte) error { return c.Send(ctx, name, raw) },
		Desc: "link to " + p.Egress.Addr,
		Link: name,
	}, nil
}

// linkUp tells the router that a peer has a link again. The router then
// sends what waits for the peer at once (egress.Router.LinkUp). Each kind
// of link that the router does not open comes here: a link that a partner
// dials, on a TCP or a MATIP listener, and a link that this node holds
// open (link_dial). The router changes nothing for a peer whose messages
// do not go on that link.
func (n *Node) linkUp(peer string) { n.Router.LinkUp(peer) }

// makeHandler builds the function every ingress calls.
// Handler is the ingress callback: it is what turns bytes off a link into a
// stored, parsed, applied message.
func (n *Node) Handler() ingress.Handler {
	sp := n.Spool
	return func(ctx context.Context, m ingress.Message) (ingress.Receipt, error) {
		start := time.Now()
		defer func() {
			metrics.Observe("jetway_ingest_seconds", "time to accept an inbound message",
				metrics.Labels{"transport": m.Transport}, time.Since(start).Seconds())
		}()

		// A spool decouples acknowledging the partner from the store being up.
		// Synchronous exchanges cannot use it: the caller is holding the
		// connection open waiting for a reply that only processing produces.
		if sp != nil && !m.Synchronous {
			e := spool.Entry{
				ID: gateway.NewMessageID(), Peer: m.Peer, Transport: m.Transport,
				At: time.Now().UTC(), Raw: m.Raw,
			}
			if err := sp.Put(e); err != nil {
				return ingress.Receipt{}, fmt.Errorf("spool: %w", err)
			}
			return ingress.Receipt{ID: e.ID}, nil
		}

		res, err := n.ingest(ctx, m.Peer, m.Raw, gateway.IngestOptions{
			Transport: m.Transport, Remote: m.Remote,
			HoldReply: m.Synchronous, FromFile: m.FromFile,
		})
		if err != nil {
			return ingress.Receipt{}, err
		}
		return ingress.Receipt{ID: res.MessageID, Reply: res.Reply}, nil
	}
}

// ErrPanicked is the error of a message whose handling panicked.
var ErrPanicked = errors.New("node: the handling of a message panicked")

// ingest gives 1 message to the gateway, and gives a panic of the
// handling back as ErrPanicked. A node reads each link on a goroutine of
// its own, and a panic that nothing recovers ends the process: 1 message
// of 1 partner then stops the node for each partner. The link of the
// message closes, as for each message that is not accepted.
func (n *Node) ingest(ctx context.Context, peer string, raw []byte, opts gateway.IngestOptions) (res *gateway.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			metrics.Counter("jetway_ingest_panics_total", "messages whose handling panicked", metrics.Labels{"transport": opts.Transport})
			n.Log.Error("the handling of a message panicked", "peer", peer, "transport", opts.Transport, "bytes", len(raw),
				"panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			res, err = nil, fmt.Errorf("%w: %v", ErrPanicked, r)
		}
	}()
	return n.Gateway.IngestWith(ctx, peer, raw, opts)
}

// drainSpool moves spooled messages into the pipeline.
func (n *Node) drainSpool(ctx context.Context, interval time.Duration) {
	sp, log := n.Spool, n.Log
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		ids, err := sp.List()
		if err != nil {
			log.Error("could not list the spool", "err", err)
		}
		progress := false
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			e, err := sp.Get(id)
			if err != nil {
				log.Error("could not read a spooled message", "id", id, "err", err)
				continue
			}
			_, err = n.ingest(ctx, e.Peer, e.Raw, gateway.IngestOptions{
				Transport: e.Transport, Remote: "spool",
			})
			if errors.Is(err, ErrPanicked) {
				// The message is not one that a later try accepts. It leaves
				// the queue, or each sweep and each start of the node meets it
				// again. Its bytes are kept beside the queue for a person.
				if qerr := sp.Quarantine(id); qerr != nil {
					log.Error("could not set a spooled message aside", "id", id, "err", qerr)
					break
				}
				log.Error("a spooled message made the pipeline panic: it is set aside in the spool's directory poison",
					"id", id, "peer", e.Peer, "bytes", len(e.Raw), "err", err)
				progress = true
				continue
			}
			if err != nil {
				// The store is still unhappy. Leave the entry where it is; the
				// bytes are safe and the next sweep tries again.
				log.Warn("spooled message not yet accepted, will retry",
					"id", id, "attempts", e.Attempts, "err", err)
				break
			}
			if err := sp.Done(id); err != nil {
				log.Error("could not clear a drained spool entry", "id", id, "err", err)
			}
			progress = true
		}
		if progress {
			continue // keep going while the backlog is moving
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (n *Node) startDemo(ctx context.Context) (*demo.RunningFleet, error) {
	cfg, listeners, bus, log := n.Config, n.listeners, n.Bus, n.Log
	if !cfg.Demo.Carriers {
		return nil, nil
	}
	// Each simulated carrier dials the listener configured to identify it,
	// which is what a real partner circuit looks like.
	byName := map[string]ingress.Ingress{}
	for _, in := range listeners {
		byName[in.Name()] = in
	}
	peerListener := map[string]string{}
	for _, ic := range cfg.Ingress {
		if ic.Type != "tcp" || ic.Identify.Peer == "" {
			continue
		}
		if in, ok := byName[ic.Name]; ok {
			peerListener[ic.Identify.Peer] = in.Addr()
		}
	}
	addrFor := func(c demo.Carrier) string {
		if a, ok := cfg.Demo.LinkAddrs[c.Designator]; ok {
			return a
		}
		return peerListener[c.Designator]
	}
	return demo.StartFleet(ctx, demo.Fleet, addrFor, bus, log)
}

// registerRuntimeMetrics exposes the numbers worth alerting on.
func (n *Node) registerRuntimeMetrics() {
	sp, router := n.Spool, n.Router
	n.hook(metrics.Default.OnCollect(func() {
		metrics.Gauge("jetway_egress_retry_queue", "messages awaiting redelivery", nil,
			float64(router.QueueDepth()))
		if sp == nil {
			return
		}
		// A rising spool means the store is not keeping up, or is down. It is
		// the single most important number here.
		if n, err := sp.Depth(); err == nil {
			metrics.Gauge("jetway_spool_depth", "inbound messages not yet persisted", nil, float64(n))
		}
		if age, ok, err := sp.Oldest(); err == nil && ok {
			metrics.Gauge("jetway_spool_oldest_seconds", "age of the oldest unpersisted message",
				nil, age.Seconds())
		}
	}))
}

// purgeAvailability drops beliefs that have gone stale or whose flight has
// departed, so the cache does not grow without bound.
func (n *Node) purgeAvailability(ctx context.Context) {
	gw, log := n.Gateway, n.Log
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n := gw.Avail.Purge(); n > 0 {
				log.Debug("purged stale availability", "entries", n)
			}
		}
	}
}

// peerTokens is the shared secret each peer must present on its hello,
// for the listeners that identify by hello.
func peerTokens(peers []config.Peer) map[string]string {
	out := map[string]string{}
	for _, p := range peers {
		if p.Token != "" {
			out[p.Name] = p.Token
		}
	}
	return out
}
