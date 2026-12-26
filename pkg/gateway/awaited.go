package gateway

import (
	"strings"
	"sync"
)

// The ticket control requests that have no response yet.
//
// A node tells another party of a document or of a coupon with a ticket
// control request, and the party answers with a response when it has
// recorded the word, or has refused it. Between the 2 messages the node
// does not know that the party has the word. A caller that is about to
// take records away asks first: the end of a day in a world that writes
// its books again each night, or a planned stop. A request that a party
// is still working on when its records go is a change that the party
// cannot record.
//
// The count is by the party, and it is in memory: a node that starts
// again awaits nothing. A party that never answers leaves its count
// standing, and the caller that waited forgets it.

type awaited struct {
	mu sync.Mutex
	by map[string]int
}

func (a *awaited) sent(party string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.by == nil {
		a.by = map[string]int{}
	}
	a.by[strings.ToUpper(party)]++
}

func (a *awaited) answered(party string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	party = strings.ToUpper(party)
	if a.by[party] > 1 {
		a.by[party]--
		return
	}
	delete(a.by, party)
}

// TicketControlAwaited is the ticket control requests that this node sent
// and that have no response yet, by the party that each went to. A party
// that has answered each request is not in it.
func (g *Gateway) TicketControlAwaited() map[string]int {
	g.awaited.mu.Lock()
	defer g.awaited.mu.Unlock()
	out := make(map[string]int, len(g.awaited.by))
	for party, n := range g.awaited.by {
		out[party] = n
	}
	return out
}

// ForgetTicketControl forgets the requests that have no response. A caller
// that waited for the responses, and gave up on a party that did not
// answer, starts the count again with it.
func (g *Gateway) ForgetTicketControl() {
	g.awaited.mu.Lock()
	g.awaited.by = nil
	g.awaited.mu.Unlock()
}
