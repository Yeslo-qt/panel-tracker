package core

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// DispatchStatus is the life of one outgoing message.
type DispatchStatus string

const (
	DispatchQueued      DispatchStatus = "queued"      // waiting for a worker
	DispatchSending     DispatchStatus = "sending"     // a worker is talking to the provider right now
	DispatchSent        DispatchStatus = "sent"        // accepted by the provider; the panel is now Sent to Client
	DispatchFailed      DispatchStatus = "failed"      // gave up; nothing was sent; the panel is untouched
	DispatchUnconfirmed DispatchStatus = "unconfirmed" // the app stopped mid-send: the mail may or may not have gone out
	DispatchCancelled   DispatchStatus = "cancelled"
)

// Dispatch is one e-mail with the files of one panel.
type Dispatch struct {
	ID           int64
	PanelID      string
	To           []string
	Subject      string
	Body         string
	Status       DispatchStatus
	Attempts     int
	LastError    string
	ProviderID   string
	CreatedBy    string
	PanelVersion int64
	CreatedAt    time.Time
	SentAt       time.Time // zero until sent
}

const (
	MaxRecipients   = 20
	MaxSubjectRunes = 200
	MaxBodyRunes    = 10000
	MaxSendBatch    = 50
)

// SendRequest asks to e-mail the files of several panels, one message per panel. "{panel}" in the
// subject and body is replaced by the panel number.
type SendRequest struct {
	PanelIDs []string
	To       []string
	Subject  string
	Body     string
}

// SendResult says which panels were queued and why the others were not.
type SendResult struct {
	Queued   []string `json:"queued"`
	Warnings []string `json:"warnings"`
}

// parseRecipients accepts addresses separated by comma, semicolon or newline; only the bare
// address is kept, so a display name can never smuggle in header text.
func parseRecipients(raw []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, item := range raw {
		for _, part := range strings.FieldsFunc(item, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' }) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			addr, err := mail.ParseAddress(part)
			if err != nil || strings.ContainsAny(addr.Address, "\r\n") {
				return nil, fmt.Errorf("%w: %q is not an e-mail address", ErrInvalidInput, part)
			}
			key := strings.ToLower(addr.Address)
			if !seen[key] {
				seen[key] = true
				out = append(out, addr.Address)
			}
		}
	}
	switch {
	case len(out) == 0:
		return nil, fmt.Errorf("%w: enter at least one recipient", ErrInvalidInput)
	case len(out) > MaxRecipients:
		return nil, fmt.Errorf("%w: at most %d recipients", ErrInvalidInput, MaxRecipients)
	}
	return out, nil
}

// SendToClient queues one dispatch per panel. NOTHING about the panels changes yet: they stay in
// Ready to Send until the provider has accepted the message (see Automation.handleDispatch).
func (s *Service) SendToClient(ctx context.Context, req SendRequest, actor string) (SendResult, error) {
	res := SendResult{Queued: []string{}, Warnings: []string{}}
	if s.sender == nil || !s.sender.Enabled() {
		return res, fmt.Errorf("%w: e-mail is not configured (set PT_MAIL_PROVIDER)", ErrInvalidInput)
	}
	to, err := parseRecipients(req.To)
	if err != nil {
		return res, err
	}
	subject, body := strings.TrimSpace(req.Subject), strings.TrimSpace(req.Body)
	switch {
	case subject == "":
		return res, fmt.Errorf("%w: the subject is empty", ErrInvalidInput)
	case utf8.RuneCountInString(subject) > MaxSubjectRunes:
		return res, fmt.Errorf("%w: the subject is longer than %d characters", ErrInvalidInput, MaxSubjectRunes)
	case utf8.RuneCountInString(body) > MaxBodyRunes:
		return res, fmt.Errorf("%w: the text is longer than %d characters", ErrInvalidInput, MaxBodyRunes)
	case hasControl(subject, false):
		return res, fmt.Errorf("%w: the subject contains control characters", ErrInvalidInput)
	}
	ids := uniqueIDs(req.PanelIDs)
	sort.Strings(ids)
	if len(ids) == 0 {
		return res, fmt.Errorf("%w: select at least one panel", ErrInvalidInput)
	}
	if len(ids) > MaxSendBatch {
		return res, fmt.Errorf("%w: at most %d panels per send", ErrInvalidInput, MaxSendBatch)
	}

	err = s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		res = SendResult{Queued: []string{}, Warnings: []string{}} // fn may be retried
		locked, err := tx.LockPanels(ctx, ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			p, ok := locked[id]
			if !ok {
				res.Warnings = append(res.Warnings, id+": panel not found")
				continue
			}
			if p.Status != StatusReadyToSend {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: must be in Ready to Send (it is %s)", id, p.Status))
				continue
			}
			if len(s.router.Files(id)) == 0 {
				res.Warnings = append(res.Warnings, id+": there are no files to send")
				continue
			}
			did, created, err := tx.InsertDispatch(ctx, Dispatch{
				PanelID: id, To: to, CreatedBy: actor, PanelVersion: p.Version,
				Subject: strings.ReplaceAll(subject, "{panel}", id),
				Body:    strings.ReplaceAll(body, "{panel}", id),
			})
			if err != nil {
				return err
			}
			if !created {
				res.Warnings = append(res.Warnings, id+": a message for this panel is already being sent")
				continue
			}
			if err := tx.Enqueue(ctx, NewJob{Kind: JobDispatchSend, PanelID: id,
				Payload: JobPayload{DispatchID: did, Actor: actor, Version: p.Version}}); err != nil {
				return err
			}
			if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actor, Action: ActionDispatchQueued, PanelID: id,
				Details: "to " + strings.Join(to, ", ")}); err != nil {
				return err
			}
			res.Queued = append(res.Queued, id)
		}
		return nil
	})
	if err != nil {
		s.log.Error("send to client failed",
			"op", "send_to_client", "actor", actor, "panels", len(ids), "recipients", len(to), "err", err)
		return SendResult{Queued: []string{}, Warnings: []string{}}, fmt.Errorf("send to client: %w", err)
	}
	for _, id := range res.Queued {
		s.log.Info("mail queued",
			"op", "send_to_client", "actor", actor, "panel_number", id, "recipients", len(to))
	}
	if len(res.Warnings) > 0 {
		s.log.Warn("send to client skipped some panels",
			"op", "send_to_client", "actor", actor, "queued", len(res.Queued), "skipped", len(res.Warnings))
	}
	if len(res.Queued) > 0 {
		s.kick()
	}
	return res, nil
}

func (s *Service) ListDispatches(ctx context.Context, panelID string, limit int) ([]Dispatch, error) {
	if s.dispatches == nil {
		return []Dispatch{}, nil
	}
	return s.dispatches.ListDispatches(ctx, panelID, limit)
}

// OpenDispatchStates feeds the small mail marker on panel cards.
func (s *Service) OpenDispatchStates(ctx context.Context) (map[string]DispatchStatus, error) {
	if s.dispatches == nil {
		return map[string]DispatchStatus{}, nil
	}
	return s.dispatches.OpenDispatchStates(ctx)
}

// RetryDispatch sends a failed (or unconfirmed: the user accepts the risk of a duplicate) message again.
func (s *Service) RetryDispatch(ctx context.Context, id int64, actor string) error {
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		d, err := tx.GetDispatch(ctx, id)
		if err != nil {
			return err
		}
		if d.Status != DispatchFailed && d.Status != DispatchUnconfirmed {
			return fmt.Errorf("%w: a %s message cannot be retried", ErrInvalidInput, d.Status)
		}
		ok, err := tx.SetDispatchState(ctx, id, d.Status, DispatchQueued, "", "", false)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("dispatch %d: %w", id, ErrConflict)
		}
		return tx.Enqueue(ctx, NewJob{Kind: JobDispatchSend, PanelID: d.PanelID,
			Payload: JobPayload{DispatchID: id, Actor: actor}})
	})
	if err == nil {
		s.kick()
	}
	return err
}

// CancelDispatch withdraws a message that has not been sent.
func (s *Service) CancelDispatch(ctx context.Context, id int64, actor string) error {
	return s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		d, err := tx.GetDispatch(ctx, id)
		if err != nil {
			return err
		}
		if d.Status != DispatchQueued && d.Status != DispatchFailed && d.Status != DispatchUnconfirmed {
			return fmt.Errorf("%w: a %s message cannot be cancelled", ErrInvalidInput, d.Status)
		}
		ok, err := tx.SetDispatchState(ctx, id, d.Status, DispatchCancelled, "cancelled by "+actor, "", false)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("dispatch %d: %w", id, ErrConflict)
		}
		return nil
	})
}

// ConfirmDispatchSent is for an unconfirmed message the user has checked in the mailbox: it records
// the dispatch as sent and moves the panel on, exactly as a normal success would.
func (s *Service) ConfirmDispatchSent(ctx context.Context, id int64, actor string) error {
	err := s.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		d, err := tx.GetDispatch(ctx, id)
		if err != nil {
			return err
		}
		if d.Status != DispatchUnconfirmed && d.Status != DispatchFailed {
			return fmt.Errorf("%w: a %s message cannot be confirmed", ErrInvalidInput, d.Status)
		}
		return completeDispatchTx(ctx, tx, d, d.Status, "", "confirmed by "+actor, actor)
	})
	if err == nil {
		s.kick()
	}
	return err
}

// completeDispatchTx is the single place where "the message is out" becomes a status change. The
// dispatch row and the panel move in ONE transaction; the triggers then queue the file move to
// 03_Sent_To_Client and the webhook.
func completeDispatchTx(ctx context.Context, tx Tx, d Dispatch, expect DispatchStatus, providerID, note, actor string) error {
	ok, err := tx.SetDispatchState(ctx, d.ID, expect, DispatchSent, "", providerID, false)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("dispatch %d: %w", d.ID, ErrConflict)
	}
	locked, err := tx.LockPanels(ctx, []string{d.PanelID})
	if err != nil {
		return err
	}
	details := "to " + strings.Join(d.To, ", ")
	if note != "" {
		details += " (" + note + ")"
	}
	if p, found := locked[d.PanelID]; found && p.Status == StatusReadyToSend {
		if _, err := tx.SetStatus(ctx, p.ID, StatusSentToClient, p.Version, false); err != nil {
			return err
		}
	} else {
		details += "; the panel was no longer in Ready to Send, so its status was left alone"
	}
	return tx.AppendHistory(ctx, HistoryEntry{Actor: actor, Action: ActionEmailSent, PanelID: d.PanelID, Details: details})
}

// ── worker side ──

func dispatchMessageID(id int64) string { return fmt.Sprintf("pt-%d", id) }

// attachmentName hides the "@PANEL@" prefix of hand-attached files from the recipient.
func attachmentName(path string) string {
	base := filepath.Base(path)
	if strings.HasPrefix(base, "@") {
		if i := strings.Index(base[1:], "@"); i > 0 {
			return base[i+2:]
		}
	}
	return base
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// handleDispatch is "send first, commit after":
//
//  1. claim the dispatch (queued → sending) in a transaction, so that only ONE worker ever talks to
//     the provider for this message (at-most-once);
//  2. send it WITHOUT any database transaction open;
//  3. only after the provider accepted it, mark it sent and change the panel's status in one
//     transaction; the triggers queue the file move and the webhook.
//
// A known failure puts the dispatch back to queued and the job is retried with backoff; the panel is
// never touched. If the process dies between 2 and 3 the dispatch stays in "sending"; the next run
// marks it "unconfirmed" instead of risking a duplicate mail, and a human decides.
func (a *Automation) handleDispatch(ctx context.Context, j Job) error {
	pl, err := decode(j)
	if err != nil {
		return err
	}
	if a.sender == nil || !a.sender.Enabled() {
		return permanent(errors.New("e-mail is not configured on this machine (PT_MAIL_PROVIDER); run workers with the same mail settings or set PT_FILE_WORKER=false here"))
	}

	var (
		d       Dispatch
		proceed bool
	)
	err = a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		proceed = false
		cur, err := tx.GetDispatch(ctx, pl.DispatchID)
		if errors.Is(err, ErrNotFound) {
			return tx.CompleteJob(ctx, j.ID)
		}
		if err != nil {
			return err
		}
		d = cur
		switch cur.Status {
		case DispatchQueued:
			ok, err := tx.SetDispatchState(ctx, cur.ID, DispatchQueued, DispatchSending, "", "", true)
			if err != nil {
				return err
			}
			if !ok {
				return tx.CompleteJob(ctx, j.ID)
			}
			proceed = true
			return nil
		case DispatchSending: // a previous worker died after marking it: the mail may already be out
			const why = "the application stopped while sending: check the mailbox before sending again"
			if _, err := tx.SetDispatchState(ctx, cur.ID, DispatchSending, DispatchUnconfirmed, why, "", false); err != nil {
				return err
			}
			if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionDispatchFailed, PanelID: cur.PanelID, Details: "unconfirmed: " + why}); err != nil {
				return err
			}
			return tx.CompleteJob(ctx, j.ID)
		default: // sent, failed, cancelled, unconfirmed: nothing left to do for this job
			return tx.CompleteJob(ctx, j.ID)
		}
	})
	if err != nil || !proceed {
		return err
	}

	p, err := a.panels.GetPanel(ctx, d.PanelID)
	switch {
	case errors.Is(err, ErrNotFound):
		return a.finishDispatch(ctx, j, d, DispatchCancelled, "the panel was deleted")
	case err != nil:
		a.revertDispatch(ctx, d, err.Error())
		return err
	case p.Status != StatusReadyToSend:
		return a.finishDispatch(ctx, j, d, DispatchCancelled, "the panel is no longer in Ready to Send")
	}
	files := a.router.Files(d.PanelID)
	if len(files) == 0 {
		a.revertDispatch(ctx, d, "the panel has no files")
		return permanent(errors.New("the panel has no files to send"))
	}
	atts := make([]Attachment, 0, len(files))
	for _, f := range files {
		atts = append(atts, Attachment{Path: f, Name: attachmentName(f)})
	}

	provider := a.sender.Name()
	a.log.Info("mail send started",
		"op", "mail_send", "worker", "automation", "panel_number", d.PanelID,
		"dispatch", d.ID, "provider", provider, "attachments", len(atts))
	receipt, serr := a.sender.Send(ctx, Message{ID: dispatchMessageID(d.ID), To: d.To, Subject: d.Subject, Body: d.Body, Attachments: atts})
	if serr != nil {
		if IsAmbiguous(serr) { // the provider may have accepted it: never resend on our own
			a.log.Warn("mail outcome is unconfirmed",
				"op", "mail_send", "worker", "automation", "panel_number", d.PanelID,
				"dispatch", d.ID, "provider", provider, "err", truncate(serr.Error(), 200))
			return a.finishDispatch(ctx, j, d, DispatchUnconfirmed,
				"the connection broke before the provider answered; check the mailbox before sending again ("+truncate(serr.Error(), 200)+")")
		}
		a.log.Warn("mail send failed",
			"op", "mail_send", "worker", "automation", "panel_number", d.PanelID,
			"dispatch", d.ID, "provider", provider, "err", truncate(serr.Error(), 200))
		a.revertDispatch(ctx, d, serr.Error()) // known failure: nothing went out, retrying is safe
		if !IsTemporary(serr) {
			return permanent(serr)
		}
		return serr
	}
	a.log.Info("mail accepted by the provider",
		"op", "mail_send", "worker", "automation", "panel_number", d.PanelID,
		"dispatch", d.ID, "provider", provider, "provider_id", receipt.ProviderID)

	actor := firstNonEmpty(pl.Actor, actorAutomation)
	return a.uow.Do(ctx, actor, func(ctx context.Context, tx Tx) error {
		if err := completeDispatchTx(ctx, tx, d, DispatchSending, receipt.ProviderID, "", actor); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
}

func (a *Automation) revertDispatch(ctx context.Context, d Dispatch, msg string) {
	err := a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		_, err := tx.SetDispatchState(ctx, d.ID, DispatchSending, DispatchQueued, truncate(msg, 300), "", false)
		return err
	})
	if err != nil {
		a.log.Error("put dispatch back to queued",
			"op", "mail_send", "worker", "automation", "panel_number", d.PanelID, "dispatch", d.ID, "err", err)
	}
}

func (a *Automation) finishDispatch(ctx context.Context, j Job, d Dispatch, to DispatchStatus, msg string) error {
	a.log.Warn("mail dispatch stopped",
		"op", "mail_send", "worker", "automation", "panel_number", d.PanelID,
		"dispatch", d.ID, "outcome", string(to), "reason", msg)
	return a.uow.Do(ctx, actorAutomation, func(ctx context.Context, tx Tx) error {
		if _, err := tx.SetDispatchState(ctx, d.ID, DispatchSending, to, msg, "", false); err != nil {
			return err
		}
		if err := tx.AppendHistory(ctx, HistoryEntry{Actor: actorAutomation, Action: ActionDispatchFailed, PanelID: d.PanelID, Details: string(to) + ": " + msg}); err != nil {
			return err
		}
		return tx.CompleteJob(ctx, j.ID)
	})
}
