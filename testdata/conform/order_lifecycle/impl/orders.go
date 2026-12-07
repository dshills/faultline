// Package orders is a small implementation of the order lifecycle in
// specs/SPEC.md, used to demonstrate and test `faultline conform`.
//
// Building with the "buggy" tag seeds a bug: Cancel forgets to refund the
// captured payment, which conformance reports as a divergence on the
// observable path "captured".
package orders

import (
	"errors"
	"fmt"
)

// Status values, as named in the twin.
const (
	Pending   = "pending"
	Paid      = "paid"
	Shipped   = "shipped"
	Cancelled = "cancelled"
)

// queueCapacity is the confirmation channel capacity.
const queueCapacity = 2

// System is the whole order service: the stored order, the in-flight
// confirmations from the gateway, and the warehouse's pick.
type System struct {
	Status      string
	Captured    bool
	picked      bool
	WarehouseUp bool
	queue       []string
}

// New returns a fresh system in its initial state.
func New() *System { return &System{Status: Pending, WarehouseUp: true} }

// ErrRejected reports an operation the system does not allow now.
var ErrRejected = errors.New("operation not allowed in the current state")

// Confirm is the gateway confirming payment: it sends a confirmation.
func (s *System) Confirm() error {
	if s.Status != Pending || len(s.queue) >= queueCapacity {
		return ErrRejected
	}
	s.queue = append(s.queue, "confirm")
	return nil
}

// HandleConfirm consumes the confirmation at position pos (FIFO: 0).
func (s *System) HandleConfirm(pos int) error {
	if pos < 0 || pos >= len(s.queue) {
		return fmt.Errorf("no confirmation at position %d", pos)
	}
	s.queue = append(s.queue[:pos], s.queue[pos+1:]...)
	if s.Status == Pending {
		s.Status = Paid
		s.Captured = true
	}
	return nil
}

// Cancel cancels a pending or paid order and refunds the payment.
func (s *System) Cancel() error {
	if s.Status != Pending && s.Status != Paid {
		return ErrRejected
	}
	s.Status = Cancelled
	if !seededBug {
		s.Captured = false
	}
	return nil
}

// Retry returns a cancelled order to pending.
func (s *System) Retry() error {
	if s.Status != Cancelled {
		return ErrRejected
	}
	s.Status = Pending
	return nil
}

// Pick is the warehouse picking a paid order.
func (s *System) Pick() error {
	if !s.WarehouseUp || s.picked || s.Status != Paid {
		return ErrRejected
	}
	s.picked = true
	return nil
}

// Ship ships the picked order if it is still paid, else abandons the pick.
func (s *System) Ship() error {
	if !s.WarehouseUp || !s.picked {
		return ErrRejected
	}
	if s.Status == Paid {
		s.Status = Shipped
	}
	s.picked = false
	return nil
}

// CrashWarehouse crashes the warehouse; its pick is volatile and lost.
func (s *System) CrashWarehouse() {
	s.WarehouseUp = false
	s.picked = false
}

// RestartWarehouse restarts the warehouse.
func (s *System) RestartWarehouse() { s.WarehouseUp = true }

// Observation returns the observable state as JSON values keyed by the
// twin's observation paths (SPEC.md §12.2).
func (s *System) Observation() map[string]any {
	return map[string]any{
		"status":         s.Status,
		"captured":       s.Captured,
		"gateway#0.up":   true,
		"orders#0.up":    true,
		"warehouse#0.up": s.WarehouseUp,
	}
}

// Apply performs the twin action named action on instance inst; pos is
// the received message position for HandleConfirm.
func (s *System) Apply(action, inst string, pos int) error {
	switch action {
	case "Confirm":
		return s.Confirm()
	case "HandleConfirm":
		return s.HandleConfirm(pos)
	case "Cancel":
		return s.Cancel()
	case "Retry":
		return s.Retry()
	case "Pick":
		return s.Pick()
	case "Ship":
		return s.Ship()
	}
	return fmt.Errorf("unknown action %s on %s", action, inst)
}

// Crash crashes an instance; only the warehouse can crash.
func (s *System) Crash(inst string) error {
	if inst != "warehouse#0" {
		return fmt.Errorf("%s cannot crash", inst)
	}
	s.CrashWarehouse()
	return nil
}

// Restart restarts an instance; only the warehouse can crash.
func (s *System) Restart(inst string) error {
	if inst != "warehouse#0" {
		return fmt.Errorf("%s cannot restart", inst)
	}
	s.RestartWarehouse()
	return nil
}
