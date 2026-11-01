package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"panel-tracker/internal/core"
	"panel-tracker/internal/mail"
)

// DropFolder is an external folder whose arrivals change a panel's status.
type DropFolder struct {
	Name   string
	Path   string
	Target core.Status
	Mode   string // move | copy
	Create bool
}

func (c *Config) loadWorkflow() error {
	host, _ := os.Hostname()
	c.NodeName = getenv("PT_NODE_NAME", host)
	c.IntakePoll = time.Duration(getenvInt("PT_INTAKE_POLL_SECONDS", 5, 1, 3600)) * time.Second
	c.IntakeSettle = time.Duration(getenvInt("PT_INTAKE_SETTLE_SECONDS", 5, 1, 600)) * time.Second

	provider := strings.ToLower(getenv("PT_MAIL_PROVIDER", "none"))
	c.Mail = mail.Config{
		Provider: provider,
		From:     strings.TrimSpace(os.Getenv("PT_MAIL_FROM")),
		MaxBytes: int64(getenvInt("PT_MAIL_MAX_MB", 20, 1, 100)) << 20,
		SMTP: mail.SMTPConfig{
			Host:     strings.TrimSpace(os.Getenv("PT_SMTP_HOST")),
			Port:     getenvInt("PT_SMTP_PORT", 587, 1, 65535),
			User:     strings.TrimSpace(os.Getenv("PT_SMTP_USER")),
			Password: os.Getenv("PT_SMTP_PASSWORD"),
			Security: strings.ToLower(getenv("PT_SMTP_SECURITY", "starttls")),
			Hostname: host,
		},
		Graph: mail.GraphConfig{
			Tenant:       strings.TrimSpace(os.Getenv("PT_GRAPH_TENANT")),
			ClientID:     strings.TrimSpace(os.Getenv("PT_GRAPH_CLIENT_ID")),
			ClientSecret: os.Getenv("PT_GRAPH_CLIENT_SECRET"),
			Sender:       strings.TrimSpace(os.Getenv("PT_GRAPH_SENDER")),
		},
		Dir: getenv("PT_MAIL_DIR", filepath.Join(c.RootDir, "_outbox")),
	}
	c.SentRequiresMail = getenvBool("PT_SENT_REQUIRES_MAIL", provider != "" && provider != "none")

	folders, err := parseDropFolders(os.Getenv("PT_DROP_FOLDERS"), c.RootDir)
	if err != nil {
		return fmt.Errorf("PT_DROP_FOLDERS: %w", err)
	}
	c.DropFolders = folders
	return nil
}

var dropNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// parseDropFolders reads "name|path|status[|move|copy[|create|skip]]" entries separated by ";".
// Example: cloud|D:\Nextcloud\Approved|ready_to_send|move|create;share|\\srv\checked|ready_to_send
func parseDropFolders(raw, root string) ([]DropFolder, error) {
	var out []DropFolder
	seen := map[string]bool{}
	for _, entry := range strings.Split(raw, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		f := strings.Split(entry, "|")
		if len(f) < 3 {
			return nil, fmt.Errorf("%q: use name|path|status[|move or copy[|create or skip]]", entry)
		}
		d := DropFolder{Name: strings.TrimSpace(f[0]), Mode: "move", Create: true}
		if !dropNameRe.MatchString(d.Name) {
			return nil, fmt.Errorf("%q: the name must be 1-32 letters, digits, '_' or '-'", d.Name)
		}
		if seen[d.Name] {
			return nil, fmt.Errorf("the name %q is used twice", d.Name)
		}
		seen[d.Name] = true

		path := strings.TrimSpace(f[1])
		if path == "" {
			return nil, fmt.Errorf("%s: the path is empty", d.Name)
		}
		d.Path = filepath.Clean(path)
		if root != "" && insideDir(root, d.Path) {
			return nil, fmt.Errorf("%s: the drop folder must be outside PT_ROOT (%s), or files would be moved in circles", d.Name, root)
		}
		st, err := core.ParseStatus(strings.TrimSpace(f[2]))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		d.Target = st
		if len(f) > 3 && strings.TrimSpace(f[3]) != "" {
			switch m := strings.ToLower(strings.TrimSpace(f[3])); m {
			case "move", "copy":
				d.Mode = m
			default:
				return nil, fmt.Errorf("%s: the mode must be move or copy, got %q", d.Name, m)
			}
		}
		if len(f) > 4 && strings.TrimSpace(f[4]) != "" {
			switch v := strings.ToLower(strings.TrimSpace(f[4])); v {
			case "create", "true", "yes":
				d.Create = true
			case "skip", "false", "no":
				d.Create = false
			default:
				return nil, fmt.Errorf("%s: write create or skip, got %q", d.Name, v)
			}
		}
		out = append(out, d)
	}
	return out, nil
}

func insideDir(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
