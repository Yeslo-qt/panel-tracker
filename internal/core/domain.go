// Package core holds the domain model and use cases. It depends only on the standard library.
package core

import (
	"errors"
	"fmt"
	"time"
)

// Status is the lifecycle state of a panel drawing.
type Status string

const (
	StatusReadyToBackCheck Status = "ready_to_back_check"
	StatusReadyToSend      Status = "ready_to_send"
	StatusSentToClient     Status = "sent_to_client"
	StatusProblem          Status = "problem" // Problem / Renamed
	StatusHold             Status = "hold"    // Locked / Hold
)

// AllStatuses lists statuses in display order.
var AllStatuses = []Status{
	StatusReadyToBackCheck, StatusReadyToSend, StatusSentToClient, StatusProblem, StatusHold,
}

// InboxFolder is where printers drop fresh drawings.
const InboxFolder = "00_Inbox"

// TrashFolder receives the drawing files of deleted panels. Nothing is ever erased.
const TrashFolder = "99_Trash"

func (s Status) Valid() bool {
	for _, v := range AllStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// Folder returns the directory name (under the root) that stores drawings in this status.
func (s Status) Folder() string {
	switch s {
	case StatusReadyToBackCheck:
		return "01_Ready_To_Back_Check"
	case StatusReadyToSend:
		return "02_Ready_To_Send"
	case StatusSentToClient:
		return "03_Sent_To_Client"
	case StatusProblem:
		return "04_Problem"
	case StatusHold:
		return "05_Hold"
	}
	return ""
}

func ParseStatus(raw string) (Status, error) {
	s := Status(raw)
	if !s.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidStatus, raw)
	}
	return s, nil
}

var (
	ErrNotFound         = errors.New("not found")
	ErrInvalidStatus    = errors.New("invalid status")
	ErrTeklaUnavailable = errors.New("tekla bridge unavailable")
	ErrInvalidID        = errors.New("invalid panel number")
	ErrInvalidInput     = errors.New("invalid input")
	ErrExists           = errors.New("already exists")
	ErrConflict         = errors.New("the panel was changed by someone else, reload and try again")
)

// History actions.
const (
	ActionStatusChanged   = "status_changed"
	ActionPanelRegistered = "panel_registered"
	ActionFileMoved       = "file_moved"
	ActionFileMoveFailed  = "file_move_failed"
	ActionFileOpened      = "file_opened"
	ActionDuplicatePrint  = "duplicate_print"
	ActionTeklaSync       = "tekla_sync"
	ActionTeklaClear      = "tekla_clear"
	ActionPanelCreated    = "panel_created"
	ActionPanelUpdated    = "panel_updated"
	ActionPanelDeleted    = "panel_deleted"
	ActionFileAttached    = "file_attached"
	ActionStatusRolledBack = "status_rolled_back"
	ActionWebhookSent      = "webhook_sent"
	ActionDispatchQueued   = "dispatch_queued"
	ActionEmailSent        = "email_sent"
	ActionDispatchFailed   = "dispatch_failed"
	ActionFileAdopted      = "file_adopted"
)

type Panel struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Title     string    `json:"title"`
	Note      string    `json:"note"`
	Manual    bool      `json:"manual"` // created by hand in the UI (a task that may still wait for its drawing)
	Version   int64     `json:"version"` // bumped by the database on every status / meta change
	FSState   FSState   `json:"fsState"` // are the files already in the folder of Status?
	FSError   string    `json:"fsError"`
	Status    Status    `json:"status"`
	UpdatedBy string    `json:"updatedBy"`
	UpdatedAt time.Time `json:"updatedAt"`
	CreatedAt time.Time `json:"createdAt"`
}

type PanelFilter struct {
	Search   string
	Statuses []Status
}

type StatusChange struct {
	PanelID string `json:"panelId"`
	From    Status `json:"from"`
	To      Status `json:"to"`
}

type FileMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ChangeResult is returned to the UI: DB changes succeeded, Warnings carry per-panel file errors.
type ChangeResult struct {
	Changes  []StatusChange `json:"changes"`
	Warnings []string       `json:"warnings"`
}

type Progress struct {
	Total   int            `json:"total"`
	Sent    int            `json:"sent"`
	Percent float64        `json:"percent"`
	Counts  map[Status]int `json:"counts"`
}

type HistoryEntry struct {
	ID        int64     `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	PanelID   string    `json:"panelId"`
	From      Status    `json:"from"`
	To        Status    `json:"to"`
	Details   string    `json:"details"`
}

// DailyStat is per-employee productivity for one day.
type DailyStat struct {
	Day     string `json:"day"`
	Actor   string `json:"actor"`
	Panels  int    `json:"panels"`  // distinct panels processed
	Changes int    `json:"changes"` // total status changes
}

type TeklaSyncMode string

const (
	TeklaModeWrite  TeklaSyncMode = "write"  // set only where the model has no status yet
	TeklaModeUpdate TeklaSyncMode = "update" // overwrite existing status
)

type TeklaStatusItem struct {
	PanelID string `json:"panel"`
	Status  Status `json:"status"`
}
