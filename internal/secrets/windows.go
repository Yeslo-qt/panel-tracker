//go:build windows

package secrets

import (
	"errors"
	"fmt"

	"github.com/danieljoos/wincred"
)

// StoreAvailable reports whether this platform has a secure secret store.
func StoreAvailable() bool { return true }

// Open returns the platform store: the Windows Credential Manager.
func Open() Store { return credentialManager{} }

// credentialManager keeps secrets as generic credentials of the current Windows user.
type credentialManager struct{}

// target namespaces our entries so they cannot collide with other applications' credentials.
func target(name string) string { return "PanelTracker/" + name }

func (credentialManager) Get(name string) (string, error) {
	cred, err := wincred.GetGenericCredential(target(name))
	if err != nil {
		if errors.Is(err, wincred.ErrElementNotFound) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("wincred get %s: %w", name, err)
	}
	return string(cred.CredentialBlob), nil
}

func (credentialManager) Set(name, value string) error {
	cred := wincred.NewGenericCredential(target(name))
	cred.UserName = "panel-tracker"
	cred.CredentialBlob = []byte(value)
	cred.Persist = wincred.PersistLocalMachine
	if err := cred.Write(); err != nil {
		return fmt.Errorf("wincred write %s: %w", name, err)
	}
	return nil
}

func (credentialManager) Delete(name string) error {
	cred, err := wincred.GetGenericCredential(target(name))
	if err != nil {
		if errors.Is(err, wincred.ErrElementNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("wincred get %s: %w", name, err)
	}
	if err := cred.Delete(); err != nil {
		return fmt.Errorf("wincred delete %s: %w", name, err)
	}
	return nil
}
