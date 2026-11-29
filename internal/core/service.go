package core

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"
)

// Deps are the collaborators of Service (all ports, no concrete adapters).
type Deps struct {
	UoW     UnitOfWork
	Panels  PanelReader
	History HistoryReader
	Router  FileRouter
	Tekla   TeklaBridge
	Machine *Machine
	Log     *slog.Logger

	Sender           MessageSender  // optional e-mail connector
	Dispatches       DispatchReader // reads of e-mail dispatches
	SentRequiresMail bool           // a plain status change to sent_to_client is refused: use SendToClient
}

// Service holds the use cases. Every write is ONE database transaction; the database reacts to it
// (history, outbox, notifications) and the Automation worker finishes the job (files, webhooks).
// Safe for concurrent use.
type Service struct {
	uow     UnitOfWork
	panels  PanelReader
	history HistoryReader
	router  FileRouter
	tekla   TeklaBridge
	machine *Machine
	log     *slog.Logger
	wake    func()

	sender           MessageSender
	dispatches       DispatchReader
	sentRequiresMail bool
}

func NewService(d Deps) *Service {
	m := d.Machine
	if m == nil {
		m = NewMachine(false)
	}
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		uow: d.UoW, panels: d.Panels, history: d.History, router: d.Router, tekla: d.Tekla, machine: m, log: log,
		sender: d.Sender, dispatches: d.Dispatches, sentRequiresMail: d.SentRequiresMail,
	}
}

// SetWake registers a callback that nudges the local worker right after a commit, so file moves
// start immediately instead of at the next poll.
func (s *Service) SetWake(f func()) { s.wake = f }

func (s *Service) kick() {
	if s.wake != nil {
		s.wake()
	}
}

func (s *Service) ListPanels(ctx context.Context, f PanelFilter) ([]Panel, error) {
	return s.panels.ListPanels(ctx, f)
}

func (s *Service) GetPanel(ctx context.Context, id string) (Panel, error) {
	return s.panels.GetPanel(ctx, id)
}

// HasPanels is used by the watcher to bootstrap an EMPTY database from the folder tree.
func (s *Service) HasPanels(ctx context.Context) (bool, error) {
	counts, err := s.panels.StatusCounts(ctx)
	if err != nil {
		return false, err
	}
	for _, n := range counts {
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) Progress(ctx context.Context) (Progress, error) {
	counts, err := s.panels.StatusCounts(ctx)
	if err != nil {
		return Progress{}, err
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	sent := counts[StatusSentToClient]
	pct := 0.0
	if total > 0 {
		pct = math.Round(float64(sent)*1000/float64(total)) / 10
	}
	return Progress{Total: total, Sent: sent, Percent: pct, Counts: counts}, nil
}

// ChangeStatus is the heart of the database-first flow:
//
//  1. one transaction locks the panels (FOR UPDATE, in id order), checks the state machine and
//     updates the status;
//  2. the triggers write history, queue the file move (and follow-up jobs) and NOTIFY, atomically;
//  3. after COMMIT the worker moves the files and reconciles the result (retry, rollback).
//
// Nothing outside PostgreSQL is touched before the commit, so there is nothing to undo when the
// transaction fails. Panels that are not allowed to move are reported as warnings; the rest go on.
func (s *Service) ChangeStatus(ctx context.Context, ids []string, to Status, actor string) (ChangeResult, error) {
	if !to.Valid() {
		return ChangeResult{}, fmt.Errorf("%w: %q", ErrInvalidStatus, to)
	}
	ids = uniqueIDs(ids)
	sort.Strings(ids)
	res := ChangeResult{Changes: []StatusChange{}, Warnings: []string{}}
	if len(ids) == 0 {
		return res, nil
	}

	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		res = ChangeResult{Changes: []StatusChange{}, Warnings: []string{}} // fn may be retried
		locked, err := tx.LockPanels(ctx, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			p, ok := locked[id]
			if !ok {
				res.Warnings = append(res.Warnings, id+": panel not found")
				continue
			}
			if p.Status == to {
				if p.FSState != FSSynced { // same status again = "fix the files"
					if err := s.requeueRoute(ctx, tx, p); err != nil {
						return err
					}
				}
				continue
			}
			if to == StatusSentToClient && s.sentRequiresMail {
				res.Warnings = append(res.Warnings, id+`: use "Send to Client": e-mail is configured, so a plain status change to Sent is disabled`)
				continue
			}
			if err := s.machine.Check(p.Status, to); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %v", id, err))
				continue
			}
			if _, err := tx.SetStatus(ctx, id, to, p.Version, false); err != nil {
				return err
			}
			res.Changes = append(res.Changes, StatusChange{PanelID: id, From: p.Status, To: to})
		}
		return nil
	})
	if err != nil {
		s.log.Error("change status failed",
			"op", "change_status", "actor", actor, "status_to", string(to), "panels", len(ids), "err", err)
		return ChangeResult{Changes: []StatusChange{}, Warnings: []string{}}, fmt.Errorf("change status: %w", err)
	}
	for _, ch := range res.Changes {
		s.log.Info("panel status changed",
			"op", "change_status", "actor", actor,
			"panel_number", ch.PanelID, "status_from", string(ch.From), "status_to", string(ch.To))
	}
	if len(res.Warnings) > 0 {
		s.log.Warn("change status skipped some panels",
			"op", "change_status", "actor", actor, "status_to", string(to),
			"skipped", len(res.Warnings))
	}
	if len(res.Changes) > 0 {
		s.kick()
	}
	return res, nil
}

// requeueRoute queues a fresh file move for a panel that is already in the right status.
func (s *Service) requeueRoute(ctx context.Context, tx Tx, p Panel) error {
	if err := tx.Enqueue(ctx, NewJob{Kind: JobRouteFiles, PanelID: p.ID,
		Payload: JobPayload{From: p.Status, To: p.Status, Version: p.Version}}); err != nil {
		return err
	}
	return tx.SetFSState(ctx, p.ID, FSPending, "", p.Status)
}

// RetryFileSync re-queues the file move of panels whose files are not in place ("Retry files").
func (s *Service) RetryFileSync(ctx context.Context, ids []string, actor string) (int, error) {
	ids = uniqueIDs(ids)
	sort.Strings(ids)
	if len(ids) == 0 {
		return 0, nil
	}
	n := 0
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		n = 0
		locked, err := tx.LockPanels(ctx, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			p, ok := locked[id]
			if !ok {
				continue
			}
			if err := s.requeueRoute(ctx, tx, p); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		s.log.Error("retry file sync failed", "op", "retry_file_sync", "actor", actor, "panels", len(ids), "err", err)
		return 0, fmt.Errorf("retry file sync: %w", err)
	}
	if n > 0 {
		s.log.Info("file sync requeued", "op", "retry_file_sync", "actor", actor, "panels", n)
		s.kick()
	}
	return n, nil
}

// EnsurePanel inserts the panel when absent (atomic INSERT … ON CONFLICT DO NOTHING, so two
// clients ingesting the same print cannot both win) and returns the stored row plus a created flag.
func (s *Service) EnsurePanel(ctx context.Context, panelID string, status Status, actor string) (Panel, bool, error) {
	if !status.Valid() {
		return Panel{}, false, fmt.Errorf("%w: %q", ErrInvalidStatus, status)
	}
	var created bool
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		c, err := tx.InsertPanel(ctx, Panel{ID: panelID, Status: status, UpdatedBy: actor})
		created = c
		return err
	})
	if err != nil {
		s.log.Error("ensure panel failed",
			"op", "ensure_panel", "panel_number", panelID, "status_to", string(status), "actor", actor, "err", err)
		return Panel{}, false, err
	}
	if created {
		s.log.Info("panel registered",
			"op", "ensure_panel", "panel_number", panelID, "status_to", string(status), "actor", actor)
	}
	p, err := s.panels.GetPanel(ctx, panelID)
	if err != nil {
		return Panel{}, false, err
	}
	return p, created, nil
}

// RecordEvent appends a free-form action to History.
func (s *Service) RecordEvent(ctx context.Context, action, panelID, actor, details string) error {
	return s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		return tx.AppendHistory(ctx, HistoryEntry{Actor: actor, Action: action, PanelID: panelID, Details: details})
	})
}

func (s *Service) History(ctx context.Context, limit int, panelID string) ([]HistoryEntry, error) {
	return s.history.List(ctx, limit, panelID)
}

// DailyStats returns per-employee stats; empty day means today (local time).
func (s *Service) DailyStats(ctx context.Context, day string) ([]DailyStat, error) {
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}
	return s.history.DailyStats(ctx, day)
}

// ── Tekla ──

func (s *Service) TeklaSync(ctx context.Context, mode TeklaSyncMode, ids []string, actor string) (int, error) {
	if mode != TeklaModeWrite && mode != TeklaModeUpdate {
		return 0, fmt.Errorf("unknown tekla sync mode %q", mode)
	}
	ids = uniqueIDs(ids)
	items := make([]TeklaStatusItem, 0, len(ids))
	for _, id := range ids {
		p, err := s.panels.GetPanel(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("panel %s: %w", id, err)
		}
		items = append(items, TeklaStatusItem{PanelID: p.ID, Status: p.Status})
	}
	if len(items) == 0 {
		return 0, nil
	}
	if err := s.tekla.SyncStatus(ctx, mode, items); err != nil {
		s.log.Error("tekla sync failed",
			"op", "tekla_sync", "actor", actor, "mode", string(mode), "panels", len(items), "err", err)
		return 0, err
	}
	s.log.Info("tekla status written", "op", "tekla_sync", "actor", actor, "mode", string(mode), "panels", len(items))
	s.record(ctx, ActionTeklaSync, "", actor, fmt.Sprintf("%s: %d panels", mode, len(items)))
	return len(items), nil
}

func (s *Service) TeklaClear(ctx context.Context, ids []string, actor string) (int, error) {
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return 0, nil
	}
	if err := s.tekla.ClearStatus(ctx, ids); err != nil {
		s.log.Error("tekla clear failed", "op", "tekla_clear", "actor", actor, "panels", len(ids), "err", err)
		return 0, err
	}
	s.log.Info("tekla status cleared", "op", "tekla_clear", "actor", actor, "panels", len(ids))
	s.record(ctx, ActionTeklaClear, "", actor, fmt.Sprintf("%d panels", len(ids)))
	return len(ids), nil
}

func (s *Service) TeklaReadGroups(ctx context.Context) ([]string, error) {
	ids, err := s.tekla.ReadGroups(ctx)
	if err != nil {
		s.log.Error("tekla read groups failed", "op", "tekla_read_groups", "err", err)
		return nil, err
	}
	s.log.Info("tekla groups read", "op", "tekla_read_groups", "panels", len(ids))
	return ids, nil
}

func (s *Service) record(ctx context.Context, action, panelID, actor, details string) {
	if err := s.RecordEvent(ctx, action, panelID, actor, details); err != nil {
		s.log.Error("write history", "op", "history", "action", action, "panel_number", panelID, "err", err)
	}
}

func uniqueIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
