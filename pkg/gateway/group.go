package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/adamf/jetway/pkg/pnr"
	"github.com/adamf/jetway/pkg/store"
)

// BookingGroup is the group that a booking request is for: the group's
// name, and the seats that it holds. A request for a group needs no
// passenger. The names are added afterwards with NameGroup, and seats
// that the group does not use are given back with ReduceGroup.
//
// A group is booked on the node's own flights. The element that carries
// a group with no names to another carrier in a teletype message was not
// read on a public page, and it is not built.
type BookingGroup struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}

func (b *BookingGroup) validate(passengers []BookingPassenger) error {
	if strings.TrimSpace(b.Name) == "" {
		return fmt.Errorf("a group needs a name")
	}
	if bad, ok := nameOutsideWire(b.Name); ok {
		return fmt.Errorf("the group's name contains %q, which no interline wire format can carry", bad)
	}
	if b.Size < pnr.MinGroup {
		return fmt.Errorf("a group has %d passengers or more, and this one asks for %d seats", pnr.MinGroup, b.Size)
	}
	seated := 0
	for _, p := range passengers {
		if !p.Infant {
			seated++
		}
	}
	if seated > b.Size {
		return fmt.Errorf("the group holds %d seats and the request names %d passengers", b.Size, seated)
	}
	return nil
}

// groupSSR is the service request that tells an airline of a group: the
// seats and the group's name.
func groupSSR(carrier string, g *pnr.Group) pnr.SSR {
	return pnr.SSR{Code: pnr.SSRGroup, Carrier: carrier, Status: "HK", Count: g.Size, Text: g.Name}
}

// NameGroup adds the names of passengers to a group record. Each
// passenger who holds a seat takes 1 of the group's seats with no name.
// It refuses more names than the group has such seats.
func (g *Gateway) NameGroup(ctx context.Context, locator string, names []BookingPassenger, by string) (*pnr.PNR, error) {
	if len(names) == 0 {
		return nil, errors.New("gateway: no names to add to the group")
	}
	for i, p := range names {
		if p.Surname == "" || p.Given == "" {
			return nil, fmt.Errorf("gateway: passenger %d needs a surname and a given name", i+1)
		}
		for _, v := range []string{p.Surname, p.Given, p.Title} {
			if bad, ok := nameOutsideWire(v); ok {
				return nil, fmt.Errorf("gateway: passenger %d: a name contains %q, which no interline wire format can carry", i+1, bad)
			}
		}
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			return nil, err
		}
		if rec.Group == nil {
			return nil, fmt.Errorf("gateway: %s is not a group record", locator)
		}
		if rec.Status == pnr.StatusCancelled {
			return nil, fmt.Errorf("gateway: %s is cancelled", locator)
		}
		seated := 0
		for _, p := range names {
			if !p.Infant {
				seated++
			}
		}
		if free := rec.Unnamed(); seated > free {
			return nil, fmt.Errorf("gateway: the group %s has %d seats with no name, and %d names were given", rec.Group.Name, free, seated)
		}
		expected, now := rec.Version, g.now()
		first := len(rec.Passengers)
		for _, p := range names {
			rec.Passengers = append(rec.Passengers, pnr.Passenger{
				Surname: upper(p.Surname), Given: upper(p.Given), Title: upper(p.Title), Infant: p.Infant,
			})
		}
		rec.Recompute()
		for i, p := range names {
			ssrs, err := p.contactSSRs(rec.Passengers[first+i].Ref)
			if err != nil {
				return nil, fmt.Errorf("gateway: passenger %d: %w", i+1, err)
			}
			rec.SSRs = append(rec.SSRs, ssrs...)
		}
		rec.UpdatedAt = now
		events := []store.Event{{Type: "group_named", At: now, Actor: by,
			Detail: fmt.Sprintf("%d names added to the group %s: %d seats have no name", len(names), rec.Group.Name, rec.Unnamed())}}
		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			return nil, fmt.Errorf("gateway: persist the group's names: %w", err)
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		return rec, nil
	}
	return nil, fmt.Errorf("gateway: name group: %w", lastErr)
}

// ReduceGroup gives back seats of a group that have no name. The group's
// size and each of its segments lose the seats, and the node's own
// inventory has them to sell again.
//
// It refuses to take a seat that a named passenger holds. It refuses to
// leave fewer than pnr.MinGroup seats: such a group is no group, and its
// record is cancelled.
func (g *Gateway) ReduceGroup(ctx context.Context, locator string, seats int, by, reason string) (*pnr.PNR, error) {
	if seats <= 0 {
		return nil, errors.New("gateway: give back 1 seat or more")
	}
	const maxAttempts = 5
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		rec, err := g.Store.GetPNR(ctx, locator)
		if err != nil {
			return nil, err
		}
		if rec.Group == nil {
			return nil, fmt.Errorf("gateway: %s is not a group record", locator)
		}
		if free := rec.Unnamed(); seats > free {
			return nil, fmt.Errorf("gateway: the group %s has %d seats with no name, and %d were to be given back", rec.Group.Name, free, seats)
		}
		if left := rec.Group.Size - seats; left < pnr.MinGroup {
			return nil, fmt.Errorf("gateway: the group %s would hold %d seats: a group of fewer than %d is cancelled", rec.Group.Name, left, pnr.MinGroup)
		}
		expected, now := rec.Version, g.now()
		var back []pnr.Segment
		for i := range rec.Segments {
			s := &rec.Segments[i]
			if s.Type != pnr.SegmentAir || s.Status == "XX" {
				continue
			}
			if !g.Own(s.Carrier) {
				return nil, fmt.Errorf("gateway: %s is another carrier's flight: a group gives seats back on the node's own flights", s.Describe())
			}
			given := *s
			given.Seats = seats
			back = append(back, given)
			s.Seats -= seats
		}
		rec.Group.Size -= seats
		for i := range rec.SSRs {
			if rec.SSRs[i].Code == pnr.SSRGroup {
				rec.SSRs[i].Count = rec.Group.Size
			}
		}
		rec.UpdatedAt = now
		events := []store.Event{{Type: "group_reduced", At: now, Actor: by,
			Detail: fmt.Sprintf("%d seats of the group %s given back: it holds %d", seats, rec.Group.Name, rec.Group.Size) + reasonSuffix(reason)}}
		switch err := g.Store.UpdatePNR(ctx, rec, expected, events); {
		case err == nil:
		case errors.Is(err, store.ErrConflict):
			lastErr = err
			continue
		default:
			return nil, fmt.Errorf("gateway: persist the group's seats: %w", err)
		}
		if rel, ok := g.Responder.(Releaser); ok {
			for _, s := range back {
				rel.Release(ctx, s, s.Status)
			}
		}
		g.Bus.Publish(EvPNR, g.pnrView(rec))
		return rec, nil
	}
	return nil, fmt.Errorf("gateway: reduce group: %w", lastErr)
}
