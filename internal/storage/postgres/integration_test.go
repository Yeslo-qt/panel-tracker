package postgres

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"panel-tracker/internal/core"
)

// These tests need a PostgreSQL database; they are skipped unless PT_TEST_DATABASE_URL is set.
// The CI job provides one. WARNING: the tables are truncated, use a throw-away database.

type fakeRouter struct {
	mu       sync.Mutex
	routed   []string
	fail     error
	files    map[string][]string // Files() answers
	adoptErr error
	adopted  []string
}

func (f *fakeRouter) RouteToStatus(_ context.Context, id string, to core.Status) ([]core.FileMove, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	f.routed = append(f.routed, id+"->"+string(to))
	return []core.FileMove{{From: "a", To: "b"}}, nil
}
func (f *fakeRouter) TrashFiles(context.Context, string) ([]core.FileMove, error) { return nil, nil }
func (f *fakeRouter) ImportFile(context.Context, string, string, core.Status) (string, error) {
	return "", nil
}
func (f *fakeRouter) InPlace(string, core.Status) bool { return true }

func (f *fakeRouter) Files(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.files[id]...)
}

func (f *fakeRouter) AdoptFile(_ context.Context, id, src string, _ core.Status, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.adoptErr != nil {
		return "", f.adoptErr
	}
	f.adopted = append(f.adopted, id+"<-"+src)
	return "/status/" + id + ".pdf", nil
}

func (f *fakeRouter) adoptedCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.adopted...)
}

func (f *fakeRouter) routedCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.routed...)
}

func testStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("PT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PT_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, url, 4, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.pool.Exec(ctx, `TRUNCATE panels, history, outbox, dispatches, intake_files RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	return s
}

func newSvc(s *Store, r core.FileRouter) *core.Service {
	return core.NewService(core.Deps{UoW: s, Panels: s, History: s, Router: r, Machine: core.NewMachine(false)})
}

func TestMigrationsAreIdempotent(t *testing.T) {
	s := testStore(t)
	if err := s.migrate(context.Background()); err != nil {
		t.Fatalf("second migrate run failed: %v", err)
	}
}

func TestStatusChangeQueuesEffectsAndNotifies(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	svc := newSvc(s, &fakeRouter{})

	events := make(chan core.Event, 32)
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.Listen(lctx, events)
	time.Sleep(500 * time.Millisecond) // let LISTEN take effect

	if _, err := svc.CreatePanel(ctx, "N001", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	res, err := svc.ChangeStatus(ctx, []string{"N001"}, core.StatusReadyToSend, "alice")
	if err != nil || len(res.Changes) != 1 {
		t.Fatalf("ChangeStatus: changes=%v warnings=%v err=%v", res.Changes, res.Warnings, err)
	}

	p, err := s.GetPanel(ctx, "N001")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != core.StatusReadyToSend || p.Version != 2 || p.FSState != core.FSPending {
		t.Fatalf("panel after change: %+v", p)
	}

	hist, err := s.List(ctx, 10, "N001")
	if err != nil {
		t.Fatal(err)
	}
	var logged bool
	for _, h := range hist {
		if h.Action == core.ActionStatusChanged && h.Actor == "alice" && h.From == core.StatusReadyToBackCheck && h.To == core.StatusReadyToSend {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("no status_changed history row: %+v", hist)
	}

	rows, err := s.pool.Query(ctx, `SELECT kind, status, after_job IS NOT NULL FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type job struct {
		kind, status string
		child        bool
	}
	var got []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.kind, &j.status, &j.child); err != nil {
			t.Fatal(err)
		}
		got = append(got, j)
	}
	want := []job{{"fs.route", "pending", false}, {"webhook", "pending", true}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("outbox = %+v, want %+v", got, want)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Kind == core.EventStatusChanged && ev.PanelID == "N001" && ev.Actor == "alice" && ev.To == core.StatusReadyToSend {
				return
			}
		case <-deadline:
			t.Fatal("no status_changed notification arrived")
		}
	}
}

func TestPlainSQLUpdateGetsTheSameReactions(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := newSvc(s, &fakeRouter{}).CreatePanel(ctx, "N002", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	// Somebody types SQL by hand: the database must react exactly as if the app had done it.
	if _, err := s.pool.Exec(ctx, `UPDATE panels SET status = 'sent_to_client' WHERE id = 'N002'`); err != nil {
		t.Fatal(err)
	}
	p, err := s.GetPanel(ctx, "N002")
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != 2 || p.FSState != core.FSPending {
		t.Fatalf("panel: %+v", p)
	}
	var jobs int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM outbox WHERE panel_id = 'N002' AND kind = 'fs.route'`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("fs.route jobs = %d, err = %v", jobs, err)
	}
	var actor string
	if err := s.pool.QueryRow(ctx, `SELECT actor FROM history WHERE panel_id = 'N002' AND action = 'status_changed'`).Scan(&actor); err != nil || actor == "" {
		t.Fatalf("history actor = %q, err = %v (the DB user should be recorded)", actor, err)
	}
}

func TestOptimisticConflict(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := newSvc(s, &fakeRouter{}).CreatePanel(ctx, "N003", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	err := s.Do(ctx, "bob", func(ctx context.Context, tx core.Tx) error {
		_, err := tx.SetStatus(ctx, "N003", core.StatusHold, 99, false) // stale version
		return err
	})
	if !errors.Is(err, core.ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestAutomationMovesFilesAndMarksPanelSynced(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{}
	svc := newSvc(s, router)
	if _, err := svc.CreatePanel(ctx, "N004", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ChangeStatus(ctx, []string{"N004"}, core.StatusReadyToSend, "alice"); err != nil {
		t.Fatal(err)
	}
	auto := core.NewAutomation(core.AutomationConfig{WorkerID: "test", BackoffBase: time.Millisecond}, s, s, s, router, nil, slog.Default())
	auto.RunOnce(ctx)

	if got := router.routedCopy(); len(got) != 1 || got[0] != "N004->ready_to_send" {
		t.Fatalf("routed = %v", got)
	}
	p, err := s.GetPanel(ctx, "N004")
	if err != nil {
		t.Fatal(err)
	}
	if p.FSState != core.FSSynced {
		t.Fatalf("fs_state = %s, want synced", p.FSState)
	}
	var open int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM outbox WHERE status <> 'done'`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("open jobs = %d, err = %v", open, err)
	}
}

func TestAutomationRollsBackWhenFilesCannotBeMoved(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{fail: errors.New("file is locked")}
	svc := newSvc(s, router)
	if _, err := svc.CreatePanel(ctx, "N005", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ChangeStatus(ctx, []string{"N005"}, core.StatusSentToClient, "alice"); err != nil {
		t.Fatal(err)
	}
	auto := core.NewAutomation(core.AutomationConfig{
		WorkerID: "test", MaxAttempts: 2, BackoffBase: time.Millisecond, Rollback: true,
	}, s, s, s, router, nil, slog.Default())
	for i := 0; i < 60; i++ { // attempts, backoff, rollback, compensating attempts
		auto.RunOnce(ctx)
		time.Sleep(10 * time.Millisecond)
	}

	p, err := s.GetPanel(ctx, "N005")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != core.StatusReadyToBackCheck {
		t.Fatalf("status = %s, want it rolled back to ready_to_back_check", p.Status)
	}
	if p.FSState != core.FSFailed {
		t.Fatalf("fs_state = %s, want failed (the compensating move failed too)", p.FSState)
	}
	var rolledBack int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM history WHERE panel_id = 'N005' AND action = 'status_rolled_back'`).Scan(&rolledBack); err != nil || rolledBack != 1 {
		t.Fatalf("status_rolled_back rows = %d, err = %v", rolledBack, err)
	}
	var hook string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM outbox WHERE kind = 'webhook'`).Scan(&hook); err != nil || hook != "cancelled" {
		t.Fatalf("webhook job status = %q, err = %v; a failed move must cancel the notification", hook, err)
	}
}
