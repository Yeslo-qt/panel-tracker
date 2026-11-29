package core

import (
	"context"
	"path/filepath"
	"strings"
)

// AttachFile copies a file the user chose into the panel's current status folder and links it to
// the panel. It returns the name of the copy. The original file is never touched.
func (s *Service) AttachFile(ctx context.Context, rawID, srcPath, actor string) (string, error) {
	p, err := s.panels.GetPanel(ctx, strings.TrimSpace(rawID))
	if err != nil {
		return "", err
	}
	dst, err := s.router.ImportFile(ctx, p.ID, srcPath, p.Status)
	if err != nil {
		s.log.Error("attach file failed", "op", "attach_file", "panel_number", p.ID, "actor", actor, "err", err)
		return "", err
	}
	name := filepath.Base(dst)
	s.log.Info("file attached", "op", "attach_file", "panel_number", p.ID, "actor", actor)
	s.record(ctx, ActionFileAttached, p.ID, actor, name)
	return name, nil
}
