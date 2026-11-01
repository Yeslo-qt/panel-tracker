package app

import (
	"time"

	"panel-tracker/internal/core"
)

// MailInfo tells the UI whether "Send to Client" exists and how plain status changes behave.
type MailInfo struct {
	Provider     string `json:"provider"`     // none | smtp | graph | dir
	Enabled      bool   `json:"enabled"`      // false: the Send to Client buttons are hidden
	RequiresMail bool   `json:"requiresMail"` // Sent to Client is reachable only through Send to Client
	DropFolders  int    `json:"dropFolders"`  // how many drop folders this machine watches
}

func (a *App) GetMailInfo() MailInfo {
	p := a.cfg.Mail.Provider
	return MailInfo{
		Provider:     p,
		Enabled:      p != "" && p != "none",
		RequiresMail: a.cfg.SentRequiresMail,
		DropFolders:  len(a.cfg.DropFolders),
	}
}

// SendToClient queues one e-mail per panel. The panels stay in Ready to Send; each one moves to
// Sent to Client (and its files to 03_Sent_To_Client) only after the mail provider accepted its message.
func (a *App) SendToClient(ids []string, to, subject, body string) (core.SendResult, error) {
	ctx, cancel := a.timeout(30 * time.Second)
	defer cancel()
	return a.svc.SendToClient(ctx, core.SendRequest{PanelIDs: ids, To: []string{to}, Subject: subject, Body: body}, a.cfg.UserName)
}

// DispatchView is one row of the mail log.
type DispatchView struct {
	ID        int64    `json:"id"`
	PanelID   string   `json:"panelId"`
	To        []string `json:"to"`
	Subject   string   `json:"subject"`
	Status    string   `json:"status"`
	Attempts  int      `json:"attempts"`
	LastError string   `json:"lastError"`
	CreatedBy string   `json:"createdBy"`
	CreatedAt int64    `json:"createdAt"` // unix ms
	SentAt    int64    `json:"sentAt"`    // unix ms, 0 until sent
}

// ListDispatches returns the latest messages of one panel (or of all panels when panelID is empty).
func (a *App) ListDispatches(panelID string, limit int) ([]DispatchView, error) {
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	list, err := a.svc.ListDispatches(ctx, panelID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DispatchView, 0, len(list))
	for _, d := range list {
		v := DispatchView{
			ID: d.ID, PanelID: d.PanelID, To: d.To, Subject: d.Subject, Status: string(d.Status),
			Attempts: d.Attempts, LastError: d.LastError, CreatedBy: d.CreatedBy, CreatedAt: d.CreatedAt.UnixMilli(),
		}
		if !d.SentAt.IsZero() {
			v.SentAt = d.SentAt.UnixMilli()
		}
		out = append(out, v)
	}
	return out, nil
}

// RetryDispatch sends a failed or unconfirmed message again.
func (a *App) RetryDispatch(id int64) error {
	ctx, cancel := a.timeout(15 * time.Second)
	defer cancel()
	return a.svc.RetryDispatch(ctx, id, a.cfg.UserName)
}

// CancelDispatch withdraws a message that has not been sent.
func (a *App) CancelDispatch(id int64) error {
	ctx, cancel := a.timeout(15 * time.Second)
	defer cancel()
	return a.svc.CancelDispatch(ctx, id, a.cfg.UserName)
}

// ConfirmDispatchSent records an unconfirmed message as sent after the user checked the mailbox.
func (a *App) ConfirmDispatchSent(id int64) error {
	ctx, cancel := a.timeout(15 * time.Second)
	defer cancel()
	return a.svc.ConfirmDispatchSent(ctx, id, a.cfg.UserName)
}
