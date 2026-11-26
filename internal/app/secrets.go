package app

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"panel-tracker/internal/secrets"
)

// MailSecretStatus tells the UI which mail secrets exist and where they come from. It never
// carries a secret value: only presence and origin.
type MailSecretStatus struct {
	StoreAvailable    bool          `json:"storeAvailable"`
	SMTPPassword      secrets.State `json:"smtpPassword"`
	GraphClientSecret secrets.State `json:"graphClientSecret"`
}

// mailSecretKinds maps UI input to stored names; arbitrary credential names are refused.
var mailSecretKinds = map[string]string{
	"smtp":  secrets.SMTPPassword,
	"graph": secrets.GraphClientSecret,
}

func mailSecretName(kind string) (string, error) {
	name, ok := mailSecretKinds[strings.ToLower(strings.TrimSpace(kind))]
	if !ok {
		return "", fmt.Errorf("unknown mail secret %q (use smtp or graph)", kind)
	}
	return name, nil
}

// GetMailSecretStatus reports whether the SMTP password and the Graph client secret are available.
// The environment (or .env) wins over the credential store, exactly as at start-up.
func (a *App) GetMailSecretStatus() MailSecretStatus {
	return MailSecretStatus{
		StoreAvailable:    a.secrets != nil && secrets.StoreAvailable(),
		SMTPPassword:      a.secretState(secrets.SMTPPassword),
		GraphClientSecret: a.secretState(secrets.GraphClientSecret),
	}
}

func (a *App) secretState(name string) secrets.State {
	st, err := secrets.Status(a.secrets, name, os.Getenv(name))
	if err != nil && a.log != nil {
		a.log.Warn("cannot read mail secret", "name", name, "err", err)
	}
	return st
}

// SaveMailSecret stores the SMTP password ("smtp") or the Graph client secret ("graph") in the OS
// credential store. The value is written once and never logged or returned. The running process
// keeps using what it read at start-up, so restart the app to apply the new secret.
func (a *App) SaveMailSecret(kind, value string) error {
	name, err := mailSecretName(kind)
	if err != nil {
		return err
	}
	if value == "" {
		return errors.New("the secret is empty")
	}
	if a.secrets == nil {
		return secrets.ErrUnsupported
	}
	if err := a.secrets.Set(name, value); err != nil {
		return fmt.Errorf("save %s: %w", name, err)
	}
	return nil
}

// DeleteMailSecret removes the stored SMTP password ("smtp") or Graph client secret ("graph").
// Deleting one that is not stored is not an error.
func (a *App) DeleteMailSecret(kind string) error {
	name, err := mailSecretName(kind)
	if err != nil {
		return err
	}
	if a.secrets == nil {
		return secrets.ErrUnsupported
	}
	if err := a.secrets.Delete(name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	return nil
}
