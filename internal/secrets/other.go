//go:build !windows

package secrets

// StoreAvailable reports whether this platform has a secure secret store.
func StoreAvailable() bool { return false }

// Open returns a stub: Resolve and Status treat ErrUnsupported as "unset", so the application
// still builds and runs (without secure secret storage) on other platforms.
func Open() Store { return unavailable{} }

type unavailable struct{}

func (unavailable) Get(string) (string, error) { return "", ErrUnsupported }
func (unavailable) Set(string, string) error   { return ErrUnsupported }
func (unavailable) Delete(string) error        { return ErrUnsupported }
