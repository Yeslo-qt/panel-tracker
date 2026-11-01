package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"panel-tracker/internal/core"
)

const dispatchCols = `id, panel_id, recipients, subject, body, status, attempts, last_error, provider_id, created_by, panel_version, created_at, sent_at`

func scanDispatch(sc scanner) (core.Dispatch, error) {
	var (
		d      core.Dispatch
		status string
		sentAt *time.Time
	)
	if err := sc.Scan(&d.ID, &d.PanelID, &d.To, &d.Subject, &d.Body, &status, &d.Attempts, &d.LastError,
		&d.ProviderID, &d.CreatedBy, &d.PanelVersion, &d.CreatedAt, &sentAt); err != nil {
		return core.Dispatch{}, err
	}
	d.Status = core.DispatchStatus(status)
	if sentAt != nil {
		d.SentAt = *sentAt
	}
	return d, nil
}

// ── reads (DispatchReader) ──

func (s *Store) GetDispatch(ctx context.Context, id int64) (core.Dispatch, error) {
	d, err := scanDispatch(s.pool.QueryRow(ctx, `SELECT `+dispatchCols+` FROM dispatches WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Dispatch{}, fmt.Errorf("dispatch %d: %w", id, core.ErrNotFound)
	}
	if err != nil {
		return core.Dispatch{}, fmt.Errorf("get dispatch %d: %w", id, err)
	}
	return d, nil
}

func (s *Store) ListDispatches(ctx context.Context, panelID string, limit int) ([]core.Dispatch, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+dispatchCols+` FROM dispatches WHERE ($1 = '' OR panel_id = $1) ORDER BY id DESC LIMIT $2`, panelID, limit)
	if err != nil {
		return nil, fmt.Errorf("list dispatches: %w", err)
	}
	defer rows.Close()
	out := []core.Dispatch{}
	for rows.Next() {
		d, err := scanDispatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) OpenDispatchStates(ctx context.Context) (map[string]core.DispatchStatus, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT ON (panel_id) panel_id, status FROM dispatches
		  WHERE status IN ('queued', 'sending', 'unconfirmed', 'failed')
		  ORDER BY panel_id, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("open dispatch states: %w", err)
	}
	defer rows.Close()
	out := map[string]core.DispatchStatus{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = core.DispatchStatus(st)
	}
	return out, rows.Err()
}

// ── writes (core.Tx) ──

func (t *txn) InsertDispatch(ctx context.Context, d core.Dispatch) (int64, bool, error) {
	var id int64
	err := t.tx.QueryRow(ctx,
		`INSERT INTO dispatches (panel_id, recipients, subject, body, created_by, panel_version)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (panel_id) WHERE status IN ('queued', 'sending', 'unconfirmed') DO NOTHING
		 RETURNING id`,
		d.PanelID, d.To, d.Subject, d.Body, d.CreatedBy, d.PanelVersion).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("insert dispatch for %s: %w", d.PanelID, err)
	}
	return id, true, nil
}

func (t *txn) GetDispatch(ctx context.Context, id int64) (core.Dispatch, error) {
	d, err := scanDispatch(t.tx.QueryRow(ctx, `SELECT `+dispatchCols+` FROM dispatches WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Dispatch{}, fmt.Errorf("dispatch %d: %w", id, core.ErrNotFound)
	}
	if err != nil {
		return core.Dispatch{}, fmt.Errorf("lock dispatch %d: %w", id, err)
	}
	return d, nil
}

func (t *txn) SetDispatchState(ctx context.Context, id int64, expect, to core.DispatchStatus, errText, providerID string, countAttempt bool) (bool, error) {
	tag, err := t.tx.Exec(ctx,
		`UPDATE dispatches
		    SET status      = $3,
		        last_error  = $4,
		        provider_id = CASE WHEN $5 <> '' THEN $5 ELSE provider_id END,
		        attempts    = attempts + CASE WHEN $6 THEN 1 ELSE 0 END,
		        updated_at  = now(),
		        sent_at     = CASE WHEN $3 = 'sent' THEN now() ELSE sent_at END
		  WHERE id = $1 AND status = $2`,
		id, string(expect), string(to), errText, providerID, countAttempt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // dispatches_one_open_idx
			return false, fmt.Errorf("another dispatch of this panel is still open: %w", core.ErrExists)
		}
		return false, fmt.Errorf("set dispatch %d to %s: %w", id, to, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (t *txn) RegisterIntake(ctx context.Context, source, fingerprint, name string) (bool, error) {
	tag, err := t.tx.Exec(ctx,
		`INSERT INTO intake_files (source, fingerprint, name) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		source, fingerprint, name)
	if err != nil {
		return false, fmt.Errorf("register intake: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (t *txn) SetIntakeOutcome(ctx context.Context, source, fingerprint, panelID, outcome, message string) error {
	if _, err := t.tx.Exec(ctx,
		`UPDATE intake_files SET panel_id = $3, outcome = $4, message = $5, updated_at = now()
		  WHERE source = $1 AND fingerprint = $2`,
		source, fingerprint, panelID, outcome, message); err != nil {
		return fmt.Errorf("set intake outcome: %w", err)
	}
	return nil
}
