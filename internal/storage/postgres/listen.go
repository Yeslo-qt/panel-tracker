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

// Listen streams the NOTIFY events of every connected client into out until ctx is cancelled.
// It holds one dedicated connection (LISTEN needs a session, a pool cannot be used), pings it
// every 30 s to notice dead links, and reconnects with exponential backoff. After a reconnect, or
// when out is full, it sends core.EventResync: notifications are not queued while disconnected,
// so the UI must reload instead of trusting its incremental view.
func (s *Store) Listen(ctx context.Context, out chan<- core.Event) {
	backoff := time.Second
	announce := false
	for ctx.Err() == nil {
		err := s.listenOnce(ctx, out, announce)
		announce = true
		if ctx.Err() != nil {
			return
		}
		s.log.Warn("postgres listener stopped, reconnecting",
			"op", "postgres_listen", "worker", "postgres", "err", err, "in", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (s *Store) listenOnce(ctx context.Context, out chan<- core.Event, announceResync bool) error {
	conn, err := pgx.ConnectConfig(ctx, s.cfg.ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("listener connect: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return fmt.Errorf("LISTEN: %w", err)
	}
	if announceResync {
		select {
		case out <- core.Event{Kind: core.EventResync}:
		case <-ctx.Done():
			return nil
		}
	}

	dropped := false
	for {
		waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := conn.WaitForNotification(waitCtx)
		cancel()

		switch {
		case err == nil:
			var ev core.Event
			if jerr := json.Unmarshal([]byte(n.Payload), &ev); jerr != nil {
				s.log.Warn("ignoring malformed notification", "op", "postgres_listen", "worker", "postgres", "err", jerr)
				continue
			}
			select {
			case out <- ev:
			default:
				dropped = true // consumer is too slow: ask the UI to reload instead of blocking
			}
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
			if perr := conn.Ping(ctx); perr != nil { // quiet period: prove the link is alive
				return fmt.Errorf("listener ping: %w", perr)
			}
		default:
			return fmt.Errorf("wait for notification: %w", err)
		}

		if dropped {
			select {
			case out <- core.Event{Kind: core.EventResync}:
				dropped = false
			default:
			}
		}
	}
}
