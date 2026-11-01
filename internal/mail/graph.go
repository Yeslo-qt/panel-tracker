package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"panel-tracker/internal/core"
)

// graphDirectLimit: a fileAttachment inside the sendMail request is limited to about 3 MB in total.
// Larger files need an upload session on a draft message, which this connector does not implement:
// use SMTP for big drawings.
const graphDirectLimit = 3 << 20

// GraphConfig configures Microsoft Graph with application permissions (Mail.Send).
type GraphConfig struct {
	Tenant       string
	ClientID     string
	ClientSecret string
	Sender       string // mailbox the mail is sent from (user principal name)
	LoginURL     string // default https://login.microsoftonline.com
	GraphURL     string // default https://graph.microsoft.com
	MaxBytes     int64
	Client       *http.Client
}

type Graph struct {
	cfg    GraphConfig
	client *http.Client

	mu  sync.Mutex
	tok string
	exp time.Time
}

func NewGraph(cfg GraphConfig) *Graph {
	if cfg.LoginURL == "" {
		cfg.LoginURL = "https://login.microsoftonline.com"
	}
	if cfg.GraphURL == "" {
		cfg.GraphURL = "https://graph.microsoft.com"
	}
	c := cfg.Client
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	return &Graph{cfg: cfg, client: c}
}

func (g *Graph) Name() string  { return "graph" }
func (g *Graph) Enabled() bool { return g != nil && g.cfg.Tenant != "" && g.cfg.ClientID != "" && g.cfg.Sender != "" }

// token returns a cached OAuth2 client-credentials token.
func (g *Graph) token(ctx context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tok != "" && time.Now().Before(g.exp) {
		return g.tok, nil
	}
	form := url.Values{
		"client_id":     {g.cfg.ClientID},
		"client_secret": {g.cfg.ClientSecret},
		"scope":         {"https://graph.microsoft.com/.default"},
		"grant_type":    {"client_credentials"},
	}
	endpoint := g.cfg.LoginURL + "/" + url.PathEscape(g.cfg.Tenant) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", perm(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return "", temp(fmt.Errorf("graph: get token: %w", err)) // nothing was sent yet: safe to retry
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("graph: token request answered %s: %s", resp.Status, snippet(body))
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return "", temp(err)
		}
		return "", perm(err) // wrong tenant, client id or secret
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", temp(errors.New("graph: the token answer has no access_token"))
	}
	g.tok = tr.AccessToken
	g.exp = time.Now().Add(time.Duration(tr.ExpiresIn)*time.Second - time.Minute)
	return g.tok, nil
}

func (g *Graph) forgetToken() {
	g.mu.Lock()
	g.tok = ""
	g.mu.Unlock()
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

type graphAddress struct {
	EmailAddress struct {
		Address string `json:"address"`
	} `json:"emailAddress"`
}

type graphAttachment struct {
	Type         string `json:"@odata.type"`
	Name         string `json:"name"`
	ContentType  string `json:"contentType"`
	ContentBytes string `json:"contentBytes"`
}

func (g *Graph) Send(ctx context.Context, m core.Message) (core.Receipt, error) {
	if len(m.To) == 0 {
		return core.Receipt{}, perm(errors.New("no recipients"))
	}
	limit := int64(graphDirectLimit)
	if g.cfg.MaxBytes > 0 && g.cfg.MaxBytes < limit {
		limit = g.cfg.MaxBytes
	}
	files, err := readAttachments(m.Attachments, 0)
	if err != nil {
		return core.Receipt{}, err
	}
	var total int64
	atts := make([]graphAttachment, 0, len(files))
	for i, data := range files {
		total += int64(len(data))
		if total > limit {
			return core.Receipt{}, perm(fmt.Errorf("the attachments are %s; Microsoft Graph direct send allows %s: use SMTP for large drawings", human(total), human(limit)))
		}
		name := m.Attachments[i].Name
		ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
		if ct == "" {
			ct = "application/octet-stream"
		}
		atts = append(atts, graphAttachment{
			Type: "#microsoft.graph.fileAttachment", Name: name, ContentType: ct,
			ContentBytes: base64.StdEncoding.EncodeToString(data),
		})
	}
	to := make([]graphAddress, 0, len(m.To))
	for _, r := range m.To {
		var a graphAddress
		a.EmailAddress.Address = r
		to = append(to, a)
	}
	payload := map[string]any{
		"message": map[string]any{
			"subject":       cleanHeader(m.Subject),
			"body":          map[string]string{"contentType": "Text", "content": m.Body},
			"toRecipients":  to,
			"attachments":   atts,
			"internetMessageHeaders": []map[string]string{{"name": "x-panel-tracker-dispatch", "value": messageIDLocal(m.ID)}},
		},
		"saveToSentItems": true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return core.Receipt{}, perm(err)
	}

	tok, err := g.token(ctx)
	if err != nil {
		return core.Receipt{}, err
	}
	endpoint := g.cfg.GraphURL + "/v1.0/users/" + url.PathEscape(g.cfg.Sender) + "/sendMail"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return core.Receipt{}, perm(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return core.Receipt{}, &core.SendError{Err: fmt.Errorf("graph: send: %w", err), Temporary: true, Ambiguous: ambiguousTransport(err)}
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK:
		return core.Receipt{ProviderID: m.ID}, nil
	case resp.StatusCode == http.StatusUnauthorized:
		g.forgetToken()
		return core.Receipt{}, temp(fmt.Errorf("graph: not authorised (%s); the token was dropped", snippet(answer)))
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return core.Receipt{}, temp(fmt.Errorf("graph: %s: %s", resp.Status, snippet(answer)))
	default:
		return core.Receipt{}, perm(fmt.Errorf("graph rejected the message: %s: %s", resp.Status, snippet(answer)))
	}
}

// ambiguousTransport: a failure to even connect means nothing was sent; any other transport error
// after the request went out (timeout, reset) leaves the outcome unknown.
func ambiguousTransport(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return false
	}
	return true
}
