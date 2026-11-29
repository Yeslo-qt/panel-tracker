package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"panel-tracker/internal/core"
)

// Do runs fn inside ONE transaction (implements core.UnitOfWork). The acting user is stored in a
// transaction-local setting, so the triggers can attribute history rows and events to a person.
// Serialization failures and deadlocks are retried a few times; fn must therefore be repeatable.
func (s *Store) Do(ctx context.Context, actor string, fn func(context.Context, core.Tx) error) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = s.doOnce(ctx, actor, fn); err == nil {
			if attempt > 0 {
				s.log.Info("postgres transaction succeeded after a retry",
					"op", "db_transaction", "actor", actor, "attempt", attempt+1)
			}
			return nil
		}
		if !retryable(err) {
			s.log.Error("postgres transaction failed", "op", "db_transaction", "actor", actor, "err", err)
			return err
		}
		s.log.Warn("postgres transaction is retryable",
			"op", "db_transaction", "actor", actor, "attempt", attempt+1, "err", err)
	}
	s.log.Error("postgres transaction failed after retries",
		"op", "db_transaction", "actor", actor, "attempts", 3, "err", err)
	return err
}

func retryable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

func (s *Store) doOnce(ctx context.Context, actor string, fn func(context.Context, core.Tx) error) error {
	start := time.Now()
	t, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = t.Rollback(context.WithoutCancel(ctx)) }() // no-op after a successful Commit

	if _, err := t.Exec(ctx, `SELECT set_config('panel_tracker.actor', $1, true)`, actor); err != nil {
		return fmt.Errorf("set actor: %w", err)
	}
	if err := fn(ctx, &txn{tx: t}); err != nil {
		s.log.Debug("postgres transaction rolled back",
			"op", "db_transaction", "actor", actor, "duration_ms", time.Since(start).Milliseconds(), "err", err)
		return err
	}
	if err := t.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	s.log.Debug("postgres transaction committed",
		"op", "db_transaction", "actor", actor, "duration_ms", time.Since(start).Milliseconds())
	return nil
}

type txn struct{ tx pgx.Tx }

// LockPanels takes row locks in id order (no deadlocks between concurrent batches) so two users
// changing the same panel are serialised; the second one sees the first one's result.
func (t *txn) LockPanels(ctx context.Context, ids []string) (map[string]core.Panel, error) {
	rows, err := t.tx.Query(ctx, `SELECT `+panelCols+` FROM panels WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return nil, fmt.Errorf("lock panels: %w", err)
	}
	defer rows.Close()
	out := make(map[string]core.Panel, len(ids))
	for rows.Next() {
		p, err := scanPanel(rows)
		if err != nil {
			return nil, fmt.Errorf("scan panel: %w", err)
		}
		out[p.ID] = p
	}
	return out, rows.Err()
}

func (t *txn) InsertPanel(ctx context.Context, p core.Panel) (bool, error) {
	tag, err := t.tx.Exec(ctx,
		`INSERT INTO panels (id, project, title, note, manual, status, updated_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (id) DO NOTHING`,
		p.ID, p.Project, p.Title, p.Note, p.Manual, string(p.Status), p.UpdatedBy)
	if err != nil {
		return false, fmt.Errorf("insert panel %s: %w", p.ID, err)
	}
	return tag.RowsAffected() == 1, nil
}

// SetStatus is an optimistic update: it only succeeds if the panel still has expectedVersion.
// Version, fs_state, history, outbox jobs and NOTIFY are produced by the triggers.
// compensation marks a rollback: the trigger then skips follow-up effects such as webhooks.
func (t *txn) SetStatus(ctx context.Context, id string, to core.Status, expectedVersion int64, compensation bool) (core.Panel, error) {
	if compensation {
		if _, err := t.tx.Exec(ctx, `SELECT set_config('panel_tracker.compensation', 'on', true)`); err != nil {
			return core.Panel{}, fmt.Errorf("set compensation flag: %w", err)
		}
	}
	p, err := scanPanel(t.tx.QueryRow(ctx,
		`UPDATE panels SET status = $2 WHERE id = $1 AND version = $3 RETURNING `+panelCols,
		id, string(to), expectedVersion))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Panel{}, fmt.Errorf("panel %s: %w", id, core.ErrConflict)
	}
	if err != nil {
		return core.Panel{}, fmt.Errorf("set status of %s: %w", id, err)
	}
	if compensation {
		if _, err := t.tx.Exec(ctx, `SELECT set_config('panel_tracker.compensation', '', true)`); err != nil {
			return core.Panel{}, fmt.Errorf("clear compensation flag: %w", err)
		}
	}
	return p, nil
}

func (t *txn) UpdateMeta(ctx context.Context, id, title, note string) error {
	tag, err := t.tx.Exec(ctx, `UPDATE panels SET title = $2, note = $3 WHERE id = $1`, id, title, note)
	if err != nil {
		return fmt.Errorf("update panel %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("panel %s: %w", id, core.ErrNotFound)
	}
	return nil
}

func (t *txn) DeletePanel(ctx context.Context, id string) (bool, error) {
	tag, err := t.tx.Exec(ctx, `DELETE FROM panels WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("delete panel %s: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// SetFSState records how far the files are. It only applies while the panel is still in
// ifStatus, so a slow job for an old status can never overwrite the state of a newer one.
func (t *txn) SetFSState(ctx context.Context, id string, state core.FSState, errText string, ifStatus core.Status) error {
	if _, err := t.tx.Exec(ctx,
		`UPDATE panels SET fs_state = $2, fs_error = $3 WHERE id = $1 AND status = $4`,
		id, string(state), errText, string(ifStatus)); err != nil {
		return fmt.Errorf("set fs state of %s: %w", id, err)
	}
	return nil
}

func (t *txn) AppendHistory(ctx context.Context, e core.HistoryEntry) error {
	if _, err := t.tx.Exec(ctx,
		`INSERT INTO history (actor, action, panel_id, from_status, to_status, details)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		e.Actor, e.Action, e.PanelID, string(e.From), string(e.To), e.Details); err != nil {
		return fmt.Errorf("append history: %w", err)
	}
	return nil
}

func (t *txn) Enqueue(ctx context.Context, j core.NewJob) error {
	payload, err := json.Marshal(j.Payload)
	if err != nil {
		return fmt.Errorf("encode job payload: %w", err)
	}
	if _, err := t.tx.Exec(ctx,
		`INSERT INTO outbox (kind, panel_id, payload, node) VALUES ($1, $2, $3, $4)`,
		string(j.Kind), j.PanelID, payload, j.Node); err != nil {
		return fmt.Errorf("enqueue %s: %w", j.Kind, err)
	}
	return nil
}

func (t *txn) CompleteJob(ctx context.Context, id int64) error {
	_, err := t.tx.Exec(ctx,
		`UPDATE outbox SET status = 'done', locked_by = '', locked_until = NULL, last_error = '', finished_at = now() WHERE id = $1`, id)
	return err
}

func (t *txn) RetryJob(ctx context.Context, id int64, runAt time.Time, errText string) error {
	_, err := t.tx.Exec(ctx,
		`UPDATE outbox SET status = 'pending', run_at = $2, locked_by = '', locked_until = NULL, last_error = $3 WHERE id = $1`,
		id, runAt, errText)
	return err
}

// FailJob gives a job up and cancels everything that was waiting for it.
func (t *txn) FailJob(ctx context.Context, id int64, errText string) error {
	if _, err := t.tx.Exec(ctx,
		`UPDATE outbox SET status = 'failed', locked_by = '', locked_until = NULL, last_error = $2, finished_at = now() WHERE id = $1`,
		id, errText); err != nil {
		return err
	}
	_, err := t.tx.Exec(ctx,
		`UPDATE outbox SET status = 'cancelled', finished_at = now() WHERE after_job = $1 AND status = 'pending'`, id)
	return err
}

func (t *txn) PurgeJobs(ctx context.Context, olderThan time.Time) (int64, error) {
	tag, err := t.tx.Exec(ctx,
		`DELETE FROM outbox o
		  WHERE o.status IN ('done', 'failed', 'cancelled') AND o.finished_at < $1
		    AND NOT EXISTS (SELECT 1 FROM outbox c WHERE c.after_job = o.id AND c.status = 'pending')`, olderThan)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
