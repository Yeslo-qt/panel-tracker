package postgres

import (
	"context"
	"fmt"
	"sort"
	"time"

	"panel-tracker/internal/core"
)

// claimSQL leases up to $3 runnable jobs for $2 seconds. FOR UPDATE SKIP LOCKED lets any number of
// workers poll the same table without blocking each other or taking the same job twice; a crashed
// worker simply lets its lease expire. A panel never has two jobs in flight, and a job with
// after_job waits until its parent is done. A job pinned to a node ($4) is leased only by that node.
const claimSQL = `
UPDATE outbox o
   SET attempts = o.attempts + 1, locked_by = $1, locked_until = now() + make_interval(secs => $2)
 WHERE o.id IN (
        SELECT c.id FROM outbox c
         WHERE c.status = 'pending'
           AND c.run_at <= now()
           AND (c.node = '' OR c.node = $4)
           AND (c.locked_until IS NULL OR c.locked_until < now())
           AND (c.after_job IS NULL
                OR EXISTS (SELECT 1 FROM outbox d WHERE d.id = c.after_job AND d.status = 'done'))
           AND NOT EXISTS (SELECT 1 FROM outbox x
                            WHERE x.panel_id = c.panel_id AND x.id <> c.id
                              AND x.status = 'pending' AND x.locked_until > now())
         ORDER BY c.id
         LIMIT $3
         FOR UPDATE OF c SKIP LOCKED)
RETURNING o.id, o.kind, o.panel_id, o.payload, o.attempts`

func (s *Store) ClaimJobs(ctx context.Context, node, worker string, limit int, lease time.Duration) ([]core.Job, error) {
	rows, err := s.pool.Query(ctx, claimSQL, worker, lease.Seconds(), limit, node)
	if err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	defer rows.Close()
	var jobs []core.Job
	for rows.Next() {
		var (
			j       core.Job
			kind    string
			payload []byte
		)
		if err := rows.Scan(&j.ID, &kind, &j.PanelID, &payload, &j.Attempts); err != nil {
			return nil, fmt.Errorf("scan job: %w", err)
		}
		j.Kind = core.JobKind(kind)
		j.Payload = payload
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].ID < jobs[b].ID })
	return jobs, nil
}

// StuckPanels returns panels whose files are "pending" although no job is waiting for them
// (for example after a crash between two steps). The worker re-queues them.
func (s *Store) StuckPanels(ctx context.Context, olderThan time.Duration) ([]core.Panel, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+panelCols+` FROM panels p
		  WHERE p.fs_state = 'pending'
		    AND p.updated_at < now() - make_interval(secs => $1)
		    AND NOT EXISTS (SELECT 1 FROM outbox o WHERE o.panel_id = p.id AND o.status = 'pending')`,
		olderThan.Seconds())
	if err != nil {
		return nil, fmt.Errorf("stuck panels: %w", err)
	}
	defer rows.Close()
	var out []core.Panel
	for rows.Next() {
		p, err := scanPanel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
