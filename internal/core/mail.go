package core

import (
	"context"
	"errors"
)

// Attachment is a file on disk that goes with a message.
type Attachment struct {
	Path string
	Name string // file name shown to the recipient
}

// Message is what a MessageSender delivers. ID is stable per dispatch: providers use it as the
// Message-ID, so a resend after an uncertain failure can be recognised.
type Message struct {
	ID          string
	To          []string
	Subject     string
	Body        string // plain text
	Attachments []Attachment
}

// Receipt is what the provider returned for an accepted message.
type Receipt struct{ ProviderID string }

// MessageSender is the pluggable e-mail / communication connector (SMTP, Microsoft Graph, a folder
// of .eml files for development …). Implementations must be safe for concurrent use and must not
// touch the database. Return *SendError to say whether trying again can help.
type MessageSender interface {
	Name() string
	Enabled() bool
	Send(ctx context.Context, m Message) (Receipt, error)
}

// SendError classifies a failure: Temporary errors (network, 4xx, throttling) are retried with
// backoff; permanent ones (bad credentials, rejected address, too large) fail the dispatch at once.
type SendError struct {
	Err       error
	Temporary bool
	// Ambiguous means the provider MAY have accepted the message (the connection broke after the data
	// was sent). The worker then never resends by itself: it marks the dispatch "unconfirmed".
	Ambiguous bool
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// IsAmbiguous reports whether the message may already have been delivered.
func IsAmbiguous(err error) bool {
	var se *SendError
	return errors.As(err, &se) && se.Ambiguous
}

// IsTemporary reports whether err is worth retrying. Unclassified errors are treated as temporary.
func IsTemporary(err error) bool {
	var se *SendError
	if errors.As(err, &se) {
		return se.Temporary
	}
	return true
}
