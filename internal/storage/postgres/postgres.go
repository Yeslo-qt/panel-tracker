// Package postgres is the PostgreSQL adapter (jackc/pgx v5). It implements the core ports:
// UnitOfWork (one transaction), PanelReader, HistoryReader and JobQueue, and exposes the
// LISTEN/NOTIFY event stream. The schema and all change-reactions live in migrations/.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"panel-tracker/internal/core"
)

// Channel is the NOTIFY channel used by the triggers in 0001_init.sql.
const Channel = "panel_events"

type Store struct {
	pool *pgxpool.Pool
	cfg  *pgxpool.Config
	log  *slog.Logger
}

// Open connects, verifies the connection and applies pending migrations.
func Open(ctx context.Context, url string, maxConns int, log *slog.Logger) (*Store, error) {
	if log == nil {
		log = slog.Default()
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse PT_DATABASE_URL: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = int32(maxConns)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "panel-tracker"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create connection pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("cannot reach PostgreSQL (check PT_DATABASE_URL, the server and the firewall): %w", err)
	}
	s := &Store{pool: pool, cfg: cfg, log: log}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	s.log.Info("postgres connected", "op", "db_open", "worker", "postgres", "max_conns", cfg.MaxConns)
	return s, nil
}

func (s *Store) Close() { s.pool.Close() }

// ── reads ──

const panelCols = `id, project, title, note, manual, status, version, fs_state, fs_error, updated_by, updated_at, created_at`

type scanner interface{ Scan(dest ...any) error }

func scanPanel(sc scanner) (core.Panel, error) {
	var (
		p               core.Panel
		status, fsState string
	)
	if err := sc.Scan(&p.ID, &p.Project, &p.Title, &p.Note, &p.Manual, &status, &p.Version,
		&fsState, &p.FSError, &p.UpdatedBy, &p.UpdatedAt, &p.CreatedAt); err != nil {
		return core.Panel{}, err
	}
	p.Status = core.Status(status)
	p.FSState = core.FSState(fsState)
	return p, nil
}

func (s *Store) GetPanel(ctx context.Context, id string) (core.Panel, error) {
	p, err := scanPanel(s.pool.QueryRow(ctx, `SELECT `+panelCols+` FROM panels WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Panel{}, fmt.Errorf("panel %s: %w", id, core.ErrNotFound)
	}
	if err != nil {
		return core.Panel{}, fmt.Errorf("get panel %s: %w", id, err)
	}
	return p, nil
}

func (s *Store) ListPanels(ctx context.Context, f core.PanelFilter) ([]core.Panel, error) {
	var (
		where []string
		args  []any
	)
	if q := strings.TrimSpace(f.Search); q != "" {
		args = append(args, "%"+escapeLike(q)+"%")
		where = append(where, fmt.Sprintf(`(id ILIKE $%d OR title ILIKE $%d)`, len(args), len(args)))
	}
	if len(f.Statuses) > 0 {
		names := make([]string, 0, len(f.Statuses))
		for _, st := range f.Statuses {
			names = append(names, string(st))
		}
		args = append(args, names)
		where = append(where, fmt.Sprintf(`status = ANY($%d)`, len(args)))
	}
	query := `SELECT ` + panelCols + ` FROM panels`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY id`

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list panels: %w", err)
	}
	defer rows.Close()
	out := []core.Panel{}
	for rows.Next() {
		p, err := scanPanel(rows)
		if err != nil {
			return nil, fmt.Errorf("scan panel: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// escapeLike neutralises LIKE wildcards; PostgreSQL's default escape character is a backslash.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (s *Store) StatusCounts(ctx context.Context) (map[core.Status]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT status, COUNT(*) FROM panels GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("status counts: %w", err)
	}
	defer rows.Close()
	out := make(map[core.Status]int, len(core.AllStatuses))
	for _, st := range core.AllStatuses {
		out[st] = 0
	}
	for rows.Next() {
		var (
			st string
			n  int
		)
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[core.Status(st)] = n
	}
	return out, rows.Err()
}

func (s *Store) List(ctx context.Context, limit int, panelID string) ([]core.HistoryEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, ts, actor, action, panel_id, from_status, to_status, details
		   FROM history WHERE ($2 = '' OR panel_id = $2) ORDER BY id DESC LIMIT $1`, limit, panelID)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}
	defer rows.Close()
	out := []core.HistoryEntry{}
	for rows.Next() {
		var (
			e        core.HistoryEntry
			from, to string
		)
		if err := rows.Scan(&e.ID, &e.Timestamp, &e.Actor, &e.Action, &e.PanelID, &from, &to, &e.Details); err != nil {
			return nil, err
		}
		e.From, e.To = core.Status(from), core.Status(to)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DailyStats counts status changes per employee for one local day. Automated actions
// (rollbacks by the worker) are not productivity and are excluded.
func (s *Store) DailyStats(ctx context.Context, day string) ([]core.DailyStat, error) {
	start, err := time.ParseInLocation("2006-01-02", day, time.Local)
	if err != nil {
		return nil, fmt.Errorf("%w: day %q", core.ErrInvalidInput, day)
	}
	rows, err := s.pool.Query(ctx,
		`SELECT actor, COUNT(DISTINCT panel_id), COUNT(*) FROM history
		  WHERE action = $1 AND actor <> 'automation' AND ts >= $2 AND ts < $3
		  GROUP BY actor ORDER BY COUNT(*) DESC, actor`,
		core.ActionStatusChanged, start, start.AddDate(0, 0, 1))
	if err != nil {
		return nil, fmt.Errorf("daily stats: %w", err)
	}
	defer rows.Close()
	out := []core.DailyStat{}
	for rows.Next() {
		st := core.DailyStat{Day: day}
		if err := rows.Scan(&st.Actor, &st.Panels, &st.Changes); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
