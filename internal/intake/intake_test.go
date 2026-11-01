package intake

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"panel-tracker/internal/core"
)

type recorder struct {
	mu   sync.Mutex
	reqs []core.IntakeRequest
}

func (r *recorder) IntakeFile(_ context.Context, q core.IntakeRequest) (core.IntakeOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, q)
	return core.IntakeOutcome{Outcome: "queued"}, nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func TestIgnored(t *testing.T) {
	for _, n := range []string{".hidden.pdf", "~$N001.docx", "~WRL0001.tmp", "N001.pdf.part", "N001.crdownload",
		"N001 (conflicted copy 2026-10-25).pdf", "N001.sync-conflict-20261025.pdf", "Thumbs.db", "desktop.ini", "x.swp"} {
		if !Ignored(n) {
			t.Errorf("%q must be ignored", n)
		}
	}
	for _, n := range []string{"N001.pdf", "W045_rev2.png", "NW012-A.dwg", "plan.docx"} {
		if Ignored(n) {
			t.Errorf("%q must not be ignored", n)
		}
	}
}

func TestFingerprintChangesWithTheFile(t *testing.T) {
	at := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	base := Fingerprint("cloud", "N001.pdf", 100, at)
	if base != Fingerprint("cloud", "N001.pdf", 100, at) {
		t.Fatal("the same arrival must give the same fingerprint")
	}
	for name, other := range map[string]string{
		"size":   Fingerprint("cloud", "N001.pdf", 101, at),
		"time":   Fingerprint("cloud", "N001.pdf", 100, at.Add(time.Second)),
		"name":   Fingerprint("cloud", "N002.pdf", 100, at),
		"source": Fingerprint("share", "N001.pdf", 100, at),
	} {
		if other == base {
			t.Errorf("a different %s must give a different fingerprint", name)
		}
	}
}

func TestScanWaitsUntilFilesAreStable(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, mod time.Time) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	t0 := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	write("N001.pdf", "v1", t0)
	write("N002.pdf.part", "downloading", t0)      // partial: ignored
	write("notes.txt", "not a drawing", t0)         // extension not accepted
	write("drawing-without-number.pdf", "x", t0)    // still reported, with an empty panel id

	rec := &recorder{}
	w := New([]Source{{Name: "cloud", Path: dir, Target: core.StatusReadyToSend, Mode: "move", Create: true}}, Options{
		Node: "pc1", Settle: 5 * time.Second,
		Pattern:    regexp.MustCompile(`(?i)^([A-Z]{1,3}\d{2,5})`),
		Extensions: map[string]struct{}{".pdf": {}},
	}, rec, nil)

	clock := t0
	w.now = func() time.Time { return clock }
	ctx := context.Background()

	w.scanAll(ctx) // first sight: nothing is submitted yet
	clock = t0.Add(2 * time.Second)
	w.scanAll(ctx) // seen, but not stable for long enough
	if rec.count() != 0 {
		t.Fatalf("submitted too early: %d", rec.count())
	}

	clock = t0.Add(6 * time.Second)
	w.scanAll(ctx)
	if rec.count() != 2 {
		t.Fatalf("want 2 submissions (N001 and the unnumbered drawing), got %d: %+v", rec.count(), rec.reqs)
	}
	byName := map[string]core.IntakeRequest{}
	for _, q := range rec.reqs {
		byName[q.Name] = q
	}
	q := byName["N001.pdf"]
	if q.PanelID != "N001" || q.Target != core.StatusReadyToSend || q.Node != "pc1" || q.Source != "cloud" || q.Fingerprint == "" || !q.Create {
		t.Fatalf("bad request: %+v", q)
	}
	if byName["drawing-without-number.pdf"].PanelID != "" {
		t.Fatal("a name without a panel number must be submitted with an empty panel id")
	}

	clock = t0.Add(20 * time.Second)
	w.scanAll(ctx)
	if rec.count() != 2 {
		t.Fatalf("an unchanged file must be submitted once, got %d submissions", rec.count())
	}

	// a new version of the same file is a new arrival
	write("N001.pdf", "version two, longer", t0.Add(30*time.Second))
	clock = t0.Add(31 * time.Second)
	w.scanAll(ctx)
	clock = t0.Add(40 * time.Second)
	w.scanAll(ctx)
	if rec.count() != 3 {
		t.Fatalf("a replaced file must be submitted again, got %d submissions", rec.count())
	}
}
