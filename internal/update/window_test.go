package update

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// windowStates are run files of a cask update from v0.2.5 to v0.2.6: a download with sizes, the
// install (a spinner and no percent), and the end of a run that succeeded and of one that rolled back.
func windowStates(t *testing.T) map[string]RunFile {
	t.Helper()
	from, to := Version{Minor: 2, Patch: 5}, Version{Minor: 2, Patch: 6}
	app := filepath.Join(t.TempDir(), "Knoll.app")
	os.MkdirAll(filepath.Join(app, "Contents"), 0o755)
	plan := Plan{Method: model.UpdateMethodHomebrew, Kind: KindBrewCask, Target: app, GOOS: "darwin", GOARCH: "arm64",
		Brew: BrewInstall{Prefix: "/p", Brew: "/p/bin/brew", Tap: "knoll-test/knoll"}}
	request := func(home string) RunRequest {
		r := NewRequest(plan, home, NewRunID(), from, to)
		r.PID, r.Start, r.Relaunch = 4242, StartApp, true
		r.Launch = &Launch{Path: "/usr/bin/open", Args: []string{app}}
		r.HealthTimeout = time.Second
		return r
	}
	out := map[string]RunFile{}

	home := t.TempDir()
	now := time.Unix(1000, 0)
	u := &Updater{Home: home, Req: request(home), Log: slog.New(slog.DiscardHandler), Sys: UpdaterSys{Now: func() time.Time { return now }}}
	u.f = *NewRunFile(u.Req, now)
	for _, id := range []string{StepWait, StepBackup, StepBrewUpdate} {
		u.begin(id, -1)
		u.end(id, model.StepDone)
	}
	u.line("==> Updated Homebrew from 41faef3028 to 3ee8416c08.")
	u.begin(StepDownload, -1)
	u.line("Downloading Knoll-0.2.6-macos-universal.dmg from api.github.com")
	u.bytes(StepDownload, 11_200_000, 52_200_000)
	now = now.Add(2 * time.Second)
	u.bytes(StepDownload, 23_400_000, 52_200_000)
	out["1-download"] = u.RunFile()
	now = now.Add(5 * time.Second)
	u.bytes(StepDownload, 52_200_000, 52_200_000)
	u.line("Downloaded Knoll-0.2.6-macos-universal.dmg (52.2 MB), SHA-256 OK")
	u.begin(StepInstall, -1)
	u.line("==> Upgrading mburakdonmez/knoll/knoll")
	out["2-install"] = u.RunFile()

	c := newCaskTap(t)
	c.version = to.String()
	answer := func(cmd Command) ([]string, error) {
		if cmd.Path == "/usr/bin/plutil" {
			if cmd.Args[1] == "CFBundleShortVersionString" {
				return []string{"0.2.6"}, nil
			}
			return []string{"Knoll v0.2.6"}, nil
		}
		if cmd.Path == "/usr/bin/pgrep" {
			return nil, exitErr(1)
		}
		return c.answer(cmd)
	}
	for _, run := range []struct {
		name    string
		healthy bool   // the new version answers
		tapSum  string // the SHA-256 in the tap
		state   string
	}{
		{"3-succeeded", true, c.sum, model.UpdateRunSucceeded},
		{"4-rolled-back", false, c.sum, model.UpdateRunRolledBack},
		{"5-rolled-back-checksum", true, strings.Repeat("ab", 32), model.UpdateRunRolledBack},
	} {
		home := t.TempDir()
		c.tapSum = run.tapSum
		restore := "/usr/bin/ditto " + filepath.Join(BackupDir(home), "Knoll.app") + " " + app
		fr := &fakeRunner{answer: answer}
		u := &Updater{Home: home, Req: request(home), Sys: fakeSys(fr.run, func(context.Context) (string, error) {
			if run.healthy || slices.Contains(fr.commands(), restore) {
				return "v" + map[bool]string{true: "0.2.5", false: "0.2.6"}[slices.Contains(fr.commands(), restore)], nil
			}
			return "", errors.New("no answer")
		})}
		u.Req.BrewSum = c.sum
		u.Run(context.Background())
		if out[run.name] = u.RunFile(); out[run.name].Run.State != run.state {
			t.Fatalf("%s: run %+v", run.name, out[run.name].Run)
		}
	}
	return out
}

// The progress window draws each state offscreen, in light and dark mode: the text uses the label
// colors, and the bar keeps the accent color in a window that is not active.
// KNOLL_TEST_WINDOW_SHOTS=<dir> keeps the PNGs there.
func TestProgressWindowSnapshots(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	dir := os.Getenv("KNOLL_TEST_WINDOW_SHOTS")
	if dir == "" {
		dir = t.TempDir()
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	script := filepath.Join(tmp, "window.js")
	if err := os.WriteFile(script, windowJS, 0o600); err != nil {
		t.Fatal(err)
	}
	var files, names []string
	for name, f := range windowStates(t) {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(tmp, name+".json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		files, names = append(files, p), append(names, name)
	}
	for _, look := range []string{"light", "dark"} {
		cmd := exec.Command("/usr/bin/osascript", append([]string{"-l", "JavaScript", script}, files...)...)
		cmd.Env = append(os.Environ(), SnapshotsEnv+"="+dir, "KNOLL_UPDATER_APPEARANCE="+look)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("osascript (%s): %v\n%s", look, err, out)
		}
		for _, name := range names {
			img := readPNG(t, filepath.Join(dir, name+"-"+look+".png"))
			b := img.Bounds()
			if b.Dx() != 460 && b.Dx() != 920 {
				t.Fatalf("%s-%s: width %d", name, look, b.Dx())
			}
			bg := luma(img, b.Min.X+2, b.Min.Y+2)
			if (look == "dark") != (bg < 0.3) {
				t.Errorf("%s-%s: background luma %.2f", name, look, bg)
			}
			// The step line under the title has the full label color, not a grey one.
			lo, hi := band(img, 48, 66)
			rolledBack := strings.Contains(name, "rolled-back")
			if !rolledBack && ((look == "light" && lo > 0.25) || (look == "dark" && hi < 0.75)) {
				t.Errorf("%s-%s: the step text is grey (luma %.2f to %.2f)", name, look, lo, hi)
			}
			if rolledBack {
				continue // red text in two lines, no bar
			}
			// The bar: the fill differs from the track.
			if lo, hi = band(img, 82, 86); hi-lo < 0.2 {
				t.Errorf("%s-%s: no bar fill (luma %.2f to %.2f)", name, look, lo, hi)
			}
		}
	}
}

func readPNG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func luma(img image.Image, x, y int) float64 {
	r, g, b, _ := img.At(x, y).RGBA()
	return (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)) / 0xffff
}

// band is the lowest and highest luma between y0 and y1 points from the top (all of the width).
func band(img image.Image, y0, y1 int) (lo, hi float64) {
	b := img.Bounds()
	scale := b.Dx() / 460
	lo, hi = 1, 0
	for y := b.Min.Y + y0*scale; y < b.Min.Y+y1*scale; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			l := luma(img, x, y)
			lo, hi = min(lo, l), max(hi, l)
		}
	}
	return lo, hi
}
