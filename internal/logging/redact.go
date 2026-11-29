package logging

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// Redacted replaces a value that must never reach a log sink.
const Redacted = "[REDACTED]"

// Sensitive attribute names. Matching is case-insensitive and substring-based: "smtp_password",
// "client_secret", "PT_WEBHOOK_SECRET" and "webhook_url" are all covered.
var sensitiveKeys = []string{
	"password", "passwd", "pwd", "secret", "token", "credential",
	"authorization", "api_key", "apikey", "api-key", "private_key",
	"privatekey", "client_secret", "dsn", "database_url", "url",
}

var (
	// postgres://user:password@host/db and similar connection strings.
	userinfoRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`)
	// "Authorization: Bearer <token>" and bare Basic credentials.
	authRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	// key=value / key: value pairs in wrapped error messages. The key may have a prefix, so
	// PT_SMTP_PASSWORD=... and smtp_password: ... are both covered.
	kvRe = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|client[_-]?secret|authorization|credential)[a-z0-9_.-]*)\s*[=:]\s*("[^"]*"|'[^']*'|[^\s,;&]+)`)
)

// RedactText removes the common shapes of secrets from a free-form message or error string.
// It is intentionally conservative: a false positive costs a few characters, a false negative
// publishes a credential.
func RedactText(s string) string {
	if s == "" {
		return s
	}
	s = userinfoRe.ReplaceAllString(s, "${1}"+Redacted+"@")
	s = authRe.ReplaceAllString(s, "$1 "+Redacted)
	s = kvRe.ReplaceAllString(s, "$1="+Redacted)
	return s
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	for _, name := range sensitiveKeys {
		if strings.Contains(lower, name) {
			return true
		}
	}
	return false
}

// redactHandler filters every record, including attributes added with WithAttrs, so a caller
// cannot leak a secret by passing it to a logger that was configured without thinking about it.
type redactHandler struct{ inner slog.Handler }

func newRedactHandler(inner slog.Handler) slog.Handler { return redactHandler{inner: inner} }

func (h redactHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h redactHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, RedactText(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return h.inner.Handle(ctx, out)
}

func (h redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	safe := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		safe = append(safe, redactAttr(a))
	}
	return redactHandler{inner: h.inner.WithAttrs(safe)}
}

func (h redactHandler) WithGroup(name string) slog.Handler {
	return redactHandler{inner: h.inner.WithGroup(name)}
}

func redactAttr(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	if isSensitiveKey(a.Key) {
		return slog.String(a.Key, Redacted)
	}
	switch a.Value.Kind() {
	case slog.KindGroup:
		group := a.Value.Group()
		safe := make([]any, 0, len(group))
		for _, child := range group {
			safe = append(safe, redactAttr(child))
		}
		return slog.Group(a.Key, safe...)
	case slog.KindString:
		return slog.String(a.Key, RedactText(a.Value.String()))
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok {
			return slog.String(a.Key, RedactText(err.Error()))
		}
		// fmt.Sprint is what the text handler would print anyway; filtering it is safer than
		// letting an arbitrary value carry a secret through a custom Stringer.
		return slog.String(a.Key, RedactText(fmt.Sprint(a.Value.Any())))
	default:
		return a
	}
}
