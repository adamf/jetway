package gateway

import (
	"strings"

	"github.com/adamf/jetway/pkg/rescode"
)

// Who may speak for a carrier.
//
// 3 kinds of message are the words of a carrier and of nobody else: a
// schedule message (its flight is cancelled, or has new times), an
// availability message (its class is open or closed), and a reply to a
// request for its seats (confirmed, unable, cancelled, changed). The
// text of the message names the carrier. Until v0.1.146 the gateway
// compared that carrier with nothing. A partner with a good link of its
// own cancelled another carrier's flight in this node's book, opened
// another carrier's flight for sale, and confirmed a segment that the
// other carrier had not answered.
//
// A link now has the carriers that it may speak for. With no list it is
// the carrier of the link's own peer: a carrier's host speaks for that
// carrier. A link to a network carries the words of many carriers, and
// its configuration says so: a list of carriers, or "*" for each. A
// link with no carrier and no list speaks for none.
//
// A request is not the words of the carrier whose seats it asks for: a
// seller sends a sell, a cancel and the status that it holds for any
// carrier. Ticket control has its own rule of the same form (ticket.go).

// speaksFor says whether the link may speak for a carrier.
func (p *Peer) speaksFor(carrier string) bool {
	if p == nil {
		return true
	}
	carrier = strings.ToUpper(strings.TrimSpace(carrier))
	if len(p.SpeaksFor) == 0 {
		return p.Carrier != "" && strings.EqualFold(p.Carrier, carrier)
	}
	for _, c := range p.SpeaksFor {
		if c == "*" || strings.EqualFold(strings.TrimSpace(c), carrier) {
			return true
		}
	}
	return false
}

// word is 1 thing that a message says as a carrier: the carrier, and
// what the message is.
type word struct{ carrier, what string }

// spokenFor gives each carrier that a message speaks as, with what the
// message is. A message can speak as more than 1 carrier: an
// availability message has an entry for each flight, and a reply has a
// segment for each leg. Each of them is held to the link, and not the
// first alone: a link that put its own carrier first would else speak
// for each carrier after it.
func spokenFor(dec *decoded) []word {
	var out []word
	add := func(carrier, what string) {
		carrier = strings.ToUpper(strings.TrimSpace(carrier))
		if carrier == "" {
			return
		}
		for _, w := range out {
			if w.carrier == carrier {
				return
			}
		}
		out = append(out, word{carrier, what})
	}
	switch {
	case dec.Schedule != nil:
		add(dec.Schedule.Flight.Carrier, "schedule message")
	case dec.AVS != nil:
		for _, e := range dec.AVS.Entries {
			add(e.Key.Carrier, "availability message")
		}
	case dec.Airimp != nil:
		for _, s := range dec.Airimp.Segments() {
			if carriersWord(s.Action) {
				add(s.Carrier, "reply "+string(s.Action))
			}
		}
	case dec.Interchange != nil && dec.Edifact.ID().Type == "PAORES":
		// The answer to a request for seats: each TVL names the carrier
		// that answers.
		for _, seg := range dec.Edifact.Segments {
			if seg.Tag == "TVL" {
				add(seg.Value(3), "reply PAORES")
			}
		}
	}
	return out
}

// saidOnANetwork gives the carrier that a message of ticket control, or
// the answer to a through check-in, says it is from, on a link that
// names no carrier. On such a link the gateway takes the sender of the
// interchange as the party that speaks (sayerOf in ticket.go), and the
// sender is the text of the message: a network link with a list of
// carriers spoke for each carrier in ticket control. A link with a
// carrier speaks as that carrier, whatever the interchange says, and
// has no word here.
func saidOnANetwork(peer *Peer, dec *decoded) []word {
	if peer == nil || peer.Carrier != "" {
		return nil
	}
	sender := strings.ToUpper(strings.TrimSpace(dec.EdifactSender))
	switch {
	case sender == "":
	case dec.TicketControl != nil:
		return []word{{sender, "ticket control"}}
	case dec.ThroughCheckInResponse != nil:
		return []word{{sender, "answer to a through check-in"}}
	}
	return nil
}

// carriersWord says whether an action code on a segment is what the
// carrier of the segment says: a reply to a request, an advice of a
// change, or HX, "have cancelled". A request, a cancel by the seller and
// a status that the seller holds are the seller's words.
func carriersWord(a rescode.ActionCode) bool {
	switch a.Category() {
	case rescode.CatReply, rescode.CatAdvice:
		return true
	}
	return a == "HX"
}
