package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/ryczek02/ticketbench-cli/internal/sim"
)

func fakeSim(t *testing.T, d time.Duration) *sim.Sim {
	t.Helper()
	cfg := sim.Config{
		Users: 20, Duration: d, Tickets: 100_000, Seed: 42, Indexes: true, Mix: sim.Mixes[0],
		Ramp: 500 * time.Millisecond, RushEvery: 2 * time.Second, RushSeats: 100, Stores: sim.DefaultStores,
		Fake: true, Timeout: time.Second,
	}
	s, err := sim.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// checkScreen verifies that a frame fills the terminal exactly: h lines of
// w cells, so the dashboard never scrolls or wraps.
func checkScreen(t *testing.T, name, out string, w, h int) {
	t.Helper()
	lines := strings.Split(out, "\n")
	if len(lines) != h {
		t.Errorf("%s %dx%d: %d lines", name, w, h, len(lines))
	}
	for i, l := range lines {
		if lw := lipgloss.Width(l); lw != w {
			t.Errorf("%s %dx%d: line %d is %d cells wide: %q", name, w, h, i, lw, ansi.Strip(l))
			break
		}
	}
	if dir := os.Getenv("SIM_DUMP"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, name+".ans"), []byte(out), 0o644)
		_ = os.WriteFile(filepath.Join(dir, name+".txt"), []byte(ansi.Strip(out)), 0o644)
	}
}

var sizes = [][2]int{{60, 20}, {80, 24}, {100, 30}, {120, 36}, {160, 45}, {200, 50}, {240, 60}}

func TestScreensFillTerminal(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	s := fakeSim(t, 7*time.Second)
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()

	time.Sleep(300 * time.Millisecond)
	seed := s.Snapshot()
	if seed.Phase != sim.PhaseSeed {
		t.Fatalf("phase %v, want seeding", seed.Phase)
	}
	for _, sz := range sizes {
		checkScreen(t, "seed", render(seed, frameState{w: sz[0], h: sz[1], frame: 3}), sz[0], sz[1])
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	live := s.Snapshot()
	if live.Phase != sim.PhaseDone || len(live.Engines) != 4 {
		t.Fatalf("phase %v, %d engines", live.Phase, len(live.Engines))
	}
	for _, e := range live.Engines {
		if e.Ops == 0 || len(e.Rushes) == 0 {
			t.Errorf("%s: %d ops, %d rushes", e.Name, e.Ops, len(e.Rushes))
		}
	}
	live.Phase = sim.PhaseRun
	for _, sz := range sizes {
		name := "live-" + strings.Join([]string{itoa(sz[0]), itoa(sz[1])}, "x")
		checkScreen(t, name, render(live, frameState{w: sz[0], h: sz[1], frame: 5}), sz[0], sz[1])
	}
}

func itoa(n int) string {
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestBraille(t *testing.T) {
	out := braille(4, 2, 10, []Series{{Values: []float64{0, 5, 10, 10, 5, 0, 2, 8}, Color: "#ffffff"}}, false)
	if len(out) != 2 {
		t.Fatalf("%d rows", len(out))
	}
	for _, l := range out {
		if w := lipgloss.Width(l); w != 4 {
			t.Errorf("row width %d", w)
		}
	}
}

// TestRealDump renders frames from a run against the real stores: seeding,
// a ticket rush in progress, the live dashboard and the final state. It runs
// only with SIM_REAL=1 and the docker compose stack up; SIM_SIZE=WxH sets
// the terminal size (default 200x50).
func TestRealDump(t *testing.T) {
	if os.Getenv("SIM_REAL") == "" {
		t.Skip("set SIM_REAL=1 with the stack running")
	}
	w, h := 200, 50
	if sz := os.Getenv("SIM_SIZE"); sz != "" {
		if _, err := fmt.Sscanf(sz, "%dx%d", &w, &h); err != nil {
			t.Fatal(err)
		}
	}
	lipgloss.SetColorProfile(termenv.TrueColor)
	cfg := sim.Config{
		Users: 30, Duration: 40 * time.Second, Tickets: 500_000, Seed: 42, Indexes: true, Mix: sim.Mixes[0],
		Ramp: 3 * time.Second, RushEvery: 12 * time.Second, RushSeats: 500, Stores: sim.DefaultStores,
		Timeout: 10 * time.Second, Conns: 8, NoSeed: os.Getenv("SIM_NOSEED") != "",
	}
	s, err := sim.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background()) }()
	frame, seedShot, rushShot := 0, false, false
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			snap := s.Snapshot()
			snap.Phase = sim.PhaseRun
			checkScreen(t, "real-final", render(snap, frameState{w: w, h: h}), w, h)
			for _, e := range snap.Engines {
				t.Logf("%s: %d ops, %d errors (%s), %d rushes", e.Name, e.Ops, e.Errs, e.LastErr, len(e.Rushes))
			}
			return
		case <-time.After(700 * time.Millisecond):
			frame += 7
			snap := s.Snapshot()
			f := frameState{w: w, h: h, frame: frame}
			switch {
			case snap.Phase == sim.PhaseSeed && !seedShot && seedHalfway(snap):
				seedShot = true
				checkScreen(t, "real-seed", render(snap, f), w, h)
			case snap.Phase == sim.PhaseRun && anyRush(snap) && !rushShot && snap.RushSeq >= 2:
				rushShot = true
				checkScreen(t, "real-rush", render(snap, f), w, h)
			case snap.Phase == sim.PhaseRun && !anyRush(snap) && snap.RushSeq >= 2:
				checkScreen(t, "real-live", render(snap, f), w, h)
			}
		}
	}
}

// seedHalfway is true when some engines finished seeding and some did not.
func seedHalfway(s sim.Snapshot) bool {
	ready := 0
	for _, e := range s.Engines {
		if e.Seed.Stage == sim.StageReady {
			ready++
		}
	}
	return ready > 0 && ready < len(s.Engines)
}
