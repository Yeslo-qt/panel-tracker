//go:build windows

package secrets

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

// TestCredentialManagerRoundTrip touches the real Windows Credential Manager, so it is opt-in:
//
//	$env:PT_TEST_CREDENTIALS = "1"; go test ./internal/secrets -run TestCredentialManagerRoundTrip
//
// The entry is unique per process and removed afterwards.
func TestCredentialManagerRoundTrip(t *testing.T) {
	if os.Getenv("PT_TEST_CREDENTIALS") == "" {
		t.Skip("set PT_TEST_CREDENTIALS=1 to exercise the real Windows Credential Manager")
	}
	if !StoreAvailable() {
		t.Fatal("StoreAvailable() = false on Windows")
	}

	st := Open()
	name := fmt.Sprintf("PT_TEST_ROUNDTRIP_%d", os.Getpid())
	t.Cleanup(func() { _ = st.Delete(name) })

	if _, err := st.Get(name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get on a missing entry = %v, want ErrNotFound", err)
	}
	if err := st.Set(name, "s3cret-value"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	v, err := st.Get(name)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if v != "s3cret-value" {
		t.Fatalf("Get = %q, want s3cret-value", v)
	}
	if err := st.Delete(name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
}
