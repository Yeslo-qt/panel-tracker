package tekla

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"panel-tracker/internal/core"
)

// HTTPBridge speaks JSON over loopback HTTP to the .NET sidecar (no proto codegen needed).
//
//	GET  /ping
//	POST /status/sync  {"mode":"write|update","items":[{"panel":"N001","status":"ready_to_send"}]}
//	POST /status/clear {"panels":["N001"]}
//	GET  /groups       -> {"panels":["N001","N002"]}
type HTTPBridge struct {
	base   string
	client *http.Client
	log    *slog.Logger
}

func NewHTTPBridge(baseURL string, log *slog.Logger) *HTTPBridge {
	if log == nil {
		log = slog.Default()
	}
	return &HTTPBridge{
		base:   strings.TrimRight(baseURL, "/"),
		client: &http.Client{Timeout: 30 * time.Second},
		log:    log,
	}
}

func (b *HTTPBridge) Ping(ctx context.Context) error {
	return b.do(ctx, http.MethodGet, "/ping", nil, nil)
}

func (b *HTTPBridge) SyncStatus(ctx context.Context, mode core.TeklaSyncMode, items []core.TeklaStatusItem) error {
	return b.do(ctx, http.MethodPost, "/status/sync", struct {
		Mode  core.TeklaSyncMode     `json:"mode"`
		Items []core.TeklaStatusItem `json:"items"`
	}{mode, items}, nil)
}

func (b *HTTPBridge) ClearStatus(ctx context.Context, panelIDs []string) error {
	return b.do(ctx, http.MethodPost, "/status/clear", struct {
		Panels []string `json:"panels"`
	}{panelIDs}, nil)
}

func (b *HTTPBridge) ReadGroups(ctx context.Context) ([]string, error) {
	var out struct {
		Panels []string `json:"panels"`
	}
	if err := b.do(ctx, http.MethodGet, "/groups", nil, &out); err != nil {
		return nil, err
	}
	return out.Panels, nil
}

func (b *HTTPBridge) do(ctx context.Context, method, path string, in, out any) error {
	start := time.Now()
	var body io.Reader
	if in != nil {
		buf, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.log.Error("tekla bridge request failed",
			"op", "tekla", "method", method, "path", path,
			"duration_ms", time.Since(start).Milliseconds(), "err", err)
		return fmt.Errorf("%w: %v", core.ErrTeklaUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		b.log.Warn("tekla bridge rejected the request",
			"op", "tekla", "method", method, "path", path, "status", resp.StatusCode,
			"duration_ms", time.Since(start).Milliseconds())
		return fmt.Errorf("tekla bridge HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			b.log.Error("tekla bridge returned an invalid response",
				"op", "tekla", "method", method, "path", path,
				"duration_ms", time.Since(start).Milliseconds(), "err", err)
			return fmt.Errorf("decode response: %w", err)
		}
	}
	b.log.Debug("tekla bridge request",
		"op", "tekla", "method", method, "path", path, "status", resp.StatusCode,
		"duration_ms", time.Since(start).Milliseconds())
	return nil
}
