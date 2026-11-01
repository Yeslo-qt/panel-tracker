package core

import (
	"errors"
	"fmt"
)

// ErrTransition is returned when the state machine forbids a status change.
var ErrTransition = errors.New("transition not allowed")

// Machine decides whether a status may change. It only holds RULES; the REACTIONS to a change
// (history, file moves, webhooks, notifications) are produced by the database in the same
// transaction, so they also fire for changes that did not come through this code.
type Machine struct{ strict bool }

// NewMachine returns a permissive machine (any change is allowed, as in the first versions) or,
// with strict == true, the production flow below.
func NewMachine(strict bool) *Machine { return &Machine{strict: strict} }

// strictRules: nothing is sent before it is ready, and a sent drawing can only be pulled back
// into Problem or Hold.
var strictRules = map[Status][]Status{
	StatusReadyToBackCheck: {StatusReadyToSend, StatusProblem, StatusHold},
	StatusReadyToSend:      {StatusSentToClient, StatusReadyToBackCheck, StatusProblem, StatusHold},
	StatusSentToClient:     {StatusProblem, StatusHold},
	StatusProblem:          {StatusReadyToBackCheck, StatusHold},
	StatusHold:             {StatusReadyToBackCheck, StatusProblem},
}

// Check returns nil when from → to is allowed (from == to is always a harmless no-op).
func (m *Machine) Check(from, to Status) error {
	if !from.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidStatus, from)
	}
	if !to.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidStatus, to)
	}
	if from == to || !m.strict {
		return nil
	}
	for _, allowed := range strictRules[from] {
		if allowed == to {
			return nil
		}
	}
	return fmt.Errorf("%w: %s → %s", ErrTransition, from, to)
}

// Allowed lists the statuses reachable from `from` (for UI hints).
func (m *Machine) Allowed(from Status) []Status {
	out := make([]Status, 0, len(AllStatuses))
	for _, to := range AllStatuses {
		if to != from && m.Check(from, to) == nil {
			out = append(out, to)
		}
	}
	return out
}
