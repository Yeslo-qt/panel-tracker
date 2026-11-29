package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"
)

const actorAutomation = "automation"

// AutomationConfig tunes the background worker. Zero values get sensible defaults.
type AutomationConfig struct {
	Node           string        // this machine; jobs pinned to it (drop folders) run only here (default: host name)
	WorkerID       string        // unique per process (shown in outbox.locked_by)
	PollEvery      time.Duration // how often to look for jobs even without a wake-up (default 5s)
	Lease          time.Duration // how long a claimed job is reserved (default 2m)
	MaxAttempts    int           // tries per job before giving up (default 4)
	BackoffBase    time.Duration // delay before retry n is BackoffBase * 2^(n-1) (default 5s, capped at 5m)
	Rollback       bool          // when files cannot be moved, put the status back (default false = flag only)
	DriftPolicy    string        // files in the wrong folder: "report" (default) | "correct" | "off"
	ReconcileEvery time.Duration // default 1m
	StuckAfter     time.Duration // default 2m
	Batch          int           // jobs per claim (default 10)
}

func (c *AutomationConfig) defaults() {
	if c.Node == "" {
		c.Node, _ = os.Hostname()
	}
	if c.WorkerID == "" {
		c.WorkerID = "worker"
	}
	if c.PollEvery <= 0 {
		c.PollEvery = 5 * time.Second
	}
	if c.Lease <= 0 {
		c.Lease = 2 * time.Minute
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 4
	}
	if c.BackoffBase <= 0 {
		c.BackoffBase = 5 * time.Second
	}
	if c.DriftPolicy == "" {
		c.DriftPolicy = "report"
	}
	if c.ReconcileEvery <= 0 {
		c.ReconcileEvery = time.Minute
	}
	if c.StuckAfter <= 0 {
		c.StuckAfter = 2 * time.Minute
	}
	if c.Batch <= 0 {
		c.Batch = 10
	}
}

// Handler executes one job kind. It must be idempotent and must finish its job itself (CompleteJob
// in the same transaction as its database effects). Returning an error schedules a retry; wrap it
// with permanent() to give up at once.
type Handler func(ctx context.Context, j Job) error

// Automation is the workflow engine. TRIGGERS are database events (status changes, intake, send
// requests) that leave jobs in the outbox; ACTIONS are Handlers registered per job kind. Neither
// side knows the other: add a connector by registering a handler and enqueueing its job kind.
//
// Files are a PROJECTION of the database: the worker makes them match, never the other way round.
type Automation struct {
	cfg      AutomationConfig
	uow      UnitOfWork
	queue    JobQueue
	panels   PanelReader
	router   FileRouter
	hook     Webhook
	sender   MessageSender
	log      *slog.Logger
	wake     chan struct{}
	handlers map[JobKind]Handler
	reported map[string]bool // drift already logged; touched only by the Run goroutine
}

func NewAutomation(cfg AutomationConfig, uow UnitOfWork, queue JobQueue, panels PanelReader, router FileRouter, hook Webhook, log *slog.Logger) *Automation {
	cfg.defaults()
	if log == nil {
		log = slog.Default()
	}
	a := &Automation{
		cfg: cfg, uow: uow, queue: queue, panels: panels, router: router, hook: hook, log: log,
		wake: make(chan struct{}, 1), reported: make(map[string]bool),
	}
	a.handlers = map[JobKind]Handler{
		JobRouteFiles:   a.handleRoute,
		JobTrashFiles:   a.handleTrash,
		JobWebhook:      a.handleWebhook,
		JobDispatchSend: a.handleDispatch,
		JobAdoptFile:    a.handleAdopt,
	}
	return a
}

// SetSender plugs in the e-mail connector used by dispatch.send jobs.
func (a *Automation) SetSender(s MessageSender) { a.sender = s }

// Register adds or replaces the handler of a job kind (extension point for new connectors).
func (a *Automation) Register(kind JobKind, h Handler) { a.handlers[kind] = h }

// Wake asks the worker to look for jobs now. Never blocks; safe on a nil receiver.
func (a *Automation) Wake() {
	if a == nil {
		return
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Run blocks until ctx is cancelled.
func (a *Automation) Run(ctx context.Context) error {
	a.log.Info("automation worker started",
		"worker", "automation", "node", a.cfg.Node, "poll", a.cfg.PollEvery, "lease", a.cfg.Lease)
	defer a.log.Info("automation worker stopped", "worker", "automation")
	poll := time.NewTicker(a.cfg.PollEvery)
	defer poll.Stop()
	rec := time.NewTicker(a.cfg.ReconcileEvery)
	defer rec.Stop()
	purge := time.NewTicker(time.Hour)
	defer purge.Stop()

	a.RunOnce(ctx)
	a.reconcile(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-a.wake:
			a.RunOnce(ctx)
		case <-poll.C:
			a.RunOnce(ctx)
		case <-rec.C:
			a.reconcile(ctx)
		case <-purge.C:
			a.purge(ctx)
		}
	}
}

// RunOnce processes every job that is runnable right now, then returns.
func (a *Automation) RunOnce(ctx context.Context) {
	for ctx.Err() == nil {
		jobs, err := a.queue.ClaimJobs(ctx, a.cfg.Node, a.cfg.WorkerID, a.cfg.Batch, a.cfg.Lease)
		if err != nil {
			a.log.Error("claim jobs", "err", err)
			return
		}
		if len(jobs) == 0 {
			return
		}
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			a.process(ctx, j)
		}
	}
}

type permanentError struct{ error }

func permanent(err error) error { return permanentError{err} }

func (a *Automation) process(ctx context.Context, j Job) {
	a.log.Debug("job started",
		"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID, "job", j.ID, "attempt", j.Attempts)
	h, ok := a.handlers[j.Kind]
	if !ok {
		a.fail(ctx, j, permanent(fmt.Errorf("no handler for job kind %q", j.Kind)))
		return
	}
	if err := h(ctx, j); err != nil {
		a.fail(ctx, j, err)
		return
	}
	a.log.Debug("job finished",
		"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID, "job", j.ID)
}

func decode(j Job) (JobPayload, error) {
	var pl JobPayload
	if len(j.Payload) > 0 {
		if err := json.Unmarshal(j.Payload, &pl); err != nil {
			return pl, permanent(fmt.Errorf("bad payload: %w", err))
		}
	}
	return pl, nil
}

func (a *Automation) complete(ctx context.Context, j Job) error {
	return a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error { return tx.CompleteJob(ctx, j.ID) })
}

func (a *Automation) logMoves(ctx context.Context, tx Tx, panelID string, moves []FileMove) error {
	for _, m := range moves {
		if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionFileMoved, PanelID: panelID, Details: m.From + " -> " + m.To}); err != nil {
			return err
		}
	}
	return nil
}

// handleRoute makes the files match the database. It is idempotent, and a job for an outdated
// status is dropped instead of executed (a newer job exists for the current one).
func (a *Automation) handleRoute(ctx context.Context, j Job) error {
	pl, err := decode(j)
	if err != nil {
		return err
	}
	p, err := a.panels.GetPanel(ctx, j.PanelID)
	if errors.Is(err, ErrNotFound) {
		return a.complete(ctx, j) // panel was deleted meanwhile
	}
	if err != nil {
		return err
	}
	if p.Status != pl.To {
		return a.complete(ctx, j) // superseded
	}

	moves, rerr := a.router.RouteToStatus(ctx, j.PanelID, pl.To)
	if rerr != nil {
		a.log.Error("file routing failed",
			"op", "route_files", "worker", "automation", "panel_number", j.PanelID,
			"status_from", string(pl.From), "status_to", string(pl.To), "moves", len(moves), "err", rerr)
		_ = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error { // keep a trace of partial progress
			return a.logMoves(ctx, tx, j.PanelID, moves)
		})
		return rerr
	}
	err = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := a.logMoves(ctx, tx, j.PanelID, moves); err != nil {
			return err
		}
		if err := tx.SetFSState(ctx, j.PanelID, FSSynced, "", pl.To); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
	if err == nil {
		a.log.Info("files routed",
			"op", "route_files", "worker", "automation", "panel_number", j.PanelID,
			"status_from", string(pl.From), "status_to", string(pl.To), "moves", len(moves))
	}
	return err
}

func (a *Automation) handleTrash(ctx context.Context, j Job) error {
	moves, err := a.router.TrashFiles(ctx, j.PanelID)
	if err != nil {
		a.log.Error("file trash failed",
			"op", "trash_files", "worker", "automation", "panel_number", j.PanelID, "moves", len(moves), "err", err)
		_ = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
			return a.logMoves(ctx, tx, j.PanelID, moves)
		})
		return err
	}
	err = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := a.logMoves(ctx, tx, j.PanelID, moves); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
	if err == nil {
		a.log.Info("files moved to trash",
			"op", "trash_files", "worker", "automation", "panel_number", j.PanelID, "moves", len(moves))
	}
	return err
}

func (a *Automation) handleWebhook(ctx context.Context, j Job) error {
	pl, err := decode(j)
	if err != nil {
		return err
	}
	if a.hook == nil || !a.hook.Enabled() {
		return a.complete(ctx, j)
	}
	p, err := a.panels.GetPanel(ctx, j.PanelID)
	if errors.Is(err, ErrNotFound) || (err == nil && p.Status != pl.To) {
		return a.complete(ctx, j) // the panel moved on: this notification would be a lie
	}
	if err != nil {
		return err
	}
	ev := WebhookEvent{Event: "panel." + string(pl.To), PanelID: j.PanelID, From: pl.From, To: pl.To, Version: pl.Version, Actor: pl.Actor, At: time.Now().UTC()}
	if err := a.hook.Send(ctx, ev); err != nil {
		a.log.Error("webhook failed",
			"op", "webhook", "worker", "automation", "panel_number", j.PanelID,
			"status_from", string(pl.From), "status_to", string(pl.To), "event", ev.Event, "err", err)
		return err
	}
	err = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionWebhookSent, PanelID: j.PanelID, To: pl.To, Details: ev.Event}); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
	if err == nil {
		a.log.Info("webhook sent",
			"op", "webhook", "worker", "automation", "panel_number", j.PanelID,
			"status_from", string(pl.From), "status_to", string(pl.To), "event", ev.Event)
	}
	return err
}

// fail decides between a retry with exponential backoff and giving up.
func (a *Automation) fail(ctx context.Context, j Job, cause error) {
	msg := truncate(cause.Error(), 500)
	var perm permanentError
	if !errors.As(cause, &perm) && j.Attempts < a.cfg.MaxAttempts {
		delay := a.cfg.BackoffBase << uint(max(j.Attempts-1, 0))
		if delay > 5*time.Minute {
			delay = 5 * time.Minute
		}
		a.log.Warn("job failed, retry scheduled",
			"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID, "job", j.ID,
			"attempt", j.Attempts, "max_attempts", a.cfg.MaxAttempts, "retry_in", delay, "err", cause)
		pl, _ := decode(j)
		err := a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
			if j.Kind == JobRouteFiles && pl.To.Valid() {
				if err := tx.SetFSState(ctx, j.PanelID, FSPending, msg, pl.To); err != nil { // UI shows "retrying: …"
					return err
				}
			}
			if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionFileMoveFailed, PanelID: j.PanelID,
				Details: fmt.Sprintf("%s attempt %d/%d: %s", j.Kind, j.Attempts, a.cfg.MaxAttempts, msg)}); err != nil {
				return err
			}
			return tx.RetryJob(ctx, j.ID, time.Now().Add(delay), msg)
		})
		if err != nil {
			a.log.Error("schedule retry failed",
				"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID, "job", j.ID, "err", err)
		}
		return
	}
	a.giveUp(ctx, j, msg)
}

// giveUp ends a job for good and applies the failure policy of its kind in the SAME transaction:
//   - fs.route / intake.adopt: roll the status back (the trigger queues a compensating move) or flag the panel;
//   - dispatch.send: the dispatch fails and the panel stays exactly where it was (nothing was sent).
func (a *Automation) giveUp(ctx context.Context, j Job, msg string) {
	a.log.Error("job failed for good",
		"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID,
		"job", j.ID, "attempts", j.Attempts, "err", msg)
	err := a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := tx.FailJob(ctx, j.ID, msg); err != nil {
			return err
		}
		pl, _ := decode(j)
		action := ActionFileMoveFailed
		if j.Kind == JobDispatchSend {
			action = ActionDispatchFailed
		}
		if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: action, PanelID: j.PanelID,
			Details: fmt.Sprintf("%s gave up after %d attempts: %s", j.Kind, j.Attempts, msg)}); err != nil {
			return err
		}
		switch j.Kind {
		case JobDispatchSend:
			_, err := tx.SetDispatchState(ctx, pl.DispatchID, DispatchQueued, DispatchFailed, msg, "", false)
			return err
		case JobAdoptFile:
			if err := tx.SetIntakeOutcome(ctx, pl.Source, pl.Fingerprint, j.PanelID, "failed", msg); err != nil {
				return err
			}
			return a.compensate(ctx, tx, j, pl, msg)
		case JobRouteFiles:
			return a.compensate(ctx, tx, j, pl, msg)
		}
		return nil
	})
	if err != nil {
		a.log.Error("give up job failed",
			"op", string(j.Kind), "worker", "automation", "panel_number", j.PanelID, "job", j.ID, "err", err)
	}
}

// compensate rolls the status back when the files could not follow it. It is optimistic: a newer
// change by somebody else is never undone. A compensating job that fails does not roll back again.
func (a *Automation) compensate(ctx context.Context, tx Tx, j Job, pl JobPayload, msg string) error {
	locked, err := tx.LockPanels(ctx, []string{j.PanelID})
	if err != nil {
		return err
	}
	p, ok := locked[j.PanelID]
	if !ok || p.Status != pl.To {
		return nil // deleted or already moved on: its own job takes care of the files
	}
	if a.cfg.Rollback && !pl.Compensation && pl.From.Valid() && pl.From != pl.To {
		if _, err := tx.SetStatus(ctx, p.ID, pl.From, p.Version, true); err != nil {
			return err
		}
		return tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionStatusRolledBack, PanelID: p.ID,
			From: pl.To, To: pl.From, Details: "files could not be moved: " + msg})
	}
	return tx.SetFSState(ctx, p.ID, FSFailed, msg, p.Status)
}

// reconcile repairs what events cannot: panels stuck in "pending" without a job, and (by policy)
// files that somebody moved by hand into a folder that does not match the database.
func (a *Automation) reconcile(ctx context.Context) {
	if stuck, err := a.queue.StuckPanels(ctx, a.cfg.StuckAfter); err != nil {
		a.log.Error("find stuck panels failed", "op", "reconcile", "worker", "automation", "err", err)
	} else {
		for _, p := range stuck {
			a.requeue(ctx, p)
		}
	}
	if a.cfg.DriftPolicy == "off" {
		return
	}
	panels, err := a.panels.ListPanels(ctx, PanelFilter{})
	if err != nil {
		a.log.Error("list panels for drift check failed", "op", "reconcile", "worker", "automation", "err", err)
		return
	}
	for _, p := range panels {
		if p.FSState != FSSynced || a.router.InPlace(p.ID, p.Status) {
			delete(a.reported, p.ID)
			continue
		}
		if a.cfg.DriftPolicy == "correct" {
			a.requeue(ctx, p)
		} else if !a.reported[p.ID] {
			a.reported[p.ID] = true
			a.log.Warn("files are not in the folder of the panel's status",
				"op", "reconcile", "worker", "automation", "panel_number", p.ID, "status_to", string(p.Status))
		}
	}
}

func (a *Automation) requeue(ctx context.Context, p Panel) {
	err := a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if err := tx.Enqueue(ctx, NewJob{Kind: JobRouteFiles, PanelID: p.ID, Payload: JobPayload{From: p.Status, To: p.Status, Version: p.Version}}); err != nil {
			return err
		}
		return tx.SetFSState(ctx, p.ID, FSPending, "", p.Status)
	})
	if err != nil {
		a.log.Error("requeue panel failed",
			"op", "requeue", "worker", "automation", "panel_number", p.ID, "err", err)
		return
	}
	a.log.Debug("panel requeued",
		"op", "requeue", "worker", "automation", "panel_number", p.ID, "status_to", string(p.Status))
	a.Wake()
}

func (a *Automation) purge(ctx context.Context) {
	err := a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		_, err := tx.PurgeJobs(ctx, time.Now().Add(-7*24*time.Hour))
		return err
	})
	if err != nil {
		a.log.Error("purge old jobs failed", "op", "purge", "worker", "automation", "err", err)
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
