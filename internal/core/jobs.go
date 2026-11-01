package core

import (
	"encoding/json"
	"time"
)

// FSState tells whether a panel's files already sit in the folder of its status.
type FSState string

const (
	FSSynced  FSState = "synced"
	FSPending FSState = "pending" // a move is queued or running
	FSFailed  FSState = "failed"  // gave up; needs a human (UI offers "Retry files")
)

// JobKind is the type of an outbox job. Each kind has one handler in Automation.
type JobKind string

const (
	JobRouteFiles   JobKind = "fs.route"       // move all files of a panel into the folder of its status
	JobTrashFiles   JobKind = "fs.trash"       // move the files of a deleted panel to 99_Trash
	JobWebhook      JobKind = "webhook"        // tell an external system; runs only after fs.route succeeded
	JobDispatchSend JobKind = "dispatch.send"  // send the panel's files by e-mail, then mark it sent
	JobAdoptFile    JobKind = "intake.adopt"   // take a file from a drop folder into the panel's folder
)

// Job is a unit of background work leased from the outbox.
type Job struct {
	ID       int64
	Kind     JobKind
	PanelID  string
	Payload  json.RawMessage
	Attempts int // including the current one
}

// NewJob is what a transaction enqueues. Node pins the job to one machine ("" = any worker).
type NewJob struct {
	Kind    JobKind
	PanelID string
	Node    string
	Payload JobPayload
}

// JobPayload is shared by all job kinds (the trigger writes the first five keys).
type JobPayload struct {
	From         Status `json:"from,omitempty"`
	To           Status `json:"to,omitempty"`
	Version      int64  `json:"version,omitempty"`
	Actor        string `json:"actor,omitempty"`
	Compensation bool   `json:"compensation,omitempty"` // this job undoes a failed one: never roll back again

	DispatchID  int64  `json:"dispatchId,omitempty"`  // dispatch.send
	Source      string `json:"source,omitempty"`      // intake.adopt: name of the drop folder
	Path        string `json:"path,omitempty"`        //   full path of the arrived file
	Name        string `json:"name,omitempty"`        //   its file name
	Mode        string `json:"mode,omitempty"`        //   "move" or "copy"
	Fingerprint string `json:"fingerprint,omitempty"` //   identifies this arrival in intake_files
}

// WebhookEvent is the JSON body sent to PT_WEBHOOK_URL.
type WebhookEvent struct {
	Event   string    `json:"event"` // e.g. "panel.sent_to_client"
	PanelID string    `json:"panelId"`
	From    Status    `json:"from"`
	To      Status    `json:"to"`
	Version int64     `json:"version"`
	Actor   string    `json:"actor"`
	At      time.Time `json:"at"`
}
