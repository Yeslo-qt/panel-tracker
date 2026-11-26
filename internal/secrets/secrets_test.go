package secrets

import (
	"errors"
	"testing"
)

type fakeStore struct {
	values map[string]string
	err    error
	gets   int
}

func newFakeStore(values map[string]string) *fakeStore {
	return &fakeStore{values: values}
}

func (f *fakeStore) Get(name string) (string, error) {
	f.gets++
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.values[name]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (f *fakeStore) Set(name, value string) error {
	if f.err != nil {
		return f.err
	}
	if f.values == nil {
		f.values = map[string]string{}
	}
	f.values[name] = value
	return nil
}

func (f *fakeStore) Delete(name string) error {
	if f.err != nil {
		return f.err
	}
	if _, ok := f.values[name]; !ok {
		return ErrNotFound
	}
	delete(f.values, name)
	return nil
}

func TestResolveEnvWinsOverStore(t *testing.T) {
	st := newFakeStore(map[string]string{SMTPPassword: "from-store"})
	v, src, err := Resolve(st, SMTPPassword, "from-env")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if v != "from-env" || src != SourceEnv {
		t.Fatalf("got %q/%q, want from-env/%q", v, src, SourceEnv)
	}
	if st.gets != 0 {
		t.Fatalf("store was read %d times, want 0 when the environment provides a value", st.gets)
	}
}

func TestResolveFromStore(t *testing.T) {
	st := newFakeStore(map[string]string{GraphClientSecret: "from-store"})
	v, src, err := Resolve(st, GraphClientSecret, "")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if v != "from-store" || src != SourceStore {
		t.Fatalf("got %q/%q, want from-store/%q", v, src, SourceStore)
	}
}

func TestResolveMissingAndUnsupportedAreNotErrors(t *testing.T) {
	for name, st := range map[string]Store{
		"missing":     newFakeStore(nil),
		"empty value": newFakeStore(map[string]string{SMTPPassword: ""}),
		"unsupported": &fakeStore{err: ErrUnsupported},
		"nil store":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			v, src, err := Resolve(st, SMTPPassword, "")
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if v != "" || src != SourceNone {
				t.Fatalf("got %q/%q, want empty/%q", v, src, SourceNone)
			}
		})
	}
}

func TestResolveStoreFailureIsReturned(t *testing.T) {
	boom := errors.New("access denied")
	_, src, err := Resolve(&fakeStore{err: boom}, SMTPPassword, "")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if src != SourceNone {
		t.Fatalf("src = %q, want %q", src, SourceNone)
	}
}

func TestStatusReportsPresenceWithoutValue(t *testing.T) {
	store := newFakeStore(map[string]string{SMTPPassword: "top-secret"})

	st, err := Status(store, SMTPPassword, "")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Present || st.Source != SourceStore {
		t.Fatalf("got %+v, want present from %q", st, SourceStore)
	}

	st, err = Status(store, SMTPPassword, "from-env")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Present || st.Source != SourceEnv {
		t.Fatalf("got %+v, want present from %q", st, SourceEnv)
	}

	st, err = Status(newFakeStore(nil), SMTPPassword, "")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Present || st.Source != SourceNone {
		t.Fatalf("got %+v, want absent", st)
	}
}

func TestStatusPropagatesStoreFailure(t *testing.T) {
	st, err := Status(&fakeStore{err: errors.New("access denied")}, SMTPPassword, "")
	if err == nil {
		t.Fatal("want an error")
	}
	if st.Present || st.Source != SourceNone {
		t.Fatalf("got %+v, want absent", st)
	}
}
