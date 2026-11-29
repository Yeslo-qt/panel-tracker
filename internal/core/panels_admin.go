package core

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Safety rails for hand-made panels. They keep user input from breaking the tracker.
const (
	MaxTitleRunes  = 120
	MaxNoteRunes   = 2000
	MaxDeleteBatch = 200 // one "select all + Delete" can never wipe a whole project
)

// Letters of any alphabet (Cyrillic too) and digits; "." "_" "-" inside. No spaces, no "@", no path characters.
var panelIDRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._-]{0,31}$`)

// NormalizePanelID upper-cases and validates a user-supplied panel number.
func NormalizePanelID(raw string) (string, error) {
	id := strings.ToUpper(strings.TrimSpace(raw))
	if !panelIDRe.MatchString(id) {
		return "", fmt.Errorf("%w: use 1-32 characters: letters, digits, '.', '_' or '-', starting with a letter or digit", ErrInvalidID)
	}
	return id, nil
}

func hasControl(s string, allowWhitespace bool) bool {
	for _, r := range s {
		if unicode.IsControl(r) && !(allowWhitespace && (r == '\n' || r == '\r' || r == '\t')) {
			return true
		}
	}
	return false
}

func cleanMeta(title, note string) (string, string, error) {
	title = strings.TrimSpace(title)
	note = strings.TrimSpace(note)
	switch {
	case utf8.RuneCountInString(title) > MaxTitleRunes:
		return "", "", fmt.Errorf("%w: title is longer than %d characters", ErrInvalidInput, MaxTitleRunes)
	case utf8.RuneCountInString(note) > MaxNoteRunes:
		return "", "", fmt.Errorf("%w: note is longer than %d characters", ErrInvalidInput, MaxNoteRunes)
	case hasControl(title, false):
		return "", "", fmt.Errorf("%w: title contains control characters", ErrInvalidInput)
	case hasControl(note, true):
		return "", "", fmt.Errorf("%w: note contains control characters", ErrInvalidInput)
	}
	return title, note, nil
}

// DeleteResult tells the UI what happened to every requested panel.
type DeleteResult struct {
	Deleted  []string `json:"deleted"`
	Blocked  []string `json:"blocked"` // Locked / Hold panels wait for a second confirmation
	Warnings []string `json:"warnings"`
}

// CreatePanel adds a hand-made panel (task). It fails when the number is invalid or taken.
func (s *Service) CreatePanel(ctx context.Context, rawID, title, note string, status Status, actor string) (Panel, error) {
	id, err := NormalizePanelID(rawID)
	if err != nil {
		return Panel{}, err
	}
	if !status.Valid() {
		return Panel{}, fmt.Errorf("%w: %q", ErrInvalidStatus, status)
	}
	title, note, err = cleanMeta(title, note)
	if err != nil {
		return Panel{}, err
	}
	var created bool
	err = s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		c, err := tx.InsertPanel(ctx, Panel{ID: id, Title: title, Note: note, Manual: true, Status: status, UpdatedBy: actor})
		created = c
		return err
	})
	if err != nil {
		s.log.Error("create panel failed", "op", "create_panel", "panel_number", id, "actor", actor, "err", err)
		return Panel{}, err
	}
	if !created {
		return Panel{}, fmt.Errorf("panel %s: %w", id, ErrExists)
	}
	p, err := s.panels.GetPanel(ctx, id)
	if err == nil {
		s.log.Info("panel created", "op", "create_panel", "panel_number", id, "status_to", string(status), "actor", actor)
	}
	return p, err
}

// UpdatePanel edits title and note. The number and the status are changed elsewhere on purpose.
func (s *Service) UpdatePanel(ctx context.Context, rawID, title, note, actor string) (Panel, error) {
	id := strings.TrimSpace(rawID)
	title, note, err := cleanMeta(title, note)
	if err != nil {
		return Panel{}, err
	}
	err = s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		return tx.UpdateMeta(ctx, id, title, note)
	})
	if err != nil {
		s.log.Error("update panel failed", "op", "update_panel", "panel_number", id, "actor", actor, "err", err)
		return Panel{}, err
	}
	p, err := s.panels.GetPanel(ctx, id)
	if err == nil {
		s.log.Info("panel updated", "op", "update_panel", "panel_number", id, "actor", actor)
	}
	return p, err
}

// DeletePanels removes panels in one transaction. Database first: the rows disappear and a
// fs.trash job is queued atomically; the worker then moves the files to 99_Trash (nothing is
// erased), so a locked file can never prevent a delete. Locked / Hold panels are reported in
// Blocked unless includeLocked is true (the UI asks for a second confirmation first).
func (s *Service) DeletePanels(ctx context.Context, ids []string, includeLocked bool, actor string) (DeleteResult, error) {
	res := DeleteResult{Deleted: []string{}, Blocked: []string{}, Warnings: []string{}}
	ids = uniqueIDs(ids)
	sort.Strings(ids)
	if len(ids) > MaxDeleteBatch {
		return res, fmt.Errorf("%w: too many panels at once (%d); delete at most %d per operation", ErrInvalidInput, len(ids), MaxDeleteBatch)
	}
	if len(ids) == 0 {
		return res, nil
	}
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		res.Deleted, res.Blocked = []string{}, []string{} // fn may be retried
		locked, err := tx.LockPanels(ctx, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			p, ok := locked[id]
			if !ok {
				continue
			}
			if p.Status == StatusHold && !includeLocked {
				res.Blocked = append(res.Blocked, id)
				continue
			}
			if _, err := tx.DeletePanel(ctx, id); err != nil {
				return err
			}
			if err := tx.Enqueue(ctx, NewJob{Kind: JobTrashFiles, PanelID: id}); err != nil {
				return err
			}
			res.Deleted = append(res.Deleted, id)
		}
		return nil
	})
	if err != nil {
		s.log.Error("delete panels failed", "op", "delete_panels", "actor", actor, "panels", len(ids), "err", err)
		return res, fmt.Errorf("delete panels: %w", err)
	}
	if len(res.Deleted) > 0 {
		s.log.Info("panels deleted", "op", "delete_panels", "actor", actor, "panels", len(res.Deleted), "blocked", len(res.Blocked))
		s.kick()
	}
	return res, nil
}
