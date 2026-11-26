// Package secrets stores small machine-local secrets (mail passwords) outside of config files.
//
// Priority is explicit: a value configured through the environment or .env always wins; when it is
// empty the OS store (Windows Credential Manager) is consulted. Other platforms get a stub store,
// so the same code builds, vets and tests everywhere.
package secrets

import (
	"errors"
	"fmt"
)

// Secret names match the environment variables they replace, so the origin stays obvious.
const (
	SMTPPassword      = "PT_SMTP_PASSWORD"
	GraphClientSecret = "PT_GRAPH_CLIENT_SECRET"
)

var (
	// ErrNotFound means no secret with that name is stored.
	ErrNotFound = errors.New("secret not found")
	// ErrUnsupported means this platform has no secure store (non-Windows builds).
	ErrUnsupported = errors.New("secure secret storage is unavailable on this platform")
)

// Store is a machine-local secret store protected by the OS.
type Store interface {
	// Get returns the secret or ErrNotFound.
	Get(name string) (string, error)
	Set(name, value string) error
	Delete(name string) error
}

// Source says where a resolved secret came from.
type Source string

const (
	SourceNone  Source = "none"
	SourceEnv   Source = "env"
	SourceStore Source = "credential-manager"
)

// Resolve returns the secret and its origin. envValue is the value already read from the
// environment or .env: a non-empty one always wins and the store is not touched. A missing or
// unsupported entry is not an error (the result is empty with SourceNone); other store failures
// are returned so the caller can log them.
func Resolve(st Store, name, envValue string) (string, Source, error) {
	if envValue != "" {
		return envValue, SourceEnv, nil
	}
	if st == nil {
		return "", SourceNone, nil
	}
	v, err := st.Get(name)
	switch {
	case err == nil:
		if v == "" {
			return "", SourceNone, nil
		}
		return v, SourceStore, nil
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrUnsupported):
		return "", SourceNone, nil
	default:
		return "", SourceNone, fmt.Errorf("read %s from the credential store: %w", name, err)
	}
}

// State is the safe, non-secret part of a resolved value: whether one exists and where from.
type State struct {
	Present bool   `json:"present"`
	Source  Source `json:"source"`
}

// Status reports whether a secret is usable without handing its value to the caller.
func Status(st Store, name, envValue string) (State, error) {
	v, src, err := Resolve(st, name, envValue)
	if err != nil {
		return State{Source: SourceNone}, err
	}
	return State{Present: v != "", Source: src}, nil
}
