// Command seed writes demo drawings (PNG) into the status folders and two prints into the Inbox,
// so the grid, overlay and duplicate detection can be tried immediately.
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
	"path/filepath"

	"panel-tracker/internal/config"
	"panel-tracker/internal/core"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		log.Fatal(err)
	}

	layout := []struct {
		status core.Status
		ids    []string
	}{
		{core.StatusReadyToBackCheck, ids("N", 1, 6)},
		{core.StatusReadyToSend, ids("N", 7, 12)},
		{core.StatusSentToClient, ids("W", 1, 10)},
		{core.StatusProblem, ids("W", 11, 12)},
		{core.StatusHold, ids("W", 13, 13)},
	}
	n := 0
	for _, l := range layout {
		for _, id := range l.ids {
			write(filepath.Join(cfg.StatusDirs[l.status], id+".png"), n)
			n++
		}
	}
	write(filepath.Join(cfg.InboxDir, "N099.png"), n)           // brand-new print → auto-registered
	write(filepath.Join(cfg.InboxDir, "N001_reprint.png"), n+1) // same panel as N001 → duplicate warning
	fmt.Println("seeded:", cfg.RootDir)
}

func ids(prefix string, from, to int) []string {
	out := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf("%s%03d", prefix, i))
	}
	return out
}

// write draws a fake panel elevation; openings shift with the seed so overlays show differences.
func write(path string, seed int) {
	if _, err := os.Stat(path); err == nil {
		return
	}
	img := image.NewGray(image.Rect(0, 0, 1600, 1000))
	for i := range img.Pix {
		img.Pix[i] = 255
	}
	frame(img, 100, 100, 1500, 900, 6)
	shift := (seed % 7) * 14
	frame(img, 220+shift, 220, 520+shift, 520, 4)
	frame(img, 700, 220, 1000, 520, 4)
	frame(img, 1150, 300+shift, 1380, 800, 4)
	if seed%2 == 1 {
		frame(img, 300, 620, 600, 800, 4)
	}
	f, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
}

func frame(img *image.Gray, x0, y0, x1, y1, t int) {
	box(img, x0, y0, x1, y0+t)
	box(img, x0, y1-t, x1, y1)
	box(img, x0, y0, x0+t, y1)
	box(img, x1-t, y0, x1, y1)
}

func box(img *image.Gray, x0, y0, x1, y1 int) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetGray(x, y, color.Gray{Y: 0})
		}
	}
}
