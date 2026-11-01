package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"panel-tracker/internal/core"
)

// Config selects and configures the connector.
type Config struct {
	Provider string // none | smtp | graph | dir
	From     string // sender address (smtp, dir)
	MaxBytes int64  // attachment limit
	SMTP     SMTPConfig
	Graph    GraphConfig
	Dir      string
}

// None is the disabled connector: the "Send to Client" workflow is switched off.
type None struct{}

func (None) Name() string  { return "none" }
func (None) Enabled() bool { return false }
func (None) Send(context.Context, core.Message) (core.Receipt, error) {
	return core.Receipt{}, &core.SendError{Err: errors.New("e-mail is not configured")}
}

// New builds the connector named in cfg.Provider and validates its settings.
func New(cfg Config) (core.MessageSender, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "", "none":
		return None{}, nil
	case "smtp":
		c := cfg.SMTP
		c.From, c.MaxBytes = cfg.From, cfg.MaxBytes
		switch {
		case c.Host == "":
			return nil, errors.New("PT_MAIL_PROVIDER=smtp needs PT_SMTP_HOST")
		case c.From == "":
			return nil, errors.New("PT_MAIL_PROVIDER=smtp needs PT_MAIL_FROM")
		case c.Security != "" && c.Security != "starttls" && c.Security != "tls" && c.Security != "none":
			return nil, fmt.Errorf("PT_SMTP_SECURITY must be starttls, tls or none, got %q", c.Security)
		}
		return NewSMTP(c), nil
	case "graph":
		c := cfg.Graph
		c.MaxBytes = cfg.MaxBytes
		if c.Tenant == "" || c.ClientID == "" || c.ClientSecret == "" || c.Sender == "" {
			return nil, errors.New("PT_MAIL_PROVIDER=graph needs PT_GRAPH_TENANT, PT_GRAPH_CLIENT_ID, PT_GRAPH_CLIENT_SECRET and PT_GRAPH_SENDER")
		}
		return NewGraph(c), nil
	case "dir":
		if cfg.Dir == "" {
			return nil, errors.New("PT_MAIL_PROVIDER=dir needs PT_MAIL_DIR")
		}
		return &Dir{Path: cfg.Dir, From: cfg.From, MaxBytes: cfg.MaxBytes}, nil
	default:
		return nil, fmt.Errorf("unknown PT_MAIL_PROVIDER %q (use none, smtp, graph or dir)", cfg.Provider)
	}
}
