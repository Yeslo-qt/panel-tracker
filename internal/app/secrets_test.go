package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"panel-tracker/internal/secrets"
)

type fakeSecretStore struct {
	values map[string]string
	err    error
}

func (f *fakeSecretStore) Get(name string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.values[name]
	if !ok {
		return "", secrets.ErrNotFound
	}
	return v, nil
}

func (f *fakeSecretStore) Set(name, value string) error {
	if f.err != nil {
		return f.err
	}
	if f.values == nil {
		f.values = map[string]string{}
	}
	f.values[name] = value
	return nil
}

func (f *fakeSecretStore) Delete(name string) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.values[name]; !ok {
		return secrets.ErrNotFound
	}
	delete(f.values, name)
	return nil
}

// clearSecretEnv keeps the test independent from a developer's environment/.env.
func clearSecretEnv(t *testing.T) {
	t.Helper()
	t.Setenv(secrets.SMTPPassword, "")
	t.Setenv(secrets.GraphClientSecret, "")
}

func TestMailSecretStatusFromStore(t *testing.T) {
	clearSecretEnv(t)
	a := &App{secrets: &fakeSecretStore{values: map[string]string{
		secrets.SMTPPassword:      "smtp-secret-value",
		secrets.GraphClientSecret: "graph-secret-value",
	}}}

	got := a.GetMailSecretStatus()
	if !got.SMTPPassword.Present || got.SMTPPassword.Source != secrets.SourceStore {
		t.Fatalf("smtp: %+v, want present from %q", got.SMTPPassword, secrets.SourceStore)
	}
	if !got.GraphClientSecret.Present || got.GraphClientSecret.Source != secrets.SourceStore {
		t.Fatalf("graph: %+v, want present from %q", got.GraphClientSecret, secrets.SourceStore)
	}
	if got.StoreAvailable != secrets.StoreAvailable() {
		t.Fatalf("storeAvailable = %v, want %v", got.StoreAvailable, secrets.StoreAvailable())
	}

	// The binding must never hand a secret value to the frontend.
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, value := range []string{"smtp-secret-value", "graph-secret-value"} {
		if strings.Contains(string(raw), value) {
			t.Fatalf("status JSON leaks a secret: %s", raw)
		}
	}
}

func TestMailSecretStatusEnvWinsAndIsNotExposed(t *testing.T) {
	clearSecretEnv(t)
	t.Setenv(secrets.SMTPPassword, "env-secret-value")
	a := &App{secrets: &fakeSecretStore{values: map[string]string{secrets.SMTPPassword: "stored"}}}

	got := a.GetMailSecretStatus()
	if !got.SMTPPassword.Present || got.SMTPPassword.Source != secrets.SourceEnv {
		t.Fatalf("smtp: %+v, want present from %q", got.SMTPPassword, secrets.SourceEnv)
	}
	if got.GraphClientSecret.Present {
		t.Fatalf("graph: %+v, want absent", got.GraphClientSecret)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "env-secret-value") {
		t.Fatalf("status JSON leaks a secret: %s", raw)
	}
}

func TestMailSecretStatusWithoutStore(t *testing.T) {
	clearSecretEnv(t)
	got := (&App{}).GetMailSecretStatus()
	if got.StoreAvailable {
		t.Fatal("storeAvailable = true with no store")
	}
	if got.SMTPPassword.Present || got.GraphClientSecret.Present {
		t.Fatalf("want both absent, got %+v", got)
	}
}

func TestSaveMailSecret(t *testing.T) {
	store := &fakeSecretStore{}
	a := &App{secrets: store}

	if err := a.SaveMailSecret("SMTP", "p@ss word"); err != nil {
		t.Fatalf("SaveMailSecret: %v", err)
	}
	if got := store.values[secrets.SMTPPassword]; got != "p@ss word" {
		t.Fatalf("stored %q, want the exact value (passwords are not trimmed)", got)
	}
	if _, ok := store.values[secrets.GraphClientSecret]; ok {
		t.Fatal("smtp must not touch the graph secret")
	}

	if err := a.SaveMailSecret("graph", "client-secret"); err != nil {
		t.Fatalf("SaveMailSecret(graph): %v", err)
	}
	if got := store.values[secrets.GraphClientSecret]; got != "client-secret" {
		t.Fatalf("stored %q, want client-secret", got)
	}
}

func TestSaveMailSecretRejectsBadInput(t *testing.T) {
	a := &App{secrets: &fakeSecretStore{}}
	for name, tc := range map[string]struct {
		kind, value string
	}{
		"unknown kind": {"webhook", "x"},
		"empty value":  {"smtp", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if err := a.SaveMailSecret(tc.kind, tc.value); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestSaveMailSecretWithoutStore(t *testing.T) {
	if err := (&App{}).SaveMailSecret("smtp", "x"); !errors.Is(err, secrets.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestSaveMailSecretReportsStoreFailure(t *testing.T) {
	boom := errors.New("access denied")
	err := (&App{secrets: &fakeSecretStore{err: boom}}).SaveMailSecret("smtp", "x")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func TestDeleteMailSecret(t *testing.T) {
	store := &fakeSecretStore{values: map[string]string{secrets.SMTPPassword: "x"}}
	a := &App{secrets: store}

	if err := a.DeleteMailSecret("smtp"); err != nil {
		t.Fatalf("DeleteMailSecret: %v", err)
	}
	if _, ok := store.values[secrets.SMTPPassword]; ok {
		t.Fatal("the secret is still stored")
	}
	// Deleting an absent secret is idempotent.
	if err := a.DeleteMailSecret("smtp"); err != nil {
		t.Fatalf("DeleteMailSecret(absent): %v", err)
	}
	if err := a.DeleteMailSecret("webhook"); err == nil {
		t.Fatal("unknown kind must be refused")
	}
	if err := (&App{}).DeleteMailSecret("smtp"); !errors.Is(err, secrets.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
