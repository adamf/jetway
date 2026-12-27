package dcs

import (
	"context"
	"fmt"
	"strings"
)

// Upgrade moves an accepted passenger into a free seat of another cabin,
// and gives back the seat that the passenger had. The move is recorded on
// the flight, and the passenger keeps the cabin that was booked in
// UpgradedFrom, or in DowngradedFrom when the other cabin is behind.
// UpgradeFor is Upgrade with the cause of the move on the record: a seat
// that the passenger bought, or one that the carrier gave to a member.
//
// While check-in is open a seat of the other cabin can be owed to a
// passenger of that cabin who has not come yet, so only a seat over
// those is given. After check-in closes any free seat is. A passenger
// who is not accepted, or who has boarded, is not moved, and an infant
// on a lap moves with the adult and takes no seat.
func (s *Station) Upgrade(ctx context.Context, k Key, passengerID int, comp string) (*Passenger, error) {
	return s.UpgradeFor(ctx, k, passengerID, comp, MoveAgent)
}

// UpgradeFor is Upgrade with the cause of the move.
func (s *Station) UpgradeFor(ctx context.Context, k Key, passengerID int, comp string, why Move) (*Passenger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flights[k]
	if !ok {
		return nil, ErrFlightNotFound
	}
	if f.State == StateClosed {
		return nil, ErrFlightClosed
	}
	p := f.passenger(passengerID)
	if p == nil {
		return nil, ErrPassengerNotFound
	}
	if p.Status != StatusAccepted || p.Type == PaxInfant {
		return nil, ErrNotAccepted
	}
	comp = strings.ToUpper(strings.TrimSpace(comp))
	if comp == p.Compartment {
		return nil, ErrSameCabin
	}
	if f.Cabin == nil {
		return nil, ErrNoSeat
	}
	free := f.Cabin.Free(comp)
	if f.State == StateOpen {
		free = f.spare(comp)
	}
	if free <= 0 {
		return nil, ErrNoSeat
	}
	seats, err := f.Cabin.Assign(comp, 1)
	if err != nil || len(seats) == 0 {
		return nil, ErrNoSeat
	}
	if err := f.Cabin.Take(seats[0], p.ID); err != nil {
		return nil, err
	}
	if p.Seat != "" {
		f.Cabin.Release(p.Seat)
	}
	f.alert(s.now(), "upgraded", fmt.Sprintf("%s booked %s moved from %s to %s in %s", p.Display(), p.Compartment, p.Seat, seats[0], comp))
	p.moveTo(comp, why)
	p.Seat = seats[0]
	f.Revision++
	if err := s.store().SaveFlight(ctx, f); err != nil {
		return nil, err
	}
	return p.clone(), nil
}
