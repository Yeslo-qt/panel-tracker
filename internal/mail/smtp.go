package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	netmail "net/mail"
	"net/textproto"
	"strconv"
	"time"

	"panel-tracker/internal/core"
)

// SMTPConfig configures the SMTP connector.
type SMTPConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string
	Security string // "starttls" (default) | "tls" | "none" (trusted local relay only)
	MaxBytes int64
	Hostname string        // name announced in EHLO
	Timeout  time.Duration // whole conversation, default 60s
}

// SMTP sends through any SMTP server (Office 365, Gmail app password, a company relay …).
type SMTP struct{ cfg SMTPConfig }

func NewSMTP(cfg SMTPConfig) *SMTP {
	if cfg.Security == "" {
		cfg.Security = "starttls"
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.Hostname == "" {
		cfg.Hostname = "localhost"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	return &SMTP{cfg: cfg}
}

func (s *SMTP) Name() string  { return "smtp" }
func (s *SMTP) Enabled() bool { return s != nil && s.cfg.Host != "" }

func (s *SMTP) Send(ctx context.Context, m core.Message) (core.Receipt, error) {
	data, err := buildMIME(s.cfg.From, m, time.Now(), s.cfg.Hostname, s.cfg.MaxBytes)
	if err != nil {
		return core.Receipt{}, err
	}
	from, _ := netmail.ParseAddress(s.cfg.From) // validated by buildMIME
	if err := s.deliver(ctx, from.Address, m.To, data); err != nil {
		return core.Receipt{}, classifySMTP(err)
	}
	return core.Receipt{ProviderID: m.ID}, nil
}

// ambiguousError marks a failure AFTER the whole message was sent: the server may have accepted it.
type ambiguousError struct{ err error }

func (e ambiguousError) Error() string { return e.err.Error() }
func (e ambiguousError) Unwrap() error { return e.err }

func (s *SMTP) deliver(ctx context.Context, from string, to []string, data []byte) error {
	addr := net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port))
	dialer := net.Dialer{Timeout: 15 * time.Second}
	tlsCfg := &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}

	var (
		conn net.Conn
		err  error
	)
	if s.cfg.Security == "tls" {
		conn, err = (&tls.Dialer{NetDialer: &dialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(s.cfg.Timeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) // abort blocked I/O on shutdown
	defer stop()

	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello(s.cfg.Hostname); err != nil {
		return err
	}
	if s.cfg.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS; use PT_SMTP_SECURITY=tls, or none for a trusted local relay")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if s.cfg.User != "" {
		if err := c.Auth(smtp.PlainAuth("", s.cfg.User, s.cfg.Password, s.cfg.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return err // the closing dot was never sent: the server discards the partial message
	}
	if err := w.Close(); err != nil { // sends the final dot and reads the verdict
		var te *textproto.Error
		if errors.As(err, &te) {
			return err // a definite answer from the server
		}
		return ambiguousError{err} // no answer: it may have been accepted
	}
	_ = c.Quit()
	return nil
}

// classifySMTP maps an SMTP/network error to a core.SendError.
func classifySMTP(err error) error {
	var amb ambiguousError
	if errors.As(err, &amb) {
		return &core.SendError{Err: fmt.Errorf("smtp: %w", err), Temporary: true, Ambiguous: true}
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		return &core.SendError{Err: fmt.Errorf("smtp: %w", err), Temporary: te.Code >= 400 && te.Code < 500}
	}
	return &core.SendError{Err: fmt.Errorf("smtp: %w", err), Temporary: true}
}
