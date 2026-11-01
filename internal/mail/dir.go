package mail

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"panel-tracker/internal/core"
)

// Dir writes every message as an .eml file into a folder instead of sending it. Use it to try the
// whole "Send to Client" flow without a mail account: double-click the file to read it in Outlook.
type Dir struct {
	Path     string
	From     string
	MaxBytes int64
}

func (d *Dir) Name() string  { return "dir" }
func (d *Dir) Enabled() bool { return d != nil && d.Path != "" }

func (d *Dir) Send(_ context.Context, m core.Message) (core.Receipt, error) {
	from := d.From
	if from == "" {
		from = "panel-tracker@localhost"
	}
	data, err := buildMIME(from, m, time.Now(), "localhost", d.MaxBytes)
	if err != nil {
		return core.Receipt{}, err
	}
	if err := os.MkdirAll(d.Path, 0o755); err != nil {
		return core.Receipt{}, temp(fmt.Errorf("create %s: %w", d.Path, err))
	}
	name := messageIDLocal(m.ID) + ".eml"
	tmp := filepath.Join(d.Path, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return core.Receipt{}, temp(err)
	}
	if err := os.Rename(tmp, filepath.Join(d.Path, name)); err != nil {
		_ = os.Remove(tmp)
		return core.Receipt{}, temp(err)
	}
	return core.Receipt{ProviderID: name}, nil
}
