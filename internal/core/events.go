package core

// EventKind names a change that is broadcast to every connected client.
type EventKind string

const (
	EventStatusChanged EventKind = "status_changed"
	EventPanelCreated  EventKind = "panel_created"
	EventPanelUpdated  EventKind = "panel_updated"
	EventPanelDeleted  EventKind = "panel_deleted"
	EventFSState       EventKind = "fs_state"
	EventDispatch      EventKind = "dispatch" // an e-mail dispatch changed state (Message says how)
	EventIntake        EventKind = "intake"   // a file arrived in a drop folder (Message says what happened)
	EventResync        EventKind = "resync"   // listener reconnected or dropped events: reload everything
)

// Event is the payload of the PostgreSQL NOTIFY channel (built by the triggers in the migrations)
// and of the "panel:event" Wails event. Version lets a client ignore stale events.
type Event struct {
	Kind    EventKind `json:"kind"`
	PanelID string    `json:"panelId"`
	From    Status    `json:"from,omitempty"`
	To      Status    `json:"to,omitempty"`
	Version int64     `json:"version"`
	FSState FSState   `json:"fsState,omitempty"`
	FSError string    `json:"fsError,omitempty"`
	Actor   string    `json:"actor,omitempty"`
	Message string    `json:"message,omitempty"`
	Ref     int64     `json:"ref,omitempty"` // dispatch id for EventDispatch
}
