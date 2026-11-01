package postgres

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"panel-tracker/internal/core"
)

// Integration tests for "send first, commit after" and for the drop-folder intake.

type fakeSender struct {
	mu    sync.Mutex
	err   error
	sent  []core.Message
	calls int
}

func (f *fakeSender) Name() string  { return "fake" }
func (f *fakeSender) Enabled() bool { return true }
func (f *fakeSender) Send(_ context.Context, m core.Message) (core.Receipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return core.Receipt{}, f.err
	}
	f.sent = append(f.sent, m)
	return core.Receipt{ProviderID: "ok-" + m.ID}, nil
}
func (f *fakeSender) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }
func (f *fakeSender) stats() (calls, sent int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, len(f.sent)
}

func newWorkflow(t *testing.T, s *Store, r *fakeRouter, snd core.MessageSender, node string, rollback bool) (*core.Service, *core.Automation) {
	t.Helper()
	svc := core.NewService(core.Deps{UoW: s, Panels: s, History: s, Router: r, Machine: core.NewMachine(false), Sender: snd, Dispatches: s})
	auto := core.NewAutomation(core.AutomationConfig{
		Node: node, WorkerID: "test-" + node, MaxAttempts: 2, BackoffBase: time.Millisecond, Rollback: rollback,
	}, s, s, s, r, nil, slog.Default())
	auto.SetSender(snd)
	return svc, auto
}

// drain lets the worker finish everything, including retries with a millisecond backoff.
func drain(auto *core.Automation) {
	for i := 0; i < 60; i++ {
		auto.RunOnce(context.Background())
		time.Sleep(10 * time.Millisecond)
	}
}

func panelStatus(t *testing.T, s *Store, id string) core.Status {
	t.Helper()
	p, err := s.GetPanel(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p.Status
}

func latestDispatch(t *testing.T, s *Store, panel string) core.Dispatch {
	t.Helper()
	list, err := s.ListDispatches(context.Background(), panel, 5)
	if err != nil || len(list) == 0 {
		t.Fatalf("no dispatch for %s (err %v)", panel, err)
	}
	return list[0]
}

func countHistory(t *testing.T, s *Store, panel, action string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM history WHERE panel_id = $1 AND action = $2`, panel, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sendRequest(id string) core.SendRequest {
	return core.SendRequest{PanelIDs: []string{id}, To: []string{"client@example.com"}, Subject: "Drawings {panel}", Body: "hi"}
}

func TestSendToClientChangesStatusOnlyAfterTheMailWasAccepted(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{files: map[string][]string{"N010": {"/data/02_Ready_To_Send/N010.pdf"}}}
	snd := &fakeSender{}
	svc, auto := newWorkflow(t, s, router, snd, "pc1", false)

	if _, err := svc.CreatePanel(ctx, "N010", "", "", core.StatusReadyToSend, "alice"); err != nil {
		t.Fatal(err)
	}
	res, err := svc.SendToClient(ctx, sendRequest("N010"), "alice")
	if err != nil || len(res.Queued) != 1 {
		t.Fatalf("SendToClient: %+v, err %v", res, err)
	}
	if got := panelStatus(t, s, "N010"); got != core.StatusReadyToSend {
		t.Fatalf("queued only: the status must not change yet, got %s", got)
	}
	if calls, _ := snd.stats(); calls != 0 {
		t.Fatal("nothing may be sent before the worker runs")
	}
	if res2, _ := svc.SendToClient(ctx, sendRequest("N010"), "alice"); len(res2.Queued) != 0 || len(res2.Warnings) == 0 {
		t.Fatalf("a second send while one is open must be refused: %+v", res2)
	}

	auto.RunOnce(ctx) // sends, then commits status + queues the file move, then moves the file

	if got := panelStatus(t, s, "N010"); got != core.StatusSentToClient {
		t.Fatalf("status = %s, want sent_to_client after the mail was accepted", got)
	}
	if d := latestDispatch(t, s, "N010"); d.Status != core.DispatchSent || d.ProviderID != "ok-pt-1" {
		t.Fatalf("dispatch = %+v", d)
	}
	snd.mu.Lock()
	msg := snd.sent[0]
	snd.mu.Unlock()
	if msg.Subject != "Drawings N010" || len(msg.Attachments) != 1 || msg.Attachments[0].Name != "N010.pdf" {
		t.Fatalf("message = %+v", msg)
	}
	if got := router.routedCopy(); len(got) != 1 || got[0] != "N010->sent_to_client" {
		t.Fatalf("the files must follow the status: routed = %v", got)
	}
	p, _ := s.GetPanel(ctx, "N010")
	if p.FSState != core.FSSynced {
		t.Fatalf("fs_state = %s", p.FSState)
	}
	if countHistory(t, s, "N010", core.ActionEmailSent) != 1 {
		t.Fatal("history must contain email_sent")
	}
}

func TestFailedSendLeavesThePanelUntouchedAndCanBeRetried(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{files: map[string][]string{"N011": {"/x/N011.pdf"}}}
	snd := &fakeSender{err: &core.SendError{Err: errors.New("smtp is down"), Temporary: true}}
	svc, auto := newWorkflow(t, s, router, snd, "pc1", false)
	if _, err := svc.CreatePanel(ctx, "N011", "", "", core.StatusReadyToSend, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendToClient(ctx, sendRequest("N011"), "alice"); err != nil {
		t.Fatal(err)
	}
	drain(auto)

	if got := panelStatus(t, s, "N011"); got != core.StatusReadyToSend {
		t.Fatalf("a failed send must not change the panel, got %s", got)
	}
	d := latestDispatch(t, s, "N011")
	if d.Status != core.DispatchFailed || d.LastError == "" {
		t.Fatalf("dispatch = %+v", d)
	}
	if calls, _ := snd.stats(); calls != 2 {
		t.Fatalf("sender calls = %d, want 2 (MaxAttempts)", calls)
	}
	if countHistory(t, s, "N011", core.ActionDispatchFailed) == 0 {
		t.Fatal("history must record the failure")
	}

	snd.setErr(nil) // the provider is back
	if err := svc.RetryDispatch(ctx, d.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	drain(auto)
	if got := panelStatus(t, s, "N011"); got != core.StatusSentToClient {
		t.Fatalf("after the retry the panel must be sent, got %s", got)
	}
}

func TestAnAmbiguousFailureIsNeverResentAutomatically(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{files: map[string][]string{"N012": {"/x/N012.pdf"}}}
	snd := &fakeSender{err: &core.SendError{Err: errors.New("connection reset after DATA"), Temporary: true, Ambiguous: true}}
	svc, auto := newWorkflow(t, s, router, snd, "pc1", false)
	if _, err := svc.CreatePanel(ctx, "N012", "", "", core.StatusReadyToSend, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendToClient(ctx, sendRequest("N012"), "alice"); err != nil {
		t.Fatal(err)
	}
	drain(auto)

	if d := latestDispatch(t, s, "N012"); d.Status != core.DispatchUnconfirmed {
		t.Fatalf("dispatch = %+v, want unconfirmed", d)
	}
	if calls, _ := snd.stats(); calls != 1 {
		t.Fatalf("an uncertain mail must be sent once, not %d times", calls)
	}
	if got := panelStatus(t, s, "N012"); got != core.StatusReadyToSend {
		t.Fatalf("status = %s", got)
	}

	// the user checked the mailbox and says it arrived
	d := latestDispatch(t, s, "N012")
	if err := svc.ConfirmDispatchSent(ctx, d.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := panelStatus(t, s, "N012"); got != core.StatusSentToClient {
		t.Fatalf("after the confirmation the panel must be sent, got %s", got)
	}
}

func TestACrashWhileSendingBecomesUnconfirmedInsteadOfAResend(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{files: map[string][]string{"N013": {"/x/N013.pdf"}}}
	snd := &fakeSender{}
	svc, auto := newWorkflow(t, s, router, snd, "pc1", false)
	if _, err := svc.CreatePanel(ctx, "N013", "", "", core.StatusReadyToSend, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendToClient(ctx, sendRequest("N013"), "alice"); err != nil {
		t.Fatal(err)
	}
	// Simulate a process that died right after claiming the dispatch.
	if _, err := s.pool.Exec(ctx, `UPDATE dispatches SET status = 'sending' WHERE panel_id = 'N013'`); err != nil {
		t.Fatal(err)
	}
	drain(auto)

	if d := latestDispatch(t, s, "N013"); d.Status != core.DispatchUnconfirmed {
		t.Fatalf("dispatch = %+v, want unconfirmed", d)
	}
	if calls, _ := snd.stats(); calls != 0 {
		t.Fatal("the worker must not send a message whose first attempt may have gone out")
	}
}

func TestIntakeRegistersThePanelAndOnlyTheOwningNodeAdoptsTheFile(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{}
	svcA, autoA := newWorkflow(t, s, router, nil, "pc-a", false)
	_, autoB := newWorkflow(t, s, router, nil, "pc-b", false)

	req := core.IntakeRequest{Source: "cloud", Path: "/sync/N020.pdf", Name: "N020.pdf", Fingerprint: "fp1",
		PanelID: "N020", Target: core.StatusReadyToSend, Mode: "move", Create: true, Node: "pc-a"}
	out, err := svcA.IntakeFile(ctx, req)
	if err != nil || out.Outcome != "queued" {
		t.Fatalf("outcome %+v, err %v", out, err)
	}
	if got := panelStatus(t, s, "N020"); got != core.StatusReadyToSend {
		t.Fatalf("the arrival must register the panel in the target status, got %s", got)
	}

	drain(autoB) // another machine cannot see /sync/…: it must not touch the job
	if got := router.adoptedCopy(); len(got) != 0 {
		t.Fatalf("a job pinned to pc-a ran on pc-b: %v", got)
	}
	drain(autoA)
	if got := router.adoptedCopy(); len(got) != 1 || got[0] != "N020<-/sync/N020.pdf" {
		t.Fatalf("adopted = %v", got)
	}
	var outcome string
	if err := s.pool.QueryRow(ctx, `SELECT outcome FROM intake_files WHERE source = 'cloud' AND fingerprint = 'fp1'`).Scan(&outcome); err != nil || outcome != "done" {
		t.Fatalf("intake outcome = %q, err %v", outcome, err)
	}

	if again, err := svcA.IntakeFile(ctx, req); err != nil || again.Outcome != "duplicate" {
		t.Fatalf("the same arrival twice must be a duplicate, got %+v %v", again, err)
	}
	unknown := req
	unknown.Fingerprint, unknown.PanelID, unknown.Create = "fp2", "N999", false
	if o, err := svcA.IntakeFile(ctx, unknown); err != nil || o.Outcome != "ignored" {
		t.Fatalf("an unknown panel without create must be ignored, got %+v %v", o, err)
	}
	noID := req
	noID.Fingerprint, noID.PanelID = "fp3", ""
	if o, err := svcA.IntakeFile(ctx, noID); err != nil || o.Outcome != "ignored" {
		t.Fatalf("a name without a panel number must be ignored, got %+v %v", o, err)
	}
}

func TestIntakeRollsTheStatusBackWhenTheFileCannotBeTaken(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	router := &fakeRouter{adoptErr: errors.New("the disk is full")}
	svc, auto := newWorkflow(t, s, router, nil, "pc-a", true)
	if _, err := svc.CreatePanel(ctx, "N021", "", "", core.StatusReadyToBackCheck, "alice"); err != nil {
		t.Fatal(err)
	}
	out, err := svc.IntakeFile(ctx, core.IntakeRequest{Source: "share", Path: "/share/N021.pdf", Name: "N021.pdf",
		Fingerprint: "fp9", PanelID: "N021", Target: core.StatusReadyToSend, Mode: "move", Create: true, Node: "pc-a"})
	if err != nil || out.Outcome != "queued" {
		t.Fatalf("outcome %+v, err %v", out, err)
	}
	if got := panelStatus(t, s, "N021"); got != core.StatusReadyToSend {
		t.Fatalf("the status follows the arrival at first, got %s", got)
	}
	drain(auto)

	if got := panelStatus(t, s, "N021"); got != core.StatusReadyToBackCheck {
		t.Fatalf("status = %s: when the file cannot be taken in, the database must go back", got)
	}
	var outcome string
	if err := s.pool.QueryRow(ctx, `SELECT outcome FROM intake_files WHERE fingerprint = 'fp9'`).Scan(&outcome); err != nil || outcome != "failed" {
		t.Fatalf("intake outcome = %q, err %v", outcome, err)
	}
	if countHistory(t, s, "N021", core.ActionStatusRolledBack) != 1 {
		t.Fatal("history must record the rollback")
	}
}
