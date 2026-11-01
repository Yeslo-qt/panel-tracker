package core

import (
	"context"
	"time"
)

// PanelReader reads panels outside of a transaction.
type PanelReader interface {
	GetPanel(ctx context.Context, id string) (Panel, error)
	ListPanels(ctx context.Context, f PanelFilter) ([]Panel, error)
	StatusCounts(ctx context.Context) (map[Status]int, error)
}

type HistoryReader interface {
	List(ctx context.Context, limit int, panelID string) ([]HistoryEntry, error)
	DailyStats(ctx context.Context, day string) ([]DailyStat, error)
}

// DispatchReader reads e-mail dispatches outside of a transaction.
type DispatchReader interface {
	GetDispatch(ctx context.Context, id int64) (Dispatch, error)
	ListDispatches(ctx context.Context, panelID string, limit int) ([]Dispatch, error)
	// OpenDispatchStates maps panel id → the state of its latest unfinished dispatch
	// (queued, sending, unconfirmed or failed). Panels without one are absent.
	OpenDispatchStates(ctx context.Context) (map[string]DispatchStatus, error)
}

// Tx is the set of writes that run inside ONE database transaction. The database itself turns a
// status change into history rows, outbox jobs and notifications (triggers), so a write through Tx
// and a manual UPDATE in psql behave the same.
type Tx interface {
	// LockPanels loads panels with SELECT … FOR UPDATE, ordered by id. Missing ids are absent from the map.
	LockPanels(ctx context.Context, ids []string) (map[string]Panel, error)
	InsertPanel(ctx context.Context, p Panel) (created bool, err error)
	// SetStatus is optimistic: ErrConflict when the panel is no longer at expectedVersion.
	// compensation marks a rollback so that no follow-up effects (webhooks) are queued.
	SetStatus(ctx context.Context, id string, to Status, expectedVersion int64, compensation bool) (Panel, error)
	UpdateMeta(ctx context.Context, id, title, note string) error
	DeletePanel(ctx context.Context, id string) (deleted bool, err error)
	// SetFSState applies only while the panel is still in ifStatus.
	SetFSState(ctx context.Context, id string, state FSState, errText string, ifStatus Status) error
	AppendHistory(ctx context.Context, e HistoryEntry) error

	// InsertDispatch creates a queued dispatch; created is false when the panel already has an open one.
	InsertDispatch(ctx context.Context, d Dispatch) (id int64, created bool, err error)
	// GetDispatch locks the row (FOR UPDATE); ErrNotFound when it does not exist.
	GetDispatch(ctx context.Context, id int64) (Dispatch, error)
	// SetDispatchState is a compare-and-set: it applies only while the dispatch is in `expect`.
	SetDispatchState(ctx context.Context, id int64, expect, to DispatchStatus, errText, providerID string, countAttempt bool) (bool, error)

	// RegisterIntake records an arrived file; first is false when this exact file was seen before.
	RegisterIntake(ctx context.Context, source, fingerprint, name string) (first bool, err error)
	SetIntakeOutcome(ctx context.Context, source, fingerprint, panelID, outcome, message string) error

	Enqueue(ctx context.Context, j NewJob) error
	CompleteJob(ctx context.Context, id int64) error
	RetryJob(ctx context.Context, id int64, runAt time.Time, errText string) error
	// FailJob gives the job up and cancels the jobs that wait for it.
	FailJob(ctx context.Context, id int64, errText string) error
	PurgeJobs(ctx context.Context, olderThan time.Time) (int64, error)
}

// UnitOfWork runs fn in one transaction: commit when it returns nil, roll back otherwise.
// actor is recorded in history and events. fn may run more than once (serialization retries).
type UnitOfWork interface {
	Do(ctx context.Context, actor string, fn func(ctx context.Context, tx Tx) error) error
}

// JobQueue is the worker side of the outbox.
type JobQueue interface {
	// ClaimJobs leases runnable jobs: those for any node and those pinned to `node`.
	// A crashed worker's lease simply expires.
	ClaimJobs(ctx context.Context, node, worker string, limit int, lease time.Duration) ([]Job, error)
	// StuckPanels: fs_state is pending although no job is waiting.
	StuckPanels(ctx context.Context, olderThan time.Duration) ([]Panel, error)
}

// FileRouter is the file-system side. Every method must be idempotent.
type FileRouter interface {
	// Files lists the files of a panel (drawings first, hand-attached files after them).
	Files(panelID string) []string
	// RouteToStatus moves every file of a panel into the folder of the given status.
	RouteToStatus(ctx context.Context, panelID string, to Status) ([]FileMove, error)
	// TrashFiles moves every file of a panel into the trash folder (recoverable).
	TrashFiles(ctx context.Context, panelID string) ([]FileMove, error)
	// ImportFile copies a file the user chose into the folder of the given status and links it to the
	// panel. The original is never moved or changed. Returns the path of the copy.
	ImportFile(ctx context.Context, panelID, srcPath string, to Status) (string, error)
	// AdoptFile takes a file that arrived in a drop folder into the folder of the given status.
	// mode is "move" (the source is removed after a verified copy) or "copy". Repeating the call for the
	// same file returns the existing copy instead of creating another one.
	AdoptFile(ctx context.Context, panelID, srcPath string, to Status, mode string) (string, error)
	// InPlace reports whether all files of the panel already sit in the folder of the status.
	InPlace(panelID string, to Status) bool
}

// Webhook notifies an external system (optional).
type Webhook interface {
	Enabled() bool
	Send(ctx context.Context, ev WebhookEvent) error
}

// TeklaBridge talks to the out-of-process .NET Tekla Open API bridge.
type TeklaBridge interface {
	Ping(ctx context.Context) error
	SyncStatus(ctx context.Context, mode TeklaSyncMode, items []TeklaStatusItem) error
	ClearStatus(ctx context.Context, panelIDs []string) error
	ReadGroups(ctx context.Context) ([]string, error) // panels currently selected in Tekla
}
