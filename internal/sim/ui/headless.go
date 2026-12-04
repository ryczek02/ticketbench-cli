package ui

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/ryczek02/ticketbench-cli/internal/sim"
)

// Headless runs the simulation without the dashboard and prints a status
// line per engine every `every`, for pipes, CI and logs.
func Headless(ctx context.Context, s *sim.Sim, w io.Writer, every time.Duration) (sim.Snapshot, error) {
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	t := time.NewTicker(every)
	defer t.Stop()
	seen := 0
	phase := sim.Phase(-1)
	for {
		select {
		case err := <-done:
			snap := s.Snapshot()
			printEvents(w, snap, seen)
			return snap, err
		case <-t.C:
		}
		snap := s.Snapshot()
		seen = printEvents(w, snap, seen)
		if snap.Phase != phase {
			phase = snap.Phase
			fmt.Fprintf(w, "== %s\n", phase)
		}
		if snap.Phase != sim.PhaseRun {
			continue
		}
		for _, e := range snap.Engines {
			if e.Failed != "" {
				continue
			}
			rush := ""
			if e.RushOn {
				rush = "  rush running " + sim.Dur(e.RushFor)
			} else if n := len(e.Rushes); n > 0 {
				rush = "  last rush " + sim.Dur(e.Rushes[n-1].Took)
			}
			fmt.Fprintf(w, "%s %-10s %8s ops/s  p50 %-7s p95 %-7s p99 %-7s ok %-8s err %-5d users %d%s\n",
				clock(snap.Elapsed), e.Label, sim.HumanInt(int64(e.Rate)), sim.Ms(e.P50), sim.Ms(e.P95), sim.Ms(e.P99),
				sim.Short(float64(e.Ops)), e.Errs, e.Users, rush)
		}
	}
}

func printEvents(w io.Writer, s sim.Snapshot, seen int) int {
	n := min(s.EvTotal-seen, len(s.Events))
	for _, ev := range s.Events[len(s.Events)-n:] {
		who := "*"
		if ev.Engine >= 0 && ev.Engine < len(s.Engines) {
			who = s.Engines[ev.Engine].Label
		}
		fmt.Fprintf(w, "%s %-10s %s\n", ev.At.Format("15:04:05"), who, ev.Text)
	}
	return s.EvTotal
}
