package compare

import "fmt"

// FilePath returns the real path of a file the user picked in a native dialog. It is used to copy
// that file into a panel; the UI only ever supplies the opaque handle id.
func (r *Registry) FilePath(id string) (string, error) {
	h, err := r.get(id)
	if err != nil {
		return "", err
	}
	if h.Kind != "file" {
		return "", fmt.Errorf("%w: %s is not a file", ErrWrongKind, h.Name)
	}
	return h.Path, nil
}
