package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel-tracker/internal/core"
)

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildMIMERoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte("DRAWING-DATA "), 400)
	path := writeFile(t, "N001.pdf", payload)
	msg := core.Message{
		ID: "pt-12", To: []string{"client@example.com"}, Subject: "Чертежи N001",
		Body:        "Здравствуйте,\nво вложении чертёж N001.\n",
		Attachments: []core.Attachment{{Path: path, Name: "чертёж N001.pdf"}},
	}
	raw, err := buildMIME("Panel Tracker <sender@example.com>", msg, time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC), "pc1", 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || subject != "Чертежи N001" {
		t.Fatalf("subject = %q, err = %v", subject, err)
	}
	if got := parsed.Header.Get("Message-ID"); got != "<pt-12@pc1>" {
		t.Fatalf("Message-ID = %q", got)
	}
	_, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(parsed.Body, params["boundary"])

	textPart, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(textPart) // multipart decodes quoted-printable by itself
	if got := strings.ReplaceAll(string(text), "\r\n", "\n"); got != msg.Body {
		t.Fatalf("body = %q, want %q", got, msg.Body)
	}

	attPart, err := mr.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if attPart.FileName() != "чертёж N001.pdf" {
		t.Fatalf("attachment name = %q", attPart.FileName())
	}
	enc, _ := io.ReadAll(attPart)
	dec := make([]byte, base64.StdEncoding.DecodedLen(len(enc)))
	n, err := base64.StdEncoding.Decode(dec, bytes.ReplaceAll(enc, []byte("\r\n"), nil))
	if err != nil || !bytes.Equal(dec[:n], payload) {
		t.Fatalf("attachment bytes differ (err %v)", err)
	}
}

func TestBuildMIMEBlocksHeaderInjectionAndHugeFiles(t *testing.T) {
	msg := core.Message{ID: "pt-1", To: []string{"a@example.com"}, Subject: "Hi\r\nBcc: evil@example.com", Body: "x"}
	raw, err := buildMIME("sender@example.com", msg, time.Now(), "pc", 0)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("\r\nBcc:")) {
		t.Fatal("a header was injected through the subject")
	}

	path := writeFile(t, "big.bin", make([]byte, 100))
	msg.Subject = "ok"
	msg.Attachments = []core.Attachment{{Path: path, Name: "big.bin"}}
	_, err = buildMIME("sender@example.com", msg, time.Now(), "pc", 10)
	if err == nil || core.IsTemporary(err) {
		t.Fatalf("want a permanent error for an oversized attachment, got %v", err)
	}
	if _, err := buildMIME("sender@example.com", core.Message{To: []string{"not an address"}}, time.Now(), "pc", 0); err == nil {
		t.Fatal("an invalid recipient must be refused")
	}
}

func TestDirSenderWritesReadableEML(t *testing.T) {
	dir := t.TempDir()
	d := &Dir{Path: dir, From: "sender@example.com"}
	rc, err := d.Send(context.Background(), core.Message{ID: "pt-7", To: []string{"c@example.com"}, Subject: "S", Body: "B"})
	if err != nil || rc.ProviderID != "pt-7.eml" {
		t.Fatalf("receipt %+v err %v", rc, err)
	}
	f, err := os.Open(filepath.Join(dir, "pt-7.eml"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if m, err := netmail.ReadMessage(f); err != nil || m.Header.Get("To") == "" {
		t.Fatalf("not a valid message: %v", err)
	}
}

func TestGraphSendsMailAndCachesTheToken(t *testing.T) {
	var (
		tokenCalls int
		auth       string
		got        map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
			tokenCalls++
			_ = r.ParseForm()
			if r.Form.Get("client_secret") != "s3cret" {
				http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"tok123","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, "/sendMail"):
			auth = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	g := NewGraph(GraphConfig{Tenant: "t", ClientID: "c", ClientSecret: "s3cret", Sender: "sender@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	msg := core.Message{ID: "pt-3", To: []string{"client@example.com"}, Subject: "Drawings", Body: "see attached",
		Attachments: []core.Attachment{{Path: writeFile(t, "N002.pdf", []byte("pdf")), Name: "N002.pdf"}}}
	for i := 0; i < 2; i++ {
		if _, err := g.Send(context.Background(), msg); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if tokenCalls != 1 {
		t.Fatalf("token requests = %d, want 1 (cached)", tokenCalls)
	}
	if auth != "Bearer tok123" {
		t.Fatalf("Authorization = %q", auth)
	}
	m, _ := got["message"].(map[string]any)
	if m == nil || m["subject"] != "Drawings" {
		t.Fatalf("payload = %v", got)
	}
	if atts, _ := m["attachments"].([]any); len(atts) != 1 {
		t.Fatalf("attachments = %v", m["attachments"])
	}

	bad := NewGraph(GraphConfig{Tenant: "t", ClientID: "c", ClientSecret: "wrong", Sender: "s@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	if _, err := bad.Send(context.Background(), msg); err == nil || core.IsTemporary(err) {
		t.Fatalf("a wrong secret must be a permanent error, got %v", err)
	}
}

func TestGraphStatusClassification(t *testing.T) {
	status := http.StatusBadRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token") {
			_, _ = io.WriteString(w, `{"access_token":"t","expires_in":3600}`)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	g := NewGraph(GraphConfig{Tenant: "t", ClientID: "c", ClientSecret: "s", Sender: "s@example.com", LoginURL: srv.URL, GraphURL: srv.URL})
	msg := core.Message{ID: "pt-4", To: []string{"c@example.com"}, Subject: "S", Body: "B"}

	if _, err := g.Send(context.Background(), msg); err == nil || core.IsTemporary(err) {
		t.Fatalf("400 must be permanent, got %v", err)
	}
	status = http.StatusServiceUnavailable
	if _, err := g.Send(context.Background(), msg); err == nil || !core.IsTemporary(err) || core.IsAmbiguous(err) {
		t.Fatalf("503 must be temporary and not ambiguous, got %v", err)
	}
}

func TestClassifySMTP(t *testing.T) {
	if err := classifySMTP(&textproto.Error{Code: 550, Msg: "no such user"}); core.IsTemporary(err) {
		t.Error("5xx must be permanent")
	}
	if err := classifySMTP(&textproto.Error{Code: 451, Msg: "try later"}); !core.IsTemporary(err) {
		t.Error("4xx must be temporary")
	}
	err := classifySMTP(ambiguousError{errors.New("EOF")})
	if !core.IsAmbiguous(err) || !core.IsTemporary(err) {
		t.Errorf("a lost verdict must be ambiguous, got %v", err)
	}
	if core.IsAmbiguous(classifySMTP(errors.New("connection refused"))) {
		t.Error("a plain network error is not ambiguous")
	}
	if ambiguousTransport(&net.OpError{Op: "dial", Err: errors.New("refused")}) {
		t.Error("a failed dial sent nothing")
	}
	if !ambiguousTransport(&net.OpError{Op: "read", Err: errors.New("reset")}) {
		t.Error("a read error after the request is ambiguous")
	}
}

func TestFactory(t *testing.T) {
	if s, err := New(Config{}); err != nil || s.Enabled() {
		t.Fatalf("empty provider must be the disabled sender, got %v %v", s, err)
	}
	if _, err := New(Config{Provider: "smtp"}); err == nil {
		t.Error("smtp without a host must be refused")
	}
	if _, err := New(Config{Provider: "carrier-pigeon"}); err == nil {
		t.Error("an unknown provider must be refused")
	}
	if s, err := New(Config{Provider: "dir", Dir: t.TempDir()}); err != nil || !s.Enabled() {
		t.Fatalf("dir sender: %v %v", s, err)
	}
}
