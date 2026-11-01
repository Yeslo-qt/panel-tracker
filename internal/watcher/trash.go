package watcher

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"panel-tracker/internal/core"
)

// TrashFiles implements core.FileRouter. Files are renamed with a timestamp so nothing is
// overwritten, and they can be restored by simply moving them back into a status folder.
func (s *Service) TrashFiles(ctx context.Context, panelID string) ([]core.FileMove, error) {
	if s.opts.TrashDir == "" {
		return nil, errors.New("trash folder is not configured")
	}
	defer s.locks.lock(panelID)()
	stamp := time.Now().Format("20060102-150405")
	var (
		moves []core.FileMove
		errs  []error
	)
	for i, p := range s.idx.paths(panelID) {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		name := fmt.Sprintf("%s_%d_%s", stamp, i, filepath.Base(p))
		s.led.mark(p, filepath.Join(s.opts.TrashDir, name))
		np, err := moveFileAs(p, s.opts.TrashDir, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.idx.remove(panelID, p)
		moves = append(moves, core.FileMove{From: p, To: np})
	}
	return moves, errors.Join(errs...)
}
