package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// IntakeRequest describes a file that arrived in a drop folder (network share, Nextcloud, Yandex
// Disk …). The folder adapter (internal/intake) detects it and waits until it is stable.
type IntakeRequest struct {
	Source      string // drop-folder name
	Path        string
	Name        string
	Fingerprint string // identifies THIS arrival: source + name + size + modification time
	PanelID     string // parsed from the file name; empty when the name has no panel number
	Target      Status // status the folder stands for, e.g. ready_to_send
	Mode        string // "move" or "copy"
	Create      bool   // register unknown panels
	Node        string // this machine: it alone can see the path, so the job is pinned to it
}

// IntakeOutcome tells the adapter what happened.
type IntakeOutcome struct {
	Outcome string // queued | duplicate | ignored | rejected
	Message string
}

// IntakeFile turns an arrival into DATABASE state first: in one transaction it records the file
// (idempotently), registers or moves the panel and queues the job that takes the file into the
// panel's folder. The physical copy happens afterwards in the worker, with retries and rollback.
func (s *Service) IntakeFile(ctx context.Context, r IntakeRequest) (IntakeOutcome, error) {
	actor := "intake:" + r.Source
	var out IntakeOutcome
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		out = IntakeOutcome{}
		first, err := tx.RegisterIntake(ctx, r.Source, r.Fingerprint, r.Name)
		if err != nil {
			return err
		}
		if !first {
			out = IntakeOutcome{Outcome: "duplicate"}
			return nil
		}
		finish := func(outcome, msg, panel string) error {
			out = IntakeOutcome{Outcome: outcome, Message: msg}
			return tx.SetIntakeOutcome(ctx, r.Source, r.Fingerprint, panel, outcome, msg)
		}
		if r.PanelID == "" {
			return finish("ignored", "the file name has no panel number", "")
		}
		locked, err := tx.LockPanels(ctx, []string{r.PanelID})
		if err != nil {
			return err
		}
		p, exists := locked[r.PanelID]
		var from Status
		switch {
		case !exists && !r.Create:
			return finish("ignored", "unknown panel "+r.PanelID, r.PanelID)
		case !exists:
			if _, err := tx.InsertPanel(ctx, Panel{ID: r.PanelID, Status: r.Target, UpdatedBy: actor}); err != nil {
				return err
			}
		case p.Status != r.Target:
			if err := s.machine.Check(p.Status, r.Target); err != nil {
				return finish("rejected", err.Error(), r.PanelID)
			}
			from = p.Status
			if _, err := tx.SetStatus(ctx, p.ID, r.Target, p.Version, false); err != nil {
				return err
			}
		}
		if err := tx.Enqueue(ctx, NewJob{Kind: JobAdoptFile, PanelID: r.PanelID, Node: r.Node, Payload: JobPayload{
			From: from, To: r.Target, Actor: actor, Source: r.Source, Path: r.Path, Name: r.Name, Mode: r.Mode, Fingerprint: r.Fingerprint,
		}}); err != nil {
			return err
		}
		return finish("queued", "", r.PanelID)
	})
	if err != nil {
		s.log.Error("intake failed",
			"op", "intake", "worker", "intake", "panel_number", r.PanelID, "source", r.Source, "err", err)
		return IntakeOutcome{}, fmt.Errorf("intake %s: %w", r.Name, err)
	}
	if out.Outcome == "queued" {
		s.log.Debug("intake queued",
			"op", "intake", "worker", "intake", "panel_number", r.PanelID, "source", r.Source, "status_to", string(r.Target))
		s.kick()
	} else {
		s.log.Info("intake skipped",
			"op", "intake", "worker", "intake", "panel_number", r.PanelID, "source", r.Source, "outcome", out.Outcome)
	}
	return out, nil
}

// handleAdopt takes the arrived file into the panel's folder. It is idempotent (AdoptFile reuses an
// identical copy) and runs only on the machine that saw the file.
func (a *Automation) handleAdopt(ctx context.Context, j Job) error {
	pl, err := decode(j)
	if err != nil {
		return err
	}
	p, err := a.panels.GetPanel(ctx, j.PanelID)
	if errors.Is(err, ErrNotFound) {
		return a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
			if err := tx.SetIntakeOutcome(ctx, pl.Source, pl.Fingerprint, j.PanelID, "failed", "the panel was deleted"); err != nil {
				return err
			}
			return tx.CompleteJob(ctx, j.ID)
		})
	}
	if err != nil {
		return err
	}
	dst, aerr := a.router.AdoptFile(ctx, j.PanelID, pl.Path, p.Status, pl.Mode) // the CURRENT status wins
	if aerr != nil {
		return aerr
	}
	err = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := tx.AppendHistory(ctx, HistoryEntry{Actor: firstNonEmpty(pl.Actor, actorAutomation), Action: ActionFileAdopted, PanelID: j.PanelID,
			Details: fmt.Sprintf("%s: %s -> %s", pl.Source, pl.Name, filepath.Base(dst))}); err != nil {
			return err
		}
		if err := tx.SetIntakeOutcome(ctx, pl.Source, pl.Fingerprint, j.PanelID, "done", filepath.Base(dst)); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
	if err == nil {
		a.log.Info("drop-folder file adopted",
			"op", "intake_adopt", "worker", "automation", "panel_number", j.PanelID,
			"source", pl.Source, "status_to", string(p.Status))
	}
	return err
}
