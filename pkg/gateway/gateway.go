// Package gateway is the message pipeline: it turns bytes from a peer into
// changes on a record, and changes on a record into bytes for a peer.
//
// The pipeline has one non-negotiable rule. Raw bytes are made durable before
// anything interprets them, and every later stage is a pure function of those
// bytes plus configuration. That is what makes replay possible after a parser
// fix, and it is why a decode failure produces a message sitting in the dead
// letter queue rather than a booking that never happened.
package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/adamf/jetway/pkg/aftn"
	"github.com/adamf/jetway/pkg/airimp"
	"github.com/adamf/jetway/pkg/avail"
	"github.com/adamf/jetway/pkg/avs"
	"github.com/adamf/jetway/pkg/edifact"
	"github.com/adamf/jetway/pkg/fare"
	"github.com/adamf/jetway/pkg/iatci"
	"github.com/adamf/jetway/pkg/metrics"
	"github.com/adamf/jetway/pkg/notify"
	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/paxlst"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/queue"
	"github.com/adamf/jetway/pkg/rescode"
	"github.com/adamf/jetway/pkg/ssim"
	"github.com/adamf/jetway/pkg/store"
	"github.com/adamf/jetway/pkg/telemetry"
	"github.com/adamf/jetway/pkg/typeb"
	"github.com/adamf/jetway/pkg/ulid"
)

// Identity is how this node names itself to partners.
type Identity struct {
	// Designator is the two-character company code, e.g. a GDS code or an
	// airline designator.
	Designator string
	// TTYAddress is the seven-character Type B address messages are sent from.
	TTYAddress string
	// Name is a human label for the console.
	Name string // AFTNAddress is this node's addressee indicator on the aeronautical
	// fixed network, when it has one: EGLLBAWO for an airline's operations
	// at Heathrow, EGLLZPZX for the tower.
	AFTNAddress string
}

// Peer is a configured partner link.
type Peer struct {
	// Name is the link name, used for routing and as the store's peer key.
	Name string
	// Carrier is the designator whose segments this peer is authoritative for.
	Carrier string
	// SpeaksFor is the carriers that this link may speak for: a schedule,
	// an availability and a reply to a request are the words of a carrier,
	// and the gateway takes them from a link that speaks for that carrier
	// (speaks.go). Empty is the link's own Carrier. "*" is each carrier:
	// a link to a switch, or to a system that passes on what others sent.
	SpeaksFor []string
	// Format is the wire encoding this peer speaks.
	Format store.Format
	// SequenceWrap is the number this link's channel counter returns to after
	// its highest value. Zero means unknown, and a rollover then reads as a
	// large gap rather than being silently absorbed.
	SequenceWrap int

	// CONTRL is when to send a syntax and service report for an EDITFACT
	// interchange this peer sends: "requested" (the default) honours the
	// acknowledgement request in UNB 0031, "always", "errors" reports only
	// rejections, and "never" sends none.
	CONTRL string

	// Via names the peer whose link carries this peer's traffic, when it is
	// not reached on a link of its own: a subscriber of another switch,
	// reached over the trunk to it. Routing uses it to send one copy per
	// link and never to return a message down the trunk it arrived on.
	Via string
	// Trunk marks the link to another switch. Traffic that arrived on a
	// trunk is not sent back down it for a subscriber the other switch
	// serves -- it is already there -- which is what keeps two switches
	// from bouncing a message between them for ever.
	Trunk bool

	// TTYAddress is the peer's Type B address, used when Format is typeb.
	TTYAddress string
	// Addresses are further Type B addresses this link serves, beyond
	// TTYAddress. A carrier commonly has one address per department and one
	// circuit, so routing on the address needs the whole set. AFTN
	// addressee indicators -- eight letters -- may be listed here too.
	Addresses []string
	// ICAO is the peer's three-letter ICAO designator (BAW for BA). An AFTN
	// addressee carrying it at any location -- KJFKBAWX, EGLLBAWO -- routes
	// down this link, the way a Type B address carrying the carrier's
	// two-letter code does.
	ICAO string
	// AFTN marks the link to the aeronautical fixed network itself: an ANSP,
	// or a gateway into the network. Any AFTN addressee no other link claims
	// routes here, because air traffic services is where the rest of the
	// eight-letter world lives.
	AFTN bool
	// AirimpProfile overrides the AIRIMP grammar for this link. Nil uses the
	// default profile.
	AirimpProfile *airimp.Profile
	// PadisProfile overrides the PADIS segment handlers for this link.
	PadisProfile *padis.Profile
	// SSIMProfile overrides the SSM and ASM grammar for this link.
	SSIMProfile *ssim.Profile
	// AvsProfile overrides the availability grammar and status-code meanings
	// for this link. The standard makes numeric availability bilateral, so a
	// per-link map is the normal case rather than an escape hatch.
	AvsProfile *avs.Profile
}

func (p *Peer) avs() *avs.Profile {
	if p.AvsProfile != nil {
		return p.AvsProfile
	}
	return avs.Default
}

func (p *Peer) airimp() *airimp.Profile {
	if p.AirimpProfile != nil {
		return p.AirimpProfile
	}
	return airimp.Default
}

// SSIMProfile overrides the schedule message grammar for this link.
func (p *Peer) ssim() *ssim.Profile {
	if p.SSIMProfile != nil {
		return p.SSIMProfile
	}
	return ssim.Default
}

func (p *Peer) padis() *padis.Profile {
	if p.PadisProfile != nil {
		return p.PadisProfile
	}
	return padis.Default
}

// Sender hands an outbound message to a transport.
type Sender interface {
	Send(ctx context.Context, peer string, raw []byte) error
}

// MessageSender is a Sender that also takes the id that the message has in
// the log. A sender that sends a message again after a failure needs the
// id to write the outcome to the log: the router of the egress does.
type MessageSender interface {
	SendMessage(ctx context.Context, messageID, peer string, raw []byte) error
}

// SenderFunc adapts a function to Sender.
type SenderFunc func(ctx context.Context, peer string, raw []byte) error

func (f SenderFunc) Send(ctx context.Context, peer string, raw []byte) error {
	return f(ctx, peer, raw)
}

// Gateway is a message-processing node. One instance is a GDS; another,
// configured with a carrier identity and a Responder, is an airline system.
type Gateway struct {
	Identity Identity
	Store    store.Store
	Bus      *Bus
	Log      *slog.Logger
	Sender   Sender

	// Tariff, when set, prices every booking this node makes before it
	// sells: the fare basis goes on each segment, the amounts on the record
	// and later on the ticket coupons, and a class with no fare that may be
	// sold for the trip refuses the booking with the rule named.
	Tariff fare.Tariff
	// QuoteValidity is how long a fare quote stands: a booking that says
	// when its fare was quoted (BookingRequest.PricedAt) is priced as of
	// that moment while the quote is younger than this, and as of now when
	// it is older. Zero honours any quote not dated in the future, which
	// suits a seller that guarantees its quotes to ticketing; a node that
	// faces the public should set a day or less.
	QuoteValidity time.Duration
	// AcceptQuotes lets a booking carry the fare its seller priced
	// (BookingRequest.Quote) in place of this node's own pricing. A node
	// that sells for a shopping engine it trusts turns it on; a node that
	// faces callers it does not trust leaves it off and prices
	// everything itself.
	AcceptQuotes bool
	// Miles, when set, is the ticketed mileage between two points. Pricing
	// uses it to divide a through fare between the flights it covers, to
	// hold a routing to its mileage, and to measure an open jaw.
	Miles func(a, b string) int

	// Responder decides how to answer an inbound request. Nil means this node
	// does not answer requests, which is the right behaviour for a distribution
	// system that only originates them.
	Responder Responder
	// ThroughCheckIn is the departure-control system that accepts another
	// carrier's connecting passengers when a DCQCKI arrives; nil answers
	// every request as not supported. ThroughCheckInResponses hears the
	// answers to requests this node made.
	ThroughCheckIn          ThroughCheckInHandler
	ThroughCheckInResponses func(ctx context.Context, peer *Peer, res *iatci.CheckInResponse)
	// APIS hears advance passenger information lists sent to this node,
	// when it stands for a border control agency.
	APIS func(ctx context.Context, peer *Peer, list *paxlst.Message)
	// PNRGOV hears passenger name record pushes sent to this node, when it
	// stands for a state's passenger information unit.
	PNRGOV func(ctx context.Context, peer *Peer, push *padis.GovPush)

	// LocalClock places a station on its local clock: the offset from UTC
	// on a date, and whether the station is known. A schedule message in
	// UTC mode can only be applied to held segments, whose times are local,
	// through it; nil leaves a UTC retime as a queue task for an agent and
	// the segment times as they were, because moving a segment by the wrong
	// offset is worse than not moving it.
	LocalClock func(station string, date time.Time) (offset time.Duration, ok bool)

	// Now, when set, replaces the wall clock. Every timestamp this gateway
	// stamps -- records, events, messages, references -- comes through it, so
	// a simulation can drive time and a replay can pin it. Nil reads the wall.
	Now func() time.Time

	// Avail is what this node believes is sellable. Nil disables free sale,
	// and every segment is then requested -- correct, just slower.
	Avail *avail.Cache

	// Queues turns partner answers into work. Nil means this node keeps no
	// queues, which is right for a simulated carrier and wrong for a GDS.
	Queues *queue.Manager

	// Ground receives the airport-side traffic -- name lists, bag messages,
	// departure control output -- after it is filed. Nil files it and does
	// nothing, which is right for a distribution system; a carrier's node
	// points it at a departure control system.
	Ground Ground

	// ScheduleStatus makes a schedule message change the status of the
	// segments that it is about (accept.go). A confirmed segment of a
	// flight that is cancelled becomes UN, "unable, flight does not
	// operate", and a UN segment of a flight that is put back becomes TK.
	// A segment whose times change becomes TK with or without it. Unset, a
	// cancellation leaves the status as it is, and the task on the queue
	// is the only word of it.
	ScheduleStatus bool
	// ScheduleScanLimit caps how many affected bookings one schedule message
	// may queue. It is a blast-radius limit, not a search boundary: the
	// lookup behind it searches every record regardless. Zero uses
	// defaultScheduleScanLimit.
	ScheduleScanLimit int

	// Notify, when set, tells the passengers of each booking that a
	// schedule message touches: a cancellation, new times, or a cancelled
	// flight that is put back. The task for a person is queued as before.
	// Nil tells nobody, which is how a gateway was before pkg/notify.
	Notify *notify.Notifier

	// seq tracks the last channel sequence number seen per link, so a gap in a
	// partner's numbering is visible. It is in memory on purpose: a restart
	// loses the baseline, and inventing continuity across one would report a
	// gap that is really just this process not having been running.
	seqMu sync.Mutex
	seq   map[string]int

	locators *pnr.LocatorAllocator

	// awaited counts the ticket control requests that have no response
	// yet (awaited.go).
	awaited awaited

	// Relay makes the gateway forward messages addressed to peers other than
	// itself. It is off by default and should stay off unless the deployment is
	// meant to be a switch: a node that relays on behalf of anyone who can
	// reach it is an open relay, spending someone else's link budget under our
	// own originator address.
	Relay bool

	// MaxAddresses is the most addresses of 1 Type B message. A message
	// with more is refused and goes to nobody. 0 is typeb.MaxAddresses.
	// A switch sends a copy for each address of a message, so the count
	// is what 1 message of 1 sender makes the switch send.
	MaxAddresses int
	// MaxTypeBBytes and MaxAFTNBytes are the most bytes of 1 message of
	// each format. A larger message is refused before it is parsed. 0 is
	// DefaultMaxTypeBBytes and DefaultMaxAFTNBytes. The bound of a frame
	// on a link is for each format, and is much larger.
	MaxTypeBBytes int
	MaxAFTNBytes  int

	mu    sync.RWMutex
	peers map[string]*Peer
	// byCarrier routes an outbound message for a carrier to the link that
	// serves it.
	byCarrier map[string]*Peer
	// byAddress routes on the Type B address line, which is how a message with
	// several addressees reaches all of them.
	byAddress map[string]*Peer
	// byICAO routes AFTN addressees to the carrier whose designator they
	// carry; aftnPeer takes what nobody else claims.
	byICAO   map[string]*Peer
	aftnPeer *Peer
}

// New builds a gateway.
func New(id Identity, st store.Store, bus *Bus, log *slog.Logger, locatorSecret []byte) *Gateway {
	return &Gateway{
		Identity:  id,
		Store:     st,
		Bus:       bus,
		Log:       log,
		locators:  pnr.NewLocatorAllocator(locatorSecret),
		peers:     map[string]*Peer{},
		byCarrier: map[string]*Peer{},
		byAddress: map[string]*Peer{},
		byICAO:    map[string]*Peer{},
	}
}

// AddPeer registers a link.
func (g *Gateway) AddPeer(p *Peer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.peers[p.Name] = p
	if p.Carrier != "" {
		g.byCarrier[p.Carrier] = p
	}
	for _, a := range append([]string{p.TTYAddress}, p.Addresses...) {
		if a = normaliseAddress(a); a != "" {
			g.byAddress[a] = p
		}
	}
	if p.ICAO != "" {
		g.byICAO[normaliseAddress(p.ICAO)] = p
	}
	if p.AFTN {
		g.aftnPeer = p
	}
}

// normaliseAddress upper-cases and trims a TTY address for use as a map key.
func normaliseAddress(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// PeerByAddress resolves a Type B address to the link that serves it.
//
// An address a link registered explicitly wins. Failing that, the address
// goes to the link of the carrier whose designator it ends in: on the real
// network a carrier owns every address carrying its code -- reservations at
// head office, check-in and load control at each station -- and they all
// come down its circuit unless a handler has registered one of them as its
// own. That is what lets a reservations system address its own departure
// control at an outstation without a switch operator adding a route first.
func (g *Gateway) PeerByAddress(addr string) *Peer {
	g.mu.RLock()
	defer g.mu.RUnlock()
	a := normaliseAddress(addr)
	if p := g.byAddress[a]; p != nil {
		return p
	}
	if aftn.ValidIndicator(a) {
		// An AFTN addressee: location, three-letter designator, department.
		// The designator names the carrier; anything else is air traffic
		// services, which the AFTN link serves.
		if p := g.byICAO[a[4:7]]; p != nil {
			return p
		}
		return g.aftnPeer
	}
	if parsed, err := typeb.ParseAddress(a); err == nil && parsed.Carrier != "" {
		return g.byCarrier[parsed.Carrier]
	}
	return nil
}

// IsSelf reports whether an address belongs to this node, on either network.
func (g *Gateway) IsSelf(addr string) bool {
	a := normaliseAddress(addr)
	if a == "" {
		return false
	}
	return a == normaliseAddress(g.Identity.TTYAddress) ||
		(g.Identity.AFTNAddress != "" && a == normaliseAddress(g.Identity.AFTNAddress))
}

// Delivery is what happened to one addressee of a fanned-out message.
type Delivery struct {
	Address string `json:"address"`
	// Peer is the link the address resolved to, empty when it did not resolve.
	Peer string `json:"peer,omitempty"`
	// MessageID is the outbound log entry, empty when nothing was sent.
	MessageID string `json:"message_id,omitempty"`
	// Self reports that the address is this node, so the message terminates
	// here rather than being forwarded.
	Self bool `json:"self,omitempty"`
	// Err is why an addressee was not reached.
	Err string `json:"error,omitempty"`
	// Queued reports that the sender kept the message for a link that
	// did not take it, and sends it when the link does. Err then says why
	// it waits, and the addressee is not lost.
	Queued bool `json:"queued,omitempty"`
	// Repeat reports that the message names the address 2 times or more,
	// and that this is not a second copy: it is the delivery of the first.
	Repeat bool `json:"repeat,omitempty"`
}

// Fanout delivers one message to every address on its priority line.
//
// A Type B message may carry several addressees and the network is expected to
// deliver a copy to each. Routing on the configured peer name alone cannot do
// that: it can only ever reach the one link a message was handed to.
//
// The bytes are sent unchanged. Rewriting the address line per recipient would
// make each copy a different message from the one in the log, and the address
// line is part of what a partner may check.
func (g *Gateway) Fanout(ctx context.Context, tb *typeb.Message, raw []byte,
	kind, pnrID, correlationID string) []Delivery {
	out := make([]Delivery, 0, len(tb.Destinations))
	// A subscriber's link gets a copy per addressee, which is how the
	// network delivers: each address on the line is a delivery, and a
	// carrier's circuit with a department per address receives one for
	// each. A trunk is different: the switch at the other end fans out by
	// address itself, so it receives one copy for all the addressees it
	// serves. Sending a copy per address down a trunk multiplied a
	// five-address broadcast into twenty-five deliveries, and that is what
	// saturated it.
	sentOn := map[string]string{}
	// An address that the message names 2 times gets 1 copy. Until
	// v0.1.146 each repeat was a send: 1 message that named 1 address
	// 10,000 times made 10,000 sends to that subscriber's link.
	copyOf := map[string]int{}
	for _, d := range tb.Destinations {
		addr := d.String()
		if first, repeat := copyOf[normaliseAddress(addr)]; repeat {
			del := out[first]
			del.Repeat = true
			out = append(out, del)
			continue
		}
		copyOf[normaliseAddress(addr)] = len(out)
		switch {
		case g.IsSelf(addr):
			out = append(out, Delivery{Address: addr, Self: true})
			continue
		default:
		}
		peer := g.PeerByAddress(addr)
		if peer != nil && (peer.Via != "" || peer.Trunk) {
			if id, done := sentOn[linkOf(peer)]; done {
				out = append(out, Delivery{Address: addr, Peer: peer.Name, MessageID: id})
				continue
			}
		}
		if peer == nil {
			// Not routable here. Recorded rather than dropped: on a real
			// network this is the point where a message would go to the
			// switch's undeliverable queue for an operator to look at.
			out = append(out, Delivery{Address: addr, Err: "no link serves this address"})
			continue
		}
		id, err := g.Send(ctx, peer, raw, kind, pnrID, correlationID)
		del := Delivery{Address: addr, Peer: peer.Name, MessageID: id}
		if err != nil {
			del.Err, del.Queued = err.Error(), queued(err)
		}
		// A copy that waits for a trunk is the copy of each addressee
		// that the trunk serves, as a copy that went is.
		if (err == nil || del.Queued) && (peer.Via != "" || peer.Trunk) {
			sentOn[linkOf(peer)] = id
		}
		out = append(out, del)
	}
	return out
}

// linkOf is the link a peer's traffic leaves on: its own, or the one it
// is reached via.
func linkOf(p *Peer) string {
	if p.Via != "" {
		return p.Via
	}
	return p.Name
}

// Peer returns a configured peer by link name.
func (g *Gateway) Peer(name string) *Peer {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.peers[name]
}

// Peers returns every configured peer.
func (g *Gateway) Peers() []*Peer {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]*Peer, 0, len(g.peers))
	for _, p := range g.peers {
		out = append(out, p)
	}
	return out
}

// PeerForCarrier returns the link serving a carrier's segments.
func (g *Gateway) PeerForCarrier(carrier string) *Peer {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.byCarrier[carrier]
}

// Responder answers an inbound request. A carrier implements this to consult
// its inventory; a distribution system usually leaves it nil.
type Responder interface {
	// Decide returns a status code for each segment key on the record.
	Decide(ctx context.Context, p *pnr.PNR, peer *Peer) (map[string]string, error)
}

// Releaser is a Responder that also wants to know when a holding it granted
// is given back: an inbound cancellation turned a confirmed or waitlisted
// segment into XX. A seat inventory implements it so a cancelled seat sells
// again; a Responder that is not one is not told.
type Releaser interface {
	Release(ctx context.Context, s pnr.Segment, was string)
}

// IngestOptions parameterises a single inbound message.
type IngestOptions struct {
	// Transport names the ingress that accepted the message, for the audit
	// trail. Empty defaults to "link".
	Transport string
	// Remote describes where it came from: an address, a certificate subject,
	// or a file path.
	Remote string
	// FromFile marks a message read from a drop directory rather than a live
	// link, which permits leniencies that would be unsafe on relayed traffic.
	FromFile bool
	// HoldReply returns a generated reply in the Result instead of sending it
	// over the peer's egress. A partner posting over HTTP and waiting on the
	// response has no egress to receive a reply on, and attempting one would
	// queue an undeliverable message for a link that does not exist.
	HoldReply bool
}

// Result reports what processing a message did.
type Result struct {
	MessageID string
	PNRID     string
	Locator   string
	Status    store.Status
	Duplicate bool
	Changes   []string
	Replies   []string // ids of messages sent in response
	// Reply carries the generated response when HoldReply was set.
	Reply []byte
	Err   error
}

// NewMessageID mints an identifier for a message that will enter the pipeline
// later, so a spooled message keeps one identity from the moment it lands on
// disk through to the store.
func NewMessageID() string { return ulid.New() }

// trace publishes a pipeline step.
func (g *Gateway) trace(msgID, step, detail string) {
	g.Bus.Publish(EvTrace, map[string]any{
		"node": g.Identity.Name, "message_id": msgID, "step": step, "detail": detail,
	})
}

// Ingest is the inbound pipeline.
//
// The ordering here is the contract: capture, then classify, then decode, then
// deduplicate, then apply, then respond. Capture happens first and
// unconditionally so that nothing after it can lose the message.
func (g *Gateway) Ingest(ctx context.Context, peerName string, raw []byte) (*Result, error) {
	return g.IngestWith(ctx, peerName, raw, IngestOptions{})
}

// IngestWith is Ingest with per-message options.
func (g *Gateway) IngestWith(ctx context.Context, peerName string, raw []byte, opts IngestOptions) (*Result, error) {
	now := g.now()
	sum := sha256.Sum256(raw)

	peer := g.Peer(peerName)
	ctx, span := telemetry.Start(ctx, "jetway.ingest",
		telemetry.AttrPeer.String(peerName),
		telemetry.AttrDirection.String("in"),
		telemetry.AttrMessageSize.Int(len(raw)),
	)
	defer span.End()
	if peer == nil {
		// An unknown peer is a configuration problem, not a reason to drop
		// traffic. Capture it against a synthetic link and let an operator see
		// it in the dead letter queue.
		peer = &Peer{Name: peerName, Format: store.FormatUnknown}
	}

	transport := opts.Transport
	if transport == "" {
		transport = "link"
	}
	traceID, spanID := telemetry.IDs(ctx)
	msg := &store.Message{
		ID: ulid.NewAt(now), Direction: store.Inbound, At: now,
		Transport: transport, Peer: peerName, Format: store.FormatUnknown,
		Raw: raw, SHA256: hex.EncodeToString(sum[:]), Size: len(raw),
		Status:  store.StatusReceived,
		TraceID: traceID, SpanID: spanID,
	}
	if err := g.Store.AppendMessage(ctx, msg); err != nil {
		// Durability failed, so the message is not safe. Return the error and
		// let the transport decline to acknowledge; the peer will retransmit.
		return nil, fmt.Errorf("gateway: capture inbound: %w", err)
	}
	g.Bus.Publish(EvMessage, g.msgView(msg))
	g.trace(msg.ID, "captured", fmt.Sprintf("%d bytes from %s", len(raw), peerName))

	span.SetAttributes(telemetry.AttrMessageID.String(msg.ID),
		telemetry.AttrTransport.String(transport))

	res := &Result{MessageID: msg.ID}
	if err := g.process(ctx, peer, msg, res, opts); err != nil {
		msg.Status = store.StatusDLQ
		msg.Error = err.Error()
		res.Status = store.StatusDLQ
		res.Err = err
		g.Log.Error("message routed to dead letter queue",
			"id", msg.ID, "peer", peerName, "err", err)
		g.trace(msg.ID, "dlq", err.Error())
	}
	if uerr := g.Store.UpdateMessage(ctx, msg); uerr != nil {
		if errors.Is(uerr, store.ErrNotFound) {
			// A bounded ledger trimmed the message between capture and
			// outcome, which sustained load makes routine. The ledger chose
			// to forget it; there is nothing left to record and nothing
			// wrong -- and on a busy switch this once logged as an error
			// thousands of times a minute, a real cost all by itself.
			g.Log.Debug("message evicted before its outcome", "id", msg.ID)
		} else {
			g.Log.Error("failed to record message outcome", "id", msg.ID, "err", uerr)
		}
	}
	// The shape of what arrived, on the span that carried it: format, kind,
	// outcome and how many diagnostics the decoder raised. A dialect problem
	// becomes a count here well before it becomes a support ticket.
	span.SetAttributes(
		telemetry.AttrFormat.String(string(msg.Format)),
		telemetry.AttrMessageKind.String(msg.Kind),
		telemetry.AttrStatus.String(string(msg.Status)),
		telemetry.AttrDiagnostics.Int(len(msg.Diagnostics)),
		telemetry.AttrDuplicate.Bool(res.Duplicate),
	)
	if msg.PNRID != "" {
		span.SetAttributes(telemetry.AttrRecordID.String(msg.PNRID),
			telemetry.AttrLocator.String(res.Locator))
	}
	if res.Err != nil {
		telemetry.Fail(span, res.Err)
	}
	g.Bus.Publish(EvMessage, g.msgView(msg))
	return res, nil
}

// process decodes and applies a captured message.
func (g *Gateway) process(ctx context.Context, peer *Peer, msg *store.Message, res *Result, opts IngestOptions) error {
	dec, err := g.decode(peer, msg, opts)
	if err != nil {
		return err
	}
	msg.Format = dec.Format
	msg.Kind = dec.Kind
	msg.DedupKey = dec.DedupKey
	msg.PossibleDuplicate = dec.PossibleDuplicate
	g.checkSequence(peer, msg, dec)
	msg.Diagnostics = dec.Diagnostics
	msg.Status = store.StatusDecoded
	g.trace(msg.ID, "decoded", string(dec.Format)+" "+dec.Kind)
	if dec.Unreadable != "" {
		return fmt.Errorf("gateway: %s not readable: %s", dec.Kind, dec.Unreadable)
	}

	// A retransmission is normal on a store-and-forward link. Record it, then
	// decline to apply it: applying a sell twice books two seats.
	if dec.DedupKey != "" {
		if prev, seen, err := g.Store.FindByDedupKey(ctx, peer.Name, dec.DedupKey); err == nil && seen && prev != msg.ID {
			msg.Status = store.StatusRejected
			msg.CorrelationID = prev
			res.Duplicate = true
			res.Status = store.StatusRejected
			// A repeat the sender flagged PDM is the store-and-forward network
			// behaving as designed. An unflagged one means the sender believes
			// this is a new instruction, so say so differently: the bytes are
			// suppressed either way, but only one of them is a divergence.
			if dec.PossibleDuplicate {
				msg.Error = "retransmission of " + prev + ", marked PDM by the sender"
				g.trace(msg.ID, "duplicate", "sender marked PDM; already processed as "+prev)
			} else {
				msg.Error = "duplicate of " + prev + ", not marked PDM"
				g.trace(msg.ID, "duplicate", "already processed as "+prev+" and not marked PDM")
			}
			return nil
		}
	}

	if dec.Test {
		msg.Status = store.StatusRejected
		msg.Error = "test interchange refused on a production link"
		res.Status = store.StatusRejected
		g.trace(msg.ID, "rejected", "test indicator set")
		return nil
	}

	// The words of a carrier come from a link that speaks for it. The
	// check is before the relay: the switch is the node that knows which
	// link a message came on, and a node behind it does not.
	// The whole message is refused when 1 of its carriers is not the
	// link's: a message is applied whole or not at all.
	for _, w := range append(spokenFor(dec), saidOnANetwork(peer, dec)...) {
		if peer.speaksFor(w.carrier) {
			continue
		}
		metrics.Counter("jetway_spoke_for_refused_total", "messages refused because their link does not speak for the carrier that they speak as",
			metrics.Labels{"peer": peer.Name})
		g.Log.Warn("a link spoke for a carrier that it may not speak for: the message is refused",
			"link", peer.Name, "carrier", w.carrier, "what", w.what, "message", msg.ID)
		return fmt.Errorf("gateway: the link %s does not speak for the carrier %s: its %s is refused", peer.Name, w.carrier, w.what)
	}

	// Transit traffic: addresses on this message that belong to other links.
	if g.Relay && dec.TypeB != nil && len(dec.TypeB.Destinations) > 0 {
		if done := g.relay(ctx, peer, msg, dec, res); done {
			return nil
		}
	}
	if g.Relay && dec.AFTN != nil {
		if done := g.relayAFTN(ctx, peer, msg, dec, res); done {
			return nil
		}
	}
	if g.Relay && dec.Interchange != nil {
		if done := g.relayEDIFACT(ctx, peer, msg, dec, res); done {
			return nil
		}
	}

	if dec.TicketControl != nil {
		return g.applyTicketControl(ctx, peer, msg, dec, res)
	}
	if dec.ThroughCheckIn != nil {
		return g.applyThroughCheckIn(ctx, peer, msg, dec, res)
	}
	if dec.ThroughCheckInResponse != nil {
		return g.applyThroughCheckInResponse(ctx, peer, msg, dec, res)
	}
	if dec.PAXLST != nil {
		return g.applyPAXLST(ctx, peer, msg, dec, res)
	}
	if dec.PNRGOV != nil {
		return g.applyPNRGOV(ctx, peer, msg, dec, res)
	}

	// A partner telling us what they made of something we sent.
	if dec.CONTRL != nil {
		return g.applyCONTRL(ctx, peer, msg, dec, res)
	}

	// Report on the syntax before acting on the content: the two are separate
	// answers, and a partner is owed the first even when the second fails.
	g.sendCONTRL(ctx, peer, msg, dec)

	if dec.Schedule != nil {
		return g.applySchedule(ctx, peer, msg, dec, res)
	}

	if dec.AVS != nil {
		return g.applyAvailability(ctx, msg, dec, res)
	}

	// A movement message needs no application here yet: it touches no record
	// and no cache. Marking it applied keeps it out of the dead letter view,
	// and publishing it puts it on the bus, which is where an operations
	// display -- the simulator's globe first among them -- watches from.
	if dec.Movement != nil {
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		g.trace(msg.ID, "movement", dec.Kind)
		g.publishMovement(msg, dec)
		return nil
	}

	// A name list is for an airport, a bag message is about a bag, and
	// departure control output is about a flight that has closed; none
	// touches a record here. Filing them applied keeps them out of the dead
	// letter view and on the ledger; the Ground seam is where a departure
	// control or sortation system reads them.
	var origin typeb.Address
	if dec.TypeB != nil {
		origin = dec.TypeB.Origin
	}
	if dec.NameList != nil {
		return g.toGround(ctx, msg, res, "name_list", func() error {
			return g.Ground.NameList(ctx, dec.NameList, origin)
		})
	}
	if dec.Baggage != nil {
		return g.toGround(ctx, msg, res, "baggage", func() error {
			return g.Ground.Baggage(ctx, dec.Baggage, origin)
		})
	}
	// A bag office's tracing file. Only a Ground that runs a bag office
	// hears it; for anyone else the file is filed like other ground text.
	if dec.Tracing != nil {
		if r, ok := g.Ground.(TracingReceiver); ok && g.Ground != nil {
			return g.toGround(ctx, msg, res, "tracing", func() error {
				return r.Tracing(ctx, dec.Tracing, origin)
			})
		}
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		g.trace(msg.ID, "tracing", "tracing file filed")
		return nil
	}
	if dec.Departure != nil {
		return g.toGround(ctx, msg, res, "departure", func() error {
			return g.Ground.Departure(ctx, dec.Departure, origin)
		})
	}
	// An aircraft's datalink report, forwarded by the provider: about an
	// airframe's day, not a booking.
	if dec.OOOI != nil {
		return g.toGround(ctx, msg, res, "datalink", func() error {
			return g.Ground.Datalink(ctx, dec.OOOI, origin)
		})
	}
	// Air traffic services traffic: a flight plan, a departure, an arrival.
	// It touches no record and no cache; the Ground seam is where an
	// operations system or an ANSP reads it.
	if dec.ATS != nil {
		return g.toGround(ctx, msg, res, "ats", func() error {
			return g.Ground.ATS(ctx, dec.ATS, dec.AFTN)
		})
	}
	// Flow management: a slot for one of the carrier's flights. Only an
	// operations centre that says it listens hears it; for anyone else
	// the message is filed like other network text.
	if dec.ATFM != nil {
		if r, ok := g.Ground.(ATFMReceiver); ok && g.Ground != nil {
			return g.toGround(ctx, msg, res, "atfm", func() error {
				return r.ATFM(ctx, dec.ATFM, dec.AFTN)
			})
		}
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		g.trace(msg.ID, "atfm", "slot message filed")
		return nil
	}
	// An advisory of the FAA's command centre. Only an operations centre
	// that says it listens hears it. For each other node the advisory is
	// filed.
	if dec.Advisory != nil {
		if r, ok := g.Ground.(AdvisoryReceiver); ok && g.Ground != nil {
			return g.toGround(ctx, msg, res, "tfm", func() error {
				return r.Advisory(ctx, dec.Advisory, dec.AFTN)
			})
		}
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		g.trace(msg.ID, "tfm", "advisory filed")
		return nil
	}
	if dec.AFTN != nil {
		// Free text on the aeronautical network: filed, and that is all.
		msg.Status = store.StatusApplied
		res.Status = store.StatusApplied
		g.trace(msg.ID, "aftn", "free text filed")
		return nil
	}
	return g.apply(ctx, peer, msg, dec, res, opts)
}

// publishMovement puts a decoded movement on the bus. The apply path uses it
// for traffic addressed here; the relay uses it for traffic in transit,
// because a network's switch is where an operations display actually watches
// the sky from -- it sees every movement, whoever it was addressed to.
func (g *Gateway) publishMovement(msg *store.Message, dec *decoded) {
	ev := map[string]any{
		"node": g.Identity.Name, "message_id": msg.ID,
		"kind": string(dec.Movement.Kind), "flight": dec.Movement.Flight,
		"day": dec.Movement.Day, "registration": dec.Movement.Registration,
		"station": dec.Movement.Station,
	}
	// A diversion's whole content is where the aircraft is going instead,
	// so the event carries it; an observer that only heard "DIV" would
	// know something happened and not what.
	if ea := dec.Movement.EA; ea != nil {
		ev["ea_airport"] = ea.Airport
		ev["ea_time"] = ea.Time
	}
	g.Bus.Publish(EvMovement, ev)
}

// relayEDIFACT forwards an interchange to the peer its UNB recipient names,
// and reports whether it was pure transit.
//
// EDIFACT is point-to-point where Type B broadcasts: one recipient, named in
// the envelope rather than on an address line. The switch matches it against
// the carrier designator its peers are registered under. Nothing is ever sent
// back down the link it arrived on, and an interchange for a recipient this
// switch does not know goes to undeliverable loudly -- a message switch that
// quietly ate traffic for unknown subscribers would be the worst version of
// itself.
//
// A transit interchange is not acknowledged here. CONTRL is a conversation
// between the endpoints; the network's job is carriage, and an ack from the
// middle would tell the sender their partner had received something the
// partner may never receive.
func (g *Gateway) relayEDIFACT(ctx context.Context, from *Peer, msg *store.Message, dec *decoded, res *Result) bool {
	recipient := dec.Interchange.Recipient().ID
	if recipient == "" || recipient == g.Identity.Designator {
		return false
	}
	to := g.PeerForCarrier(recipient)
	if to == nil {
		to = g.Peer(recipient)
	}

	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	switch {
	case to == nil:
		msg.Status = store.StatusUndeliverable
		msg.Error = "interchange for " + recipient + ", who is not on this switch"
		res.Status = store.StatusUndeliverable
		g.trace(msg.ID, "relay", "no subscriber "+recipient)
	case to.Name == from.Name:
		// Addressed to its own sender's link. Never send it back.
		msg.Status = store.StatusUndeliverable
		msg.Error = "interchange for " + recipient + " arrived on that subscriber's own link"
		res.Status = store.StatusUndeliverable
		g.trace(msg.ID, "relay", "refusing to bounce "+recipient+" traffic back at them")
	default:
		id, err := g.Send(ctx, to, msg.Raw, "relay/"+dec.Kind, "", msg.ID)
		switch {
		case err != nil && !queued(err):
			msg.Status = store.StatusUndeliverable
			msg.Error = "could not forward to " + recipient + ": " + err.Error()
			res.Status = store.StatusUndeliverable
			g.trace(msg.ID, "relay", recipient+": "+err.Error())
		case err != nil:
			// The sender has the copy and sends it when the link takes
			// it. The line of the copy in the log has the outcome.
			res.Replies = append(res.Replies, id)
			g.trace(msg.ID, "relay", recipient+": "+err.Error())
		default:
			res.Replies = append(res.Replies, id)
			g.trace(msg.ID, "relay", "forwarded to "+recipient)
		}
	}
	return true
}

// relay forwards a message to the addressees that are not this node, and
// reports whether the message was pure transit and so needs no further
// processing here.
//
// The address that matters most is the one we skip. Forwarding a message to
// the address it came from sends it straight back to its sender, and on a
// store-and-forward network that is a loop that survives restarts. Other
// addresses served by the arrival link are delivered down it: a carrier's
// reservations system telling its own check-in at an outstation about a
// departure sends down the same circuit it arrived on, and that is not a
// loop, it is the network doing its job.
func (g *Gateway) relay(ctx context.Context, from *Peer, msg *store.Message, dec *decoded, res *Result) bool {
	forUs := false
	var onward []typeb.Address
	reflected := 0
	origin := normaliseAddress(dec.TypeB.Origin.String())
	for _, d := range dec.TypeB.Destinations {
		addr := d.String()
		if g.IsSelf(addr) {
			forUs = true
			continue
		}
		if normaliseAddress(addr) == origin {
			// Wherever the origin's link is from here -- the arrival link,
			// or another switch across a trunk -- a message is not carried
			// back to the address it came from. Across a trunk that copy
			// would come back to the sender's own switch, which would
			// deliver it to them: a loop of one bounce, but a bounce.
			g.trace(msg.ID, "relay", "skipping "+addr+": it is the message's own origin")
			reflected++
			continue
		}
		if p := g.PeerByAddress(addr); p != nil && from.Trunk && linkOf(p) == from.Name {
			// The other switch serves this addressee and has already
			// delivered to it: the message came here down that trunk.
			// Sending it back would have the other switch relay it here
			// again, for ever.
			g.trace(msg.ID, "relay", "skipping "+addr+": served by the switch this arrived from")
			reflected++
			continue
		}
		if p := g.PeerByAddress(addr); p != nil && p.Name == from.Name {
			if normaliseAddress(addr) == origin {
				// Addressed back to where it came from. Never reflect it.
				// Only the origin counts: a carrier's check-in writing to
				// its own reservations address is two desks on one circuit,
				// not a loop, even though reservations is the link's
				// principal address.
				g.trace(msg.ID, "relay", "skipping "+addr+": it is the address this arrived from")
				reflected++
				continue
			}
			g.trace(msg.ID, "relay", addr+" is another address on the arrival link; delivering back down it")
		}
		onward = append(onward, d)
	}
	if len(onward) == 0 {
		if !forUs && reflected > 0 {
			// Every addressee was the sender. There is nobody to give this
			// to, and treating it as ours would invent a record from a
			// message that was never for us.
			msg.Status = store.StatusUndeliverable
			msg.Error = "addressed only to its own origin"
			res.Status = store.StatusUndeliverable
			return true
		}
		return false
	}

	fan := *dec.TypeB
	fan.Destinations = onward
	// A relayed copy keeps the kind of what it carries -- relay/PNL/BA0117 --
	// so an instrument counting traffic by class sees a forwarded name list
	// as a name list, not as "relay". It was filed as bare "relay" once,
	// and every ground-story message crossing the switch was counted as
	// reservations traffic on its way out.
	deliveries := g.Fanout(ctx, &fan, msg.Raw, "relay/"+dec.Kind, "", msg.ID)
	sent := 0
	for _, d := range deliveries {
		if d.Queued {
			// The sender has the copy and sends it when the link takes
			// it: the addressee is served, and the line of the copy in
			// the log has the outcome.
			g.trace(msg.ID, "relay", d.Address+": "+d.Err)
		}
		if (d.Err == "" || d.Queued) && d.MessageID != "" {
			sent++
			res.Replies = append(res.Replies, d.MessageID)
			continue
		}
		g.trace(msg.ID, "relay", d.Address+": "+d.Err)
	}
	g.trace(msg.ID, "relay", fmt.Sprintf("forwarded to %d of %d addressees", sent, len(onward)))

	if forUs {
		// We are an addressee too, so the message is ours to apply as well.
		return false
	}
	if dec.Movement != nil {
		// A movement in transit is still a movement: the switch is where an
		// operations display watches the whole sky from.
		g.publishMovement(msg, dec)
	}
	// Pure transit. Nothing here to apply, and inventing a record from a
	// message addressed to somebody else would be worse than doing nothing.
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	if sent == 0 {
		msg.Status = store.StatusUndeliverable
		msg.Error = "addressed elsewhere and no addressee could be routed"
		res.Status = store.StatusUndeliverable
	}
	return true
}

// relayAFTN forwards an AFTN message to the links its addressees belong to,
// by the same rules as Type B relay: never back to the origin, everything
// else to whoever serves the indicator.
func (g *Gateway) relayAFTN(ctx context.Context, from *Peer, msg *store.Message, dec *decoded, res *Result) bool {
	forUs := false
	var onward []string
	origin := normaliseAddress(dec.AFTN.Originator)
	for _, a := range dec.AFTN.Addressees {
		if g.IsSelf(a) {
			forUs = true
			continue
		}
		if normaliseAddress(a) == origin {
			g.trace(msg.ID, "relay", "skipping "+a+": it is the originator")
			continue
		}
		onward = append(onward, a)
	}
	if len(onward) == 0 {
		return false
	}
	sent := 0
	for _, a := range onward {
		peer := g.PeerByAddress(a)
		if peer == nil {
			g.trace(msg.ID, "relay", a+": no link serves this indicator")
			continue
		}
		if peer.Name == from.Name && normaliseAddress(a) == normaliseAddress(from.TTYAddress) {
			continue
		}
		if from.Trunk && linkOf(peer) == from.Name {
			// The switch at the other end of the trunk serves this
			// addressee, and has delivered to it or does not know it. An
			// addressee that no carrier claims goes to the link marked
			// aftn: until v0.1.146 also when the message came down that
			// link from another switch, and 2 switches that each marked
			// the trunk to the other sent 1 message between them without
			// end. A link that is no trunk can have 2 units behind it, a
			// tower and a flow manager on 1 circuit, and a message from 1
			// to the other goes back down it, as before.
			g.trace(msg.ID, "relay", "skipping "+a+": served by the switch this arrived from")
			continue
		}
		if _, err := g.Send(ctx, peer, msg.Raw, "relay/"+dec.Kind, "", msg.ID); err != nil {
			g.trace(msg.ID, "relay", a+": "+err.Error())
			if !queued(err) {
				continue
			}
			// The sender has the message and sends it when the link
			// takes it: it is forwarded, and its own line of the log has
			// the outcome.
		}
		sent++
	}
	g.trace(msg.ID, "relay", fmt.Sprintf("forwarded to %d of %d addressees", sent, len(onward)))
	if forUs {
		return false
	}
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	if sent == 0 {
		msg.Status = store.StatusUndeliverable
		msg.Error = "addressed elsewhere and no addressee could be routed"
		res.Status = store.StatusUndeliverable
	}
	return true
}

// applyAvailability folds an availability message into the cache.
//
// Availability messages touch no booking, so they never reach the record path.
// Treating them as a PNR update would create a record per broadcast.
func (g *Gateway) applyAvailability(ctx context.Context, msg *store.Message, dec *decoded, res *Result) error {
	if g.Avail == nil {
		msg.Status = store.StatusRejected
		msg.Error = "this node holds no availability cache"
		res.Status = store.StatusRejected
		return nil
	}
	applied, superseded := 0, 0
	for _, e := range dec.AVS.Entries {
		if g.Avail.Put(e) {
			applied++
			res.Changes = append(res.Changes, "availability: "+e.String())
		} else {
			superseded++
		}
	}
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	g.trace(msg.ID, "availability", fmt.Sprintf("%d applied, %d superseded", applied, superseded))
	g.Bus.Publish(EvAvail, map[string]any{
		"node": g.Identity.Designator, "applied": applied, "superseded": superseded,
		"held": g.Avail.Len(),
	})
	return nil
}

// apply folds a decoded message into a record, retrying on a version conflict.
func (g *Gateway) apply(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded, res *Result, opts IngestOptions) error {
	// A partner that divided its booking is not asking for seats: the
	// record here is divided the same way (divide.go).
	if isDivide(dec) {
		return g.applyDivide(ctx, peer, msg, dec, res)
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, existing, err := g.resolveRecord(ctx, dec)
		if err != nil {
			return err
		}
		expected := rec.Version
		// Snapshot before applying: a placement is driven by what changed, not
		// by what the record happens to say afterwards. Without this, any later
		// message touching a confirmed record would re-raise the confirmation.
		before := segmentStatuses(rec)
		from, hadTickets := senderOf(peer, dec), len(rec.Tickets)
		_, hadLocator := rec.LocatorFor(from)
		changes := dec.applyTo(rec, peer, msg.At)
		rec.UpdatedAt = msg.At

		events := make([]store.Event, 0, len(changes))
		for _, c := range changes {
			events = append(events, store.Event{
				Type: c.Op, Detail: c.Detail, MessageID: msg.ID,
				Actor: peer.Name, At: msg.At,
			})
			res.Changes = append(res.Changes, c.Op+": "+c.Detail)
		}

		if existing {
			err = g.Store.UpdatePNR(ctx, rec, expected, events)
		} else {
			rec.CreatedAt = msg.At
			if rec.RecordLocator == "" {
				if rec.RecordLocator, err = g.newLocator(ctx); err != nil {
					return err
				}
			}
			err = g.Store.CreatePNR(ctx, rec, events)
		}
		switch {
		case err == nil:
			msg.PNRID = rec.ID
			msg.Status = store.StatusApplied
			res.PNRID = rec.ID
			res.Locator = rec.RecordLocator
			res.Status = store.StatusApplied
			g.Bus.Publish(EvPNR, g.pnrView(rec))
			g.trace(msg.ID, "applied", fmt.Sprintf("%s v%d, %d change(s)",
				rec.RecordLocator, rec.Version, len(changes)))
			g.releaseCancelled(ctx, rec, before)
			g.enqueueStatusChanges(ctx, rec, before, msg)
			g.reCancelAfterLateConfirmation(ctx, peer, rec, changes, msg)
			g.adviseAfter(ctx, rec, hadTickets, before, hadLocator, from)
			return g.respond(ctx, peer, msg, dec, rec, res, opts)

		case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrDuplicate):
			// Another writer got there first. Re-read and reapply: the message
			// is still valid, it just needs to land on the newer state.
			lastErr = err
			g.trace(msg.ID, "retry", "record changed underneath us, reapplying")
			continue

		default:
			return fmt.Errorf("gateway: persist record: %w", err)
		}
	}
	return fmt.Errorf("gateway: gave up applying after %d attempts: %w", maxAttempts, lastErr)
}

// reCancelAfterLateConfirmation answers a confirmation that crossed a
// cancellation on the network. The apply layer kept the segment dead and
// named the change; here the partner is told again -- their reply proves
// they are still holding seats this record no longer wants -- and the
// divergence is queued so a person can see the network reordered itself.
func (g *Gateway) reCancelAfterLateConfirmation(ctx context.Context, peer *Peer,
	rec *pnr.PNR, changes []change, msg *store.Message) {

	late := false
	for _, c := range changes {
		if c.Op == "late_confirmation_ignored" {
			late = true
		}
	}
	if !late || peer.Carrier == "" {
		return
	}
	var refs []int
	for _, seg := range rec.Segments {
		if seg.Carrier == peer.Carrier && seg.Status == "XX" {
			refs = append(refs, seg.Ref)
		}
	}
	m, err := g.buildCancel(rec, peer.Carrier, refs)
	if err != nil {
		g.Log.Error("could not re-cancel after a late confirmation",
			"locator", rec.RecordLocator, "carrier", peer.Carrier, "err", err)
		g.queueCancelDivergence(ctx, rec, peer.Carrier, err, "late-confirmation")
		return
	}
	if _, err := g.SendKeyed(ctx, m.peer, m.raw, m.kind, rec.ID, msg.ID, m.key); err != nil {
		g.queueCancelDivergence(ctx, rec, peer.Carrier, err, "late-confirmation")
		return
	}
	g.Log.Info("re-sent a cancellation after a late confirmation",
		"locator", rec.RecordLocator, "carrier", peer.Carrier)
	if g.Queues != nil {
		if _, qerr := g.Queues.Place(ctx, &store.QueueItem{
			Queue: store.QueueDivergence, PNRID: rec.ID, Locator: rec.RecordLocator,
			Code:     "late_confirmation_" + peer.Carrier,
			Reason:   peer.Carrier + " confirmed a cancelled segment; the cancellation was re-sent",
			PlacedBy: "late-confirmation",
		}); qerr != nil {
			g.Log.Error("could not queue the late-confirmation divergence",
				"locator", rec.RecordLocator, "err", qerr)
		}
	}
}

// resolveRecord finds the record a message refers to, or returns a new one.
func (g *Gateway) resolveRecord(ctx context.Context, dec *decoded) (*pnr.PNR, bool, error) {
	for _, loc := range dec.Locators {
		if loc == "" {
			continue
		}
		rec, err := g.Store.GetPNR(ctx, loc)
		if err == nil {
			return rec, true, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, false, err
		}
	}
	// None of the names on the message are ours -- but a partner names
	// bookings by their own locator, and our copy may carry theirs as an
	// external reference. A cancellation can arrive before the reply that
	// would have taught the sender our locator; refusing it because the name
	// on it is the sender's own was this network's biggest source of dead
	// letters. Only messages that amend may resolve this way -- a message
	// allowed to create must create rather than adopt a lookalike -- the
	// fallback runs only after every plain lookup missed, and the search is
	// scoped to the sending peer where the link names one, because two
	// partners' locator values may collide.
	if !dec.CreatesRecord {
		owner := ""
		if dec.peer != nil {
			owner = dec.peer.Carrier
		}
		for _, loc := range dec.Locators {
			if loc == "" {
				continue
			}
			if rec, err := g.Store.FindPNRByExternalLocator(ctx, owner, loc); err == nil && rec != nil {
				return rec, true, nil
			}
		}
	}
	// A message that answers or amends an existing booking must never be
	// allowed to invent one. Silently creating a record here would turn a
	// locator mismatch -- a real and consequential divergence with a partner --
	// into a phantom booking nobody is watching. Refusing sends it to the dead
	// letter queue instead, where it is visible.
	if !dec.CreatesRecord {
		return nil, false, fmt.Errorf(
			"gateway: %s refers to record locator(s) %v that this system does not hold",
			dec.Kind, dec.Locators)
	}
	return &pnr.PNR{Status: pnr.StatusOpen}, false, nil
}

func (g *Gateway) newLocator(ctx context.Context) (string, error) {
	n, err := g.Store.NextLocatorCounter(ctx)
	if err != nil {
		return "", fmt.Errorf("gateway: allocate locator: %w", err)
	}
	return g.locators.Allocate(n), nil
}

// now reads the clock through the seam.
func (g *Gateway) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now().UTC()
}

// respond generates and sends a reply when the message requires one.
func (g *Gateway) respond(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded, rec *pnr.PNR, res *Result, opts IngestOptions) error {
	if g.Responder == nil || !dec.NeedsReply {
		return nil
	}
	outcomes, err := g.Responder.Decide(ctx, rec, peer)
	if err != nil {
		return fmt.Errorf("gateway: decide response: %w", err)
	}

	// Record our own decision on our copy before answering, so our state and
	// the answer we give can never disagree.
	events := make([]store.Event, 0, len(outcomes))
	for i := range rec.Segments {
		s := &rec.Segments[i]
		code, ok := outcomes[s.Key()]
		if !ok {
			continue
		}
		if h, isReply := airimp.ReplyTo(airimp.ActionCode(code)); isReply && h != "" {
			s.Status = string(h)
		} else {
			s.Status = code
		}
		events = append(events, store.Event{
			Type: "decided", Detail: s.Describe() + " -> " + code,
			MessageID: msg.ID, Actor: g.Identity.Name, At: msg.At,
		})
	}
	expected := rec.Version
	rec.Recompute()
	rec.UpdatedAt = g.now()
	if err := g.Store.UpdatePNR(ctx, rec, expected, events); err != nil {
		return fmt.Errorf("gateway: record decision: %w", err)
	}
	g.Bus.Publish(EvPNR, g.pnrView(rec))

	raw, kind, key, err := g.buildReply(peer, dec, rec, outcomes)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	if opts.HoldReply {
		// The reply travels back in the same exchange, so record it as sent
		// without handing it to a transport there is no session for.
		outID, err := g.record(ctx, peer, raw, kind, rec.ID, msg.ID, store.StatusSent)
		if err != nil {
			return err
		}
		res.Replies = append(res.Replies, outID)
		res.Reply = raw
		g.trace(msg.ID, "replied inline", kind)
		return nil
	}
	outID, err := g.SendKeyed(ctx, peer, raw, kind, rec.ID, msg.ID, key)
	if err != nil {
		return err
	}
	res.Replies = append(res.Replies, outID)
	g.trace(msg.ID, "replied", kind)
	return nil
}

func (g *Gateway) buildReply(peer *Peer, dec *decoded, rec *pnr.PNR, outcomes map[string]string) ([]byte, string, string, error) {
	switch dec.Format {
	case store.FormatTypeB:
		codes := map[string]airimp.ActionCode{}
		for k, v := range outcomes {
			codes[airimpKey(k)] = airimp.ActionCode(v)
		}
		text := airimp.BuildReply(dec.Airimp, codes, rec, g.Identity.Designator)
		if text == "" {
			return nil, "", "", nil
		}
		out := &typeb.Message{
			Priority:     "QU",
			Destinations: []typeb.Address{dec.ReplyTo},
			Origin:       mustAddress(g.Identity.TTYAddress),
			OriginTime:   g.nowOriginTime(),
			Text:         text,
		}
		raw, err := out.Encode(typeb.EncodeOptions{Charset: typeb.CharsetITA2, CRLF: true})
		return raw, "AIRIMP/reply", "", err

	case store.FormatEDIFACT:
		ref := g.nextControlRef()
		ic, err := padis.BuildPAORES(dec.Edifact, rec, outcomes, rec.RecordLocator,
			g.Identity.Designator, padis.BuildOptions{
				Sender:     edifact.Party{ID: g.Identity.Designator, Qualifier: "ZZ"},
				Recipient:  edifact.Party{ID: dec.EdifactSender, Qualifier: "ZZ"},
				ControlRef: ref,
				MessageRef: "1",
			})
		if err != nil {
			return nil, "", "", err
		}
		raw, err := ic.Encode(edifact.EncodeOptions{SegmentPerLine: true})
		return raw, padis.MsgPAORES, "unb:" + ref, err
	}
	return nil, "", "", nil
}

// record writes an outbound message to the log without transmitting it.
func (g *Gateway) record(ctx context.Context, peer *Peer, raw []byte, kind, pnrID, correlationID string, st store.Status) (string, error) {
	now := g.now()
	sum := sha256.Sum256(raw)
	out := &store.Message{
		ID: ulid.NewAt(now), Direction: store.Outbound, At: now,
		Transport: "link", Peer: peer.Name, Format: peer.Format, Kind: kind,
		Raw: raw, SHA256: hex.EncodeToString(sum[:]), Size: len(raw),
		Status: st, PNRID: pnrID, CorrelationID: correlationID,
	}
	if err := g.Store.AppendMessage(ctx, out); err != nil {
		return "", fmt.Errorf("gateway: capture outbound: %w", err)
	}
	g.Bus.Publish(EvMessage, g.msgView(out))
	return out.ID, nil
}

// Send records and transmits an outbound message.
//
// Capture precedes transmission for the same reason it does inbound: a message
// that went out must be in the log even if recording what happened to it fails.
func (g *Gateway) Send(ctx context.Context, peer *Peer, raw []byte, kind, pnrID, correlationID string) (string, error) {
	return g.SendKeyed(ctx, peer, raw, kind, pnrID, correlationID, "")
}

// SendKeyed is Send with an application-level key recorded against the message.
//
// For EDIFACT the key is the interchange control reference, which is what a
// partner's CONTRL quotes back. Without it an acknowledgement has nothing to
// match against and can only be filed as a divergence.
func (g *Gateway) SendKeyed(ctx context.Context, peer *Peer, raw []byte, kind, pnrID, correlationID, key string) (string, error) {
	ctx, span := telemetry.Start(ctx, "jetway.send",
		telemetry.AttrPeer.String(peer.Name),
		telemetry.AttrCarrier.String(peer.Carrier),
		telemetry.AttrFormat.String(string(peer.Format)),
		telemetry.AttrMessageKind.String(kind),
		telemetry.AttrMessageSize.Int(len(raw)),
		telemetry.AttrDirection.String("out"),
	)
	defer span.End()

	now := g.now()
	sum := sha256.Sum256(raw)
	traceID, spanID := telemetry.IDs(ctx)
	out := &store.Message{
		ID: ulid.NewAt(now), Direction: store.Outbound, At: now,
		Transport: "link", Peer: peer.Name, Format: peer.Format, Kind: kind,
		Raw: raw, SHA256: hex.EncodeToString(sum[:]), Size: len(raw),
		Status: store.StatusSent, PNRID: pnrID, CorrelationID: correlationID,
		DedupKey: key, TraceID: traceID, SpanID: spanID,
	}
	if err := g.Store.AppendMessage(ctx, out); err != nil {
		return "", fmt.Errorf("gateway: capture outbound: %w", err)
	}
	if err := g.transmit(ctx, out.ID, peer.Name, raw); err != nil {
		telemetry.Fail(span, err)
		out.Status = store.StatusUndeliverable
		out.Error = err.Error()
		if uerr := g.Store.UpdateMessage(ctx, out); uerr != nil {
			g.Log.Error("failed to record send failure", "id", out.ID, "err", uerr)
		}
		g.Bus.Publish(EvMessage, g.msgView(out))
		return out.ID, fmt.Errorf("gateway: send to %s: %w", peer.Name, err)
	}
	g.Bus.Publish(EvMessage, g.msgView(out))
	return out.ID, nil
}

// queued reports whether the error of a send says that the sender kept the
// message and sends it later (egress.Queued is the same question).
func queued(err error) bool {
	var q interface{ Queued() bool }
	return errors.As(err, &q) && q.Queued()
}

// transmit hands a message of the log to the sender, with its id when the
// sender takes one.
//
// Until v0.1.139 the gateway gave the router no id. A message whose first
// send failed was undeliverable in the log, the router sent it again, and
// the log said undeliverable for a message that the partner had. A node
// that started again sent each such message once more.
func (g *Gateway) transmit(ctx context.Context, id, peer string, raw []byte) error {
	if ms, ok := g.Sender.(MessageSender); ok {
		return ms.SendMessage(ctx, id, peer, raw)
	}
	return g.Sender.Send(ctx, peer, raw)
}

// airimpKey converts a canonical segment key to the AIRIMP element key form,
// which omits nothing but is built from the wire date.
func airimpKey(k string) string { return k }

func mustAddress(s string) typeb.Address {
	a, err := typeb.ParseAddress(s)
	if err != nil {
		// Identity is validated at startup; reaching here is a programming
		// error, and a zero address makes it obvious rather than silent.
		return typeb.Address{}
	}
	return a
}

func (g *Gateway) nowOriginTime() typeb.OriginTime {
	n := g.now()
	return typeb.OriginTime{Day: n.Day(), Hour: n.Hour(), Minute: n.Minute(), Present: true}
}

var controlRefMu sync.Mutex
var controlRefSeq int64

// nextControlRef returns an interchange control reference. It only needs to be
// unique per sender, and the sequence restarts on process restart, which is why
// the value is combined with a timestamp component.
func (g *Gateway) nextControlRef() string {
	controlRefMu.Lock()
	controlRefSeq++
	n := controlRefSeq
	controlRefMu.Unlock()
	return fmt.Sprintf("%d%04d", g.now().Unix()%100000, n%10000)
}

// msgView renders a message for observers.
//
// node is the designator, not the display name: it is the key the API uses to
// address a specific node's message log, and a label that reads nicely is not
// the same thing as a key that resolves.
func (g *Gateway) msgView(m *store.Message) map[string]any {
	return map[string]any{
		"node": g.Identity.Designator, "node_label": g.Identity.Name, "id": m.ID, "direction": string(m.Direction),
		"at": m.At, "peer": m.Peer, "format": string(m.Format), "kind": m.Kind,
		"status": string(m.Status), "size": m.Size, "error": m.Error,
		"sha256": m.SHA256,
		// Deliberately no raw body. The stream is a notification channel, and a
		// console that wants the bytes fetches them for the one message it is
		// showing. Broadcasting every payload to every observer made the
		// backlog megabytes and the reconnect expensive.
		"pnr_id": m.PNRID, "correlation_id": m.CorrelationID,
		"diagnostics": m.Diagnostics,
	}
}

func (g *Gateway) pnrView(p *pnr.PNR) map[string]any {
	segs := make([]string, 0, len(p.Segments))
	for _, s := range p.Segments {
		segs = append(segs, s.Describe())
	}
	pax := make([]string, 0, len(p.Passengers))
	for _, x := range p.Passengers {
		pax = append(pax, x.Display())
	}
	return map[string]any{
		"node": g.Identity.Designator, "node_label": g.Identity.Name,
		"id": p.ID, "locator": p.RecordLocator, "version": p.Version,
		"status": string(p.Status), "segments": segs, "passengers": pax,
		"updated_at": p.UpdatedAt, "unparsed": len(p.Unparsed),
		"record": p.Redacted(),
	}
}

// TrimForLog shortens a raw message for a log line.
func TrimForLog(raw []byte, n int) string {
	s := strings.ReplaceAll(string(raw), "\n", "\\n")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// segmentStatuses snapshots segment statuses by segment key.
//
// Keying on the segment rather than its position matters because applying a
// message can add segments and renumber the rest.
// releaseCancelled tells a Releaser about every segment this message took
// from a holding to XX, with the status it held.
func (g *Gateway) releaseCancelled(ctx context.Context, rec *pnr.PNR, before map[string]string) {
	r, ok := g.Responder.(Releaser)
	if !ok {
		return
	}
	for _, s := range rec.Segments {
		if s.Status != "XX" {
			continue
		}
		if was, had := before[s.Key()]; had && was != "XX" && was != "" {
			r.Release(ctx, s, was)
		}
	}
}

func segmentStatuses(p *pnr.PNR) map[string]string {
	out := make(map[string]string, len(p.Segments))
	for i := range p.Segments {
		out[p.Segments[i].Key()] = p.Segments[i].Status
	}
	return out
}

// enqueueStatusChanges places the record on a queue for each segment whose
// status a partner just changed into something a person has to act on.
//
// Failures are logged, never propagated: the message has already been applied
// and acknowledged, and unwinding that because a queue write failed would trade
// a missed task for a lost booking.
func (g *Gateway) enqueueStatusChanges(ctx context.Context, rec *pnr.PNR, before map[string]string, msg *store.Message) {
	if g.Queues == nil {
		return
	}
	for i := range rec.Segments {
		seg := &rec.Segments[i]
		was := before[seg.Key()]
		if seg.Status == was {
			continue
		}
		queueName, code, reason, ok := queue.ForStatus(seg.Status)
		if !ok {
			continue
		}
		if was != "" {
			reason = fmt.Sprintf("%s: %s was %s, now %s", seg.Describe(), reason, was, seg.Status)
		} else {
			reason = fmt.Sprintf("%s: %s", seg.Describe(), reason)
		}
		if _, err := g.Queues.PlaceForSegment(ctx, rec, seg, queueName, code, reason, msg.ID); err != nil {
			g.Log.Error("could not queue a record for action",
				"locator", rec.RecordLocator, "queue", queueName, "err", err)
			continue
		}
		g.trace(msg.ID, "queued", queueName+": "+code)
	}
}

// wantsCONTRL decides whether this peer should get a syntax and service report
// for an interchange they sent.
//
// The default honours the sender's own request in UNB 0031, which is what the
// field is for. Sending one unasked is not wrong, but it is traffic a partner
// did not ask to pay for, so it takes saying so.
func (p *Peer) wantsCONTRL(ic *edifact.Interchange, rejected bool) bool {
	switch p.CONTRL {
	case "never":
		return false
	case "always":
		return true
	case "errors":
		return rejected
	case "", "requested":
		return ic != nil && ic.AckRequested()
	}
	return false
}

// sendCONTRL answers an EDIFACT interchange with a syntax and service report.
//
// Failures here are logged, not propagated. The interchange has already been
// captured and is about to be applied; refusing the whole message because an
// acknowledgement could not be built would turn a reporting problem into a
// lost booking.
func (g *Gateway) sendCONTRL(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded) {
	if dec.Format != store.FormatEDIFACT || dec.Interchange == nil {
		return
	}
	report := edifact.Check(dec.Interchange)
	if !peer.wantsCONTRL(dec.Interchange, report.Rejected()) {
		return
	}
	// A CONTRL travels back the way the interchange came, so the parties swap.
	ic, err := report.Build(edifact.CONTRLOptions{
		Sender:        edifact.Party{ID: g.Identity.Designator, Qualifier: "ZZ"},
		Recipient:     edifact.Party{ID: dec.EdifactSender, Qualifier: "ZZ"},
		ControlRef:    g.nextControlRef(),
		SyntaxVersion: dec.Interchange.Syntax.Version,
		Date:          msg.At.Format("060102"),
		Time:          msg.At.Format("1504"),
	})
	if err != nil {
		g.Log.Error("could not build a syntax and service report", "peer", peer.Name, "err", err)
		return
	}
	raw, err := ic.Encode(edifact.EncodeOptions{})
	if err != nil {
		g.Log.Error("could not encode a syntax and service report", "peer", peer.Name, "err", err)
		return
	}
	if _, err := g.Send(ctx, peer, raw, edifact.MsgCONTRL, "", msg.ID); err != nil {
		g.Log.Error("could not send a syntax and service report", "peer", peer.Name, "err", err)
		return
	}
	g.trace(msg.ID, "contrl", report.Describe())
}

// applyCONTRL records what a partner said about an interchange we sent.
//
// Delivery and acknowledgement are different facts. A transport that accepted
// the bytes proves nothing about whether the partner could read them, and this
// is the only place that difference becomes visible.
func (g *Gateway) applyCONTRL(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded, res *Result) error {
	rep := dec.CONTRL
	msg.Kind = edifact.MsgCONTRL
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	g.trace(msg.ID, "contrl", rep.Describe())

	subject, found, err := g.Store.FindOutboundByKey(ctx, peer.Name, "unb:"+rep.ControlRef)
	if err != nil {
		return fmt.Errorf("gateway: locate the acknowledged interchange: %w", err)
	}
	if !found {
		// A report about something we have no record of sending is a real
		// divergence, not noise: it means our view of the link and theirs
		// disagree about what crossed it.
		msg.Error = "reports on interchange " + rep.ControlRef + ", which this node has no record of sending"
		g.trace(msg.ID, "contrl", msg.Error)
		return nil
	}
	msg.CorrelationID = subject

	out, err := g.Store.GetMessage(ctx, subject)
	if err != nil {
		return fmt.Errorf("gateway: read the acknowledged message: %w", err)
	}
	if rep.Rejected() {
		out.Status = store.StatusRefused
		out.Error = rep.Describe()
	} else {
		out.Status = store.StatusAcknowledged
	}
	if err := g.Store.UpdateMessage(ctx, out); err != nil {
		return fmt.Errorf("gateway: record the acknowledgement: %w", err)
	}
	g.Bus.Publish(EvMessage, g.msgView(out))

	// A refusal is somebody's problem, and nothing else will surface it: the
	// booking looks sent and the partner is not acting on it.
	if rep.Rejected() && g.Queues != nil && out.PNRID != "" {
		if rec, err := g.Store.GetPNRByID(ctx, out.PNRID); err == nil {
			if _, err := g.Queues.Place(ctx, &store.QueueItem{
				Queue: store.QueueDivergence, PNRID: rec.ID, Locator: rec.RecordLocator,
				Code: "contrl_rejected", MessageID: msg.ID,
				Reason: peer.Name + " refused interchange " + rep.ControlRef + ": " + rep.Describe(),
			}); err != nil {
				g.Log.Error("could not queue a refused interchange", "peer", peer.Name, "err", err)
			}
		}
	}
	return nil
}

// applySchedule matches a schedule change against the records that hold the
// flight, and puts each of them in front of somebody.
//
// A schedule message touches no single record, so it never creates one: like
// availability, treating it as a booking update would manufacture a record per
// broadcast. What it does is turn "this flight moved" into "these passengers
// need telling", which is the only reason a distribution system wants the
// message at all.
//
// Matching asks the store for the holdings on the flight, which is an indexed
// lookup rather than a walk over recently touched records. It has to be. A
// schedule change lands months before departure, so the bookings it affects are
// precisely the ones nobody has touched lately -- a scan bounded by "most
// recently updated" would quietly tell the fewest passengers when the flight
// moved furthest in advance.
func (g *Gateway) applySchedule(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded, res *Result) error {
	sm := dec.Schedule
	msg.Status = store.StatusApplied
	res.Status = store.StatusApplied
	g.trace(msg.ID, "schedule", sm.Describe())

	if g.Queues == nil {
		return nil
	}
	if sm.Flight.Carrier == "" {
		return nil
	}
	limit := g.ScheduleScanLimit
	if limit <= 0 {
		limit = defaultScheduleScanLimit
	}

	want := sm.Flight.Key()
	// A single stated date narrows the lookup; a period covers a range this
	// package does not resolve to dates, so every date of the flight is asked
	// for and flightMatches applies the period semantics to what comes back.
	wireDate := ""
	if sm.Period.Single() {
		wireDate = sm.Period.From
	}
	recs, err := g.Store.FindPNRsByFlight(ctx, want, wireDate, limit)
	if err != nil {
		return fmt.Errorf("gateway: find the holdings on a flight: %w", err)
	}
	if len(recs) >= limit {
		// Silence here would read as "these are all the passengers".
		g.Log.Warn("a schedule change matched more bookings than it may queue",
			"flight", want, "limit", limit)
	}

	placed := 0
	for _, rec := range recs {
		// touched are the segments of the record that the message is about.
		var touched []int
		for i := range rec.Segments {
			seg := &rec.Segments[i]
			if !store.SegmentOnFlight(seg, want, wireDate) {
				continue
			}
			if !flightMatches(seg, want, sm) {
				continue
			}
			touched = append(touched, seg.Ref)
			// The action is part of the reason code, so a later cancellation of
			// a flight already retimed raises a second, distinct task rather
			// than being swallowed as a duplicate of the first.
			code := "schedule_" + strings.ToLower(string(sm.Action))
			reason := fmt.Sprintf("%s: %s", seg.Describe(), sm.Describe())
			ok, err := g.Queues.PlaceForSegment(ctx, rec, seg,
				store.QueueScheduleChange, code, reason, msg.ID)
			if err != nil {
				g.Log.Error("could not queue a schedule change",
					"locator", rec.RecordLocator, "err", err)
				continue
			}
			if ok {
				placed++
			}
			// The passengers are told of a cancellation and of a flight
			// that is put back. New times are told when they are on the
			// record (retime).
			switch {
			case seg.Status == "UN" && sm.Action == ssim.ActionReinstate:
				// The flight was cancelled under this segment, and flies
				// again.
				g.Notify.Notify(ctx, rec, notify.Event{Kind: notify.Reinstated, Segment: *seg, At: msg.At})
			case !holdsOrWaits(seg.Status):
				// A segment that the carrier refused holds nothing to tell
				// the passenger of.
			case sm.Action == ssim.ActionCancel:
				g.Notify.Notify(ctx, rec, notify.Event{Kind: notify.Cancelled, Segment: *seg, At: msg.At})
			case sm.Action == ssim.ActionReinstate:
				g.Notify.Notify(ctx, rec, notify.Event{Kind: notify.Reinstated, Segment: *seg, At: msg.At})
			}
		}
		// The status of the schedule change goes on the record (accept.go).
		if g.ScheduleStatus && len(touched) > 0 {
			var to func(status string) string
			switch sm.Action {
			case ssim.ActionCancel:
				to = func(status string) string {
					if rescode.ActionCode(status).Confirmed() {
						return "UN"
					}
					return ""
				}
			case ssim.ActionReinstate:
				to = func(status string) string {
					if status == "UN" {
						return "TK"
					}
					return ""
				}
			}
			if to != nil {
				if _, err := g.scheduleStatus(ctx, rec, touched, to, msg); err != nil {
					g.Log.Error("could not put the status of a schedule change on a record", "locator", rec.RecordLocator, "err", err)
				}
			}
		}
	}
	retimed := 0
	if sm.Action == ssim.ActionTime {
		for _, rec := range recs {
			n, err := g.retime(ctx, rec, want, wireDate, sm, msg)
			if err != nil {
				g.Log.Error("could not retime a record", "locator", rec.RecordLocator, "err", err)
				continue
			}
			retimed += n
		}
	}
	g.trace(msg.ID, "schedule", fmt.Sprintf("%d segment(s) affected, %d retimed", placed, retimed))
	g.Bus.Publish(EvTrace, map[string]any{
		"node": g.Identity.Name, "message_id": msg.ID, "step": "schedule",
		"detail": sm.Describe(), "affected": placed, "retimed": retimed,
	})
	return nil
}

// holdsOrWaits says a segment's status is a seat that the passenger holds,
// waits for or has asked for. A segment that was cancelled or refused is
// nobody's flight, and its passenger is told nothing of it.
func holdsOrWaits(status string) bool {
	info, known := rescode.ActionCode(status).Info()
	if !known {
		return true
	}
	switch info.Category {
	case rescode.CatCancel:
		return false
	case rescode.CatReply:
		return info.Confirmed || info.Waitlisted
	}
	return true
}

// retime applies an ASM TIM to a record's segments on the flight: the new
// departure and arrival go on the segment, and a confirmed holding becomes
// TK, "confirming, advise times changed", the status the reservation
// vocabulary has for exactly this. The task the queue already carries
// tells an agent to advise the passenger; the record shows the new times
// before they do. The write is optimistic like every other: on conflict
// the record is re-read and the times applied again.
func (g *Gateway) retime(ctx context.Context, rec *pnr.PNR, want, wireDate string, sm *ssim.Message, msg *store.Message) (int, error) {
	if len(sm.Legs) == 0 || !sm.Period.Single() {
		return 0, nil
	}
	for attempt := 0; attempt < 5; attempt++ {
		expected := rec.Version
		var events []store.Event
		// told is what the passengers are told when the new times are on
		// the record: each segment as it was, with its new times.
		var told []notify.Event
		for i := range rec.Segments {
			seg := &rec.Segments[i]
			if !store.SegmentOnFlight(seg, want, wireDate) || !flightMatches(seg, want, sm) {
				continue
			}
			var leg *ssim.Leg
			for j := range sm.Legs {
				if sm.Legs[j].Board == seg.Board {
					leg = &sm.Legs[j]
					break
				}
			}
			if leg == nil {
				continue
			}
			dep, okDep := g.scheduleTimeLocal(leg.Depart, seg.Board, seg.Depart, sm.TimeMode)
			arr, okArr := g.scheduleTimeLocal(leg.Arrive, seg.Off, seg.Depart, sm.TimeMode)
			if !okDep && !okArr {
				continue
			}
			was := fmt.Sprintf("%s/%s", seg.DepartTime, seg.ArriveTime)
			before := *seg
			changed := false
			if okDep && dep != seg.DepartTime {
				seg.DepartTime, changed = dep, true
			}
			if okArr && arr != seg.ArriveTime {
				seg.ArriveTime, changed = arr, true
			}
			if !changed {
				continue
			}
			if holdsOrWaits(before.Status) {
				told = append(told, notify.Event{Kind: notify.Retimed, Segment: before, Departs: seg.DepartTime, Arrives: seg.ArriveTime, At: msg.At})
			}
			if seg.Status == "HK" {
				seg.Status = "TK"
			}
			events = append(events, store.Event{
				Type:      "retime",
				Detail:    fmt.Sprintf("%s %s -> %s/%s %s", seg.Describe(), was, seg.DepartTime, seg.ArriveTime, seg.Status),
				MessageID: msg.ID, Actor: "schedule", At: msg.At,
			})
		}
		if len(events) == 0 {
			return 0, nil
		}
		rec.UpdatedAt = msg.At
		err := g.Store.UpdatePNR(ctx, rec, expected, events)
		switch {
		case err == nil:
			g.Bus.Publish(EvPNR, g.pnrView(rec))
			for _, ev := range told {
				g.Notify.Notify(ctx, rec, ev)
			}
			return len(events), nil
		case errors.Is(err, store.ErrConflict):
			fresh, gerr := g.Store.GetPNR(ctx, rec.RecordLocator)
			if gerr != nil {
				return 0, gerr
			}
			*rec = *fresh
			continue
		default:
			return 0, err
		}
	}
	return 0, store.ErrConflict
}

// scheduleTimeLocal is a schedule message's HHMM as the station's local
// clock reads it. Local-mode messages are already there; UTC ones go
// through LocalClock, and are unusable without it. An arrival's day-offset
// suffix is dropped: the segment carries a time of day.
func (g *Gateway) scheduleTimeLocal(hhmm, station string, date time.Time, mode ssim.TimeMode) (string, bool) {
	if len(hhmm) < 4 {
		return "", false
	}
	hhmm = hhmm[:4]
	t, err := time.Parse("1504", hhmm)
	if err != nil {
		return "", false
	}
	if mode == ssim.LocalTime {
		return hhmm, true
	}
	if g.LocalClock == nil {
		return "", false
	}
	off, ok := g.LocalClock(station, date)
	if !ok {
		return "", false
	}
	return t.Add(off).Format("1504"), true
}

// defaultScheduleScanLimit caps the bookings one schedule change may queue.
// A widebody holds fewer than 1000 passengers, so this admits every holding on
// a real flight while still bounding the damage from a malformed message that
// matches far more than it should.
const defaultScheduleScanLimit = 1000

// flightMatches reports whether a held segment is on the flight a schedule
// message is about.
//
// The date has to agree as well as the flight. A cancellation for one day must
// not sweep up every passenger booked on that flight number all season, which
// is what matching on the designator alone would do.
func flightMatches(seg *pnr.Segment, flightKey string, sm *ssim.Message) bool {
	if seg.Carrier+strings.TrimLeft(seg.FlightNum, "0") != flightKey {
		return false
	}
	if sm.Period.From == "" {
		// No date stated: the message is about the flight as such, so every
		// holding of it is in scope.
		return true
	}
	if sm.Period.Single() {
		return strings.EqualFold(seg.WireDate, sm.Period.From)
	}
	// A period covers a range this package does not resolve to dates, so the
	// segment is included and the reason names the period. Saying "this may
	// affect you" to a few extra records is the safe direction to be wrong in.
	return true
}

// checkSequence follows a link's channel numbering and records what it says
// about the messages before this one.
//
// This is the only thing that can notice a message that never arrived. Content
// deduplication catches a message sent twice; nothing else catches one sent
// once and lost, because there is no evidence of it anywhere in the pipeline.
// The finding goes on the message as a diagnostic rather than raising an
// error: the message in hand is fine, and it is the hole behind it that needs
// somebody.
// maxChannelName and maxChannels bound the sequence check: the longest
// channel name that is followed, and the most channels of a node.
const (
	maxChannelName = 8
	maxChannels    = 4096
)

func (g *Gateway) checkSequence(peer *Peer, msg *store.Message, dec *decoded) {
	if dec.TypeB == nil || dec.TypeB.Channel == "" {
		return
	}
	channel, seq, ok := typeb.ParseChannel(dec.TypeB.Channel)
	if !ok {
		return
	}
	// A channel is a few letters, and a link has a few channels. The
	// name is the sender's text: until v0.1.146 each new name was a key
	// for the life of the process, of any length.
	if len(channel) > maxChannelName {
		return
	}
	key := peer.Name + "|" + channel

	g.seqMu.Lock()
	if g.seq == nil {
		g.seq = map[string]int{}
	}
	last, seen := g.seq[key]
	if !seen && len(g.seq) >= maxChannels {
		g.seqMu.Unlock()
		return
	}
	g.seq[key] = seq
	g.seqMu.Unlock()

	if !seen {
		// First message on this channel since start: nothing to compare
		// against, and claiming a gap here would be reporting our own restart.
		return
	}
	gap, differs := typeb.CheckSequence(last, seq, peer.SequenceWrap)
	if !differs {
		return
	}
	switch {
	case gap.Repeat:
		msg.Diagnostics = append(msg.Diagnostics, store.Diagnostic{
			Layer: "typeb", Severity: "warn", Code: "sequence_repeat",
			Detail: fmt.Sprintf("channel %s went back to %d after %d; a retransmission or a sender that restarted its counter",
				channel, seq, last),
		})
		metrics.Counter("jetway_sequence_repeat_total", "channel sequence numbers that went backwards",
			metrics.Labels{"peer": peer.Name})
	default:
		msg.Diagnostics = append(msg.Diagnostics, store.Diagnostic{
			Layer: "typeb", Severity: "error", Code: "sequence_gap",
			Detail: fmt.Sprintf("channel %s jumped from %d to %d; %d message(s) never arrived",
				channel, last, seq, gap.Missing),
		})
		metrics.Counter("jetway_sequence_gap_total", "messages missing from a link's channel numbering",
			metrics.Labels{"peer": peer.Name})
		g.Log.Error("a link's numbering skipped messages",
			"peer", peer.Name, "channel", channel, "expected", gap.Expected,
			"got", seq, "missing", gap.Missing)
		g.trace(msg.ID, "sequence", fmt.Sprintf("%d message(s) missing on channel %s", gap.Missing, channel))
	}
}
