package core

import (
	"errors"
	"testing"
)

func TestMachinePermissiveAllowsEverything(t *testing.T) {
	m := NewMachine(false)
	for _, from := range AllStatuses {
		for _, to := range AllStatuses {
			if err := m.Check(from, to); err != nil {
				t.Errorf("%s -> %s: unexpected error %v", from, to, err)
			}
		}
	}
}

func TestMachineStrictRules(t *testing.T) {
	m := NewMachine(true)
	cases := []struct {
		from, to Status
		ok       bool
	}{
		{StatusReadyToBackCheck, StatusReadyToSend, true},
		{StatusReadyToBackCheck, StatusSentToClient, false}, // cannot skip "ready to send"
		{StatusReadyToSend, StatusSentToClient, true},
		{StatusSentToClient, StatusReadyToSend, false}, // a sent drawing is not "un-sent"
		{StatusSentToClient, StatusProblem, true},
		{StatusHold, StatusSentToClient, false},
		{StatusProblem, StatusReadyToBackCheck, true},
		{StatusHold, StatusHold, true}, // no-op
	}
	for _, c := range cases {
		err := m.Check(c.from, c.to)
		if c.ok && err != nil {
			t.Errorf("%s -> %s: want allowed, got %v", c.from, c.to, err)
		}
		if !c.ok && !errors.Is(err, ErrTransition) {
			t.Errorf("%s -> %s: want ErrTransition, got %v", c.from, c.to, err)
		}
	}
}

func TestMachineRejectsUnknownStatus(t *testing.T) {
	if err := NewMachine(false).Check("bogus", StatusHold); !errors.Is(err, ErrInvalidStatus) {
		t.Fatalf("want ErrInvalidStatus, got %v", err)
	}
}

func TestNormalizePanelID(t *testing.T) {
	good := map[string]string{"n150": "N150", " W04 ": "W04", "тест-1": "ТЕСТ-1", "A.b_c-9": "A.B_C-9"}
	for in, want := range good {
		got, err := NormalizePanelID(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "a b", "N1@2", "-N1", "a/b", `a\b`, "123456789012345678901234567890123"} {
		if _, err := NormalizePanelID(in); !errors.Is(err, ErrInvalidID) {
			t.Errorf("%q: want ErrInvalidID, got %v", in, err)
		}
	}
}
