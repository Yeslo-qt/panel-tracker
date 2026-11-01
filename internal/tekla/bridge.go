// Package tekla contains clients for the out-of-process .NET Tekla Open API bridge.
package tekla

import (
	"context"

	"panel-tracker/internal/core"
)

// Unavailable is the null-object bridge used when PT_TEKLA_URL is not configured.
type Unavailable struct{}

func NewUnavailable() Unavailable { return Unavailable{} }

func (Unavailable) Ping(context.Context) error { return core.ErrTeklaUnavailable }
func (Unavailable) SyncStatus(context.Context, core.TeklaSyncMode, []core.TeklaStatusItem) error {
	return core.ErrTeklaUnavailable
}
func (Unavailable) ClearStatus(context.Context, []string) error { return core.ErrTeklaUnavailable }
func (Unavailable) ReadGroups(context.Context) ([]string, error) {
	return nil, core.ErrTeklaUnavailable
}

var (
	_ core.TeklaBridge = Unavailable{}
	_ core.TeklaBridge = (*HTTPBridge)(nil)
)
