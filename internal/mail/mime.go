// Package mail implements core.MessageSender: SMTP, Microsoft Graph and a development sender that
// drops .eml files into a folder. None of them touches the database.
package mail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"

	"panel-tracker/internal/core"
)

func perm(err error) error { return &core.SendError{Err: err} }
func temp(err error) error { return &core.SendError{Err: err, Temporary: true} }

func cleanHeader(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
}

// messageIDLocal keeps only characters that are safe inside <local@host>.
func messageIDLocal(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "msg"
	}
	return b.String()
}

func human(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// readAttachments loads the files, refusing missing ones and anything above maxBytes in total.
func readAttachments(atts []core.Attachment, maxBytes int64) ([][]byte, error) {
	out := make([][]byte, len(atts))
	var total int64
	for i, a := range atts {
		info, err := os.Stat(a.Path)
		if err != nil {
			return nil, perm(fmt.Errorf("attachment %q: %w", a.Name, err))
		}
		if !info.Mode().IsRegular() {
			return nil, perm(fmt.Errorf("attachment %q is not a regular file", a.Name))
		}
		total += info.Size()
		if maxBytes > 0 && total > maxBytes {
			return nil, perm(fmt.Errorf("the attachments are %s, the limit is %s", human(total), human(maxBytes)))
		}
		data, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, temp(fmt.Errorf("read attachment %q: %w", a.Name, err))
		}
		out[i] = data
	}
	return out, nil
}

func writeBase64(w io.Writer, data []byte) error {
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		if _, err := io.WriteString(w, enc[:76]+"\r\n"); err != nil {
			return err
		}
		enc = enc[76:]
	}
	_, err := io.WriteString(w, enc+"\r\n")
	return err
}

// buildMIME renders a multipart/mixed message: a plain-text body plus the attachments.
// Headers are built from validated addresses and a sanitised subject, so no input can inject headers.
func buildMIME(from string, m core.Message, now time.Time, host string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(from) == "" {
		return nil, perm(errors.New("no sender address is configured (PT_MAIL_FROM)"))
	}
	fromAddr, err := netmail.ParseAddress(from)
	if err != nil {
		return nil, perm(fmt.Errorf("sender address %q is invalid: %w", from, err))
	}
	if len(m.To) == 0 {
		return nil, perm(errors.New("no recipients"))
	}
	to := make([]string, 0, len(m.To))
	for _, r := range m.To {
		a, err := netmail.ParseAddress(r)
		if err != nil {
			return nil, perm(fmt.Errorf("recipient %q is invalid: %w", r, err))
		}
		to = append(to, (&netmail.Address{Address: a.Address}).String())
	}
	files, err := readAttachments(m.Attachments, maxBytes)
	if err != nil {
		return nil, err
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	th := textproto.MIMEHeader{}
	th.Set("Content-Type", "text/plain; charset=utf-8")
	th.Set("Content-Transfer-Encoding", "quoted-printable")
	pw, err := mw.CreatePart(th)
	if err != nil {
		return nil, perm(err)
	}
	qw := quotedprintable.NewWriter(pw)
	if _, err := qw.Write([]byte(m.Body)); err != nil {
		return nil, perm(err)
	}
	if err := qw.Close(); err != nil {
		return nil, perm(err)
	}

	for i, a := range m.Attachments {
		ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(a.Name)))
		if ct == "" {
			ct = "application/octet-stream"
		}
		disp := mime.FormatMediaType("attachment", map[string]string{"filename": a.Name})
		if disp == "" {
			disp = "attachment"
		}
		ah := textproto.MIMEHeader{}
		ah.Set("Content-Type", ct)
		ah.Set("Content-Disposition", disp)
		ah.Set("Content-Transfer-Encoding", "base64")
		aw, err := mw.CreatePart(ah)
		if err != nil {
			return nil, perm(err)
		}
		if err := writeBase64(aw, files[i]); err != nil {
			return nil, perm(err)
		}
	}
	if err := mw.Close(); err != nil {
		return nil, perm(err)
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, "From: %s\r\n", fromAddr.String())
	fmt.Fprintf(&out, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&out, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", cleanHeader(m.Subject)))
	fmt.Fprintf(&out, "Date: %s\r\n", now.Format(time.RFC1123Z))
	fmt.Fprintf(&out, "Message-ID: <%s@%s>\r\n", messageIDLocal(m.ID), messageIDLocal(host))
	out.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&out, "Content-Type: multipart/mixed; boundary=%s\r\n\r\n", mw.Boundary())
	out.Write(body.Bytes())
	return out.Bytes(), nil
}
