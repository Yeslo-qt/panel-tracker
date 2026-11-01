package config

import (
	"path/filepath"
	"testing"

	"panel-tracker/internal/core"
)

func TestParseDropFolders(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "data", "root")
	good := filepath.Join(string(filepath.Separator), "sync", "approved")
	got, err := parseDropFolders("cloud|"+good+"|ready_to_send|copy|skip; share|"+filepath.Join(string(filepath.Separator), "srv", "x")+"|hold", root)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if got[0].Name != "cloud" || got[0].Target != core.StatusReadyToSend || got[0].Mode != "copy" || got[0].Create {
		t.Fatalf("first entry: %+v", got[0])
	}
	if got[1].Mode != "move" || !got[1].Create || got[1].Target != core.StatusHold {
		t.Fatalf("defaults are move + create: %+v", got[1])
	}

	if out, err := parseDropFolders("  ;  ", root); err != nil || len(out) != 0 {
		t.Fatalf("empty input must give no folders, got %+v %v", out, err)
	}

	bad := map[string]string{
		"missing fields":    "cloud|/x",
		"bad status":        "cloud|/x|flying",
		"bad mode":          "cloud|/x|hold|teleport",
		"bad create":        "cloud|/x|hold|move|maybe",
		"bad name":          "my cloud|/x|hold",
		"duplicate":         "a|/x|hold;a|/y|hold",
		"inside the root":   "a|" + filepath.Join(root, "02_Ready_To_Send") + "|hold",
		"the root itself":   "a|" + root + "|hold",
	}
	for why, raw := range bad {
		if _, err := parseDropFolders(raw, root); err == nil {
			t.Errorf("%s: %q must be refused", why, raw)
		}
	}
}
