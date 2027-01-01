package gateway

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/adamf/jetway/pkg/padis"
	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// Receiving a divide advisory.
//
// A partner that divided its booking says so with a PAOREQ that carries an
// EQN and the locators of both halves (padis.BuildDivide). It names the
// passengers who moved and what they still hold, with the seats of the
// record that they moved to.
//
// Until v0.1.147 the receiver had no path for it. The advisory was applied
// as an ordinary request to the one record that the receiver holds for the
// whole party, and the segment took the seats of the half that moved: a
// party of 3 divided into 2 and 1 left a record with 1 seat. The inventory
// still counted 3, which is right: nobody gave a seat back. The other 2
// passengers had a seat in the count and no booking that held it.
//
// The receiver now divides its own record the same way: the passengers whom
// the advisory names move to a new record, each half holds the seats of its
// own passengers, and the seats of the 2 halves are the seats of the record
// before. The inventory is not asked and not told: no seat is sold and none
// comes back.
//
// What is not done: the partner is not told the locator of the new record.
// Its half that moved still carries the locator of the record that it was
// divided from, so a later message about that half names both records here.
// An advisory that comes again with a new control reference is refused: the
// passengers that it names are no longer in the record. The same
// interchange a second time is a duplicate, as each message is.

// isDivide reports whether an inbound message advises a division.
func isDivide(dec *decoded) bool {
	return dec.Kind == padis.MsgPAOREQ && padis.IsDivide(dec.Edifact)
}

// applyDivide divides the record that a divide advisory is about.
func (g *Gateway) applyDivide(ctx context.Context, peer *Peer, msg *store.Message, dec *decoded, res *Result) error {
	dv, err := padis.ParseDivide(dec.Edifact)
	if err != nil {
		return fmt.Errorf("gateway: %w", err)
	}
	// The passengers who moved, as the advisory names them.
	named := &pnr.PNR{}
	peer.padis().Apply(named, dec.Edifact, padis.ApplyOptions{
		ReceivedAt: msg.At, Party: dec.EdifactSender, Inbound: true, Self: dec.self,
	})
	// An advisory is about a record that exists: it never makes one.
	about := *dec
	about.CreatesRecord = false

	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		parent, _, err := g.resolveRecord(ctx, &about)
		if err != nil {
			return err
		}
		refs, err := movedPassengers(parent, named.Passengers, dv.Passengers)
		if err != nil {
			return fmt.Errorf("gateway: divide %s: %w", parent.RecordLocator, err)
		}
		expected := parent.Version
		locator, err := g.newLocator(ctx)
		if err != nil {
			return err
		}
		child, err := parent.Divide(refs, locator)
		if err != nil {
			return fmt.Errorf("gateway: %w", err)
		}
		// The half that moved is known to the partner by its own locator
		// for that half. The half that stayed keeps what it had.
		child.Locators = nil
		for _, ref := range dv.Split {
			if ref.Owner != g.Identity.Designator {
				child.SetLocator(ref.Owner, ref.Locator)
			}
		}
		child.CreatedAt, child.UpdatedAt, parent.UpdatedAt = msg.At, msg.At, msg.At

		moved := make([]string, 0, len(child.Passengers))
		for _, p := range child.Passengers {
			moved = append(moved, p.Surname+"/"+p.Given)
		}
		sort.Strings(moved)
		detail := fmt.Sprintf("%s divided from %s, as %s advised: %v", child.RecordLocator, parent.RecordLocator, peer.Name, moved)
		ev := []store.Event{{Type: "split", At: msg.At, Actor: peer.Name, MessageID: msg.ID, Detail: detail}}
		childEv := []store.Event{{Type: "split_created", At: msg.At, Actor: peer.Name, MessageID: msg.ID, Detail: detail}}
		switch err := g.Store.DividePNR(ctx, parent, expected, child, ev, childEv); {
		case err == nil:
			g.applied(msg, res, parent)
			res.Changes = append(res.Changes, "split: "+detail)
			g.Bus.Publish(EvPNR, g.pnrView(parent))
			g.Bus.Publish(EvPNR, g.pnrView(child))
			g.trace(msg.ID, "applied", detail)
			return nil
		case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrDuplicate):
			lastErr = err
			g.trace(msg.ID, "retry", "record changed underneath us, dividing again")
			continue
		default:
			return fmt.Errorf("gateway: record the division: %w", err)
		}
	}
	return fmt.Errorf("gateway: gave up dividing after %d attempts: %w", maxAttempts, lastErr)
}

// applied marks an inbound message as applied to a record.
func (g *Gateway) applied(msg *store.Message, res *Result, rec *pnr.PNR) {
	msg.PNRID = rec.ID
	msg.Status = store.StatusApplied
	res.PNRID = rec.ID
	res.Locator = rec.RecordLocator
	res.Status = store.StatusApplied
}

// movedPassengers is the passengers of a record whom a divide advisory
// names, by their references. Each name of the advisory is 1 passenger of
// the record, and a record with 2 passengers of 1 name gives up 1 for each
// time that the advisory has the name.
func movedPassengers(rec *pnr.PNR, named []pnr.Passenger, count int) ([]int, error) {
	if len(named) != count {
		return nil, fmt.Errorf("the advisory counts %d passengers and names %d", count, len(named))
	}
	taken := map[int]bool{}
	refs := make([]int, 0, len(named))
	for _, n := range named {
		found := false
		for _, p := range rec.Passengers {
			if taken[p.Ref] || !strings.EqualFold(p.Surname, n.Surname) || !strings.EqualFold(p.Given, n.Given) {
				continue
			}
			taken[p.Ref], found = true, true
			refs = append(refs, p.Ref)
			break
		}
		if !found {
			return nil, fmt.Errorf("the record has no passenger %s/%s", n.Surname, n.Given)
		}
	}
	return refs, nil
}
