package sim

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"text/tabwriter"
	"time"
)

// Summary prints the final standings of a finished simulation.
func Summary(w io.Writer, s Snapshot) {
	el := s.Elapsed.Round(time.Second)
	fake := ""
	if s.Cfg.Fake {
		fake = "  [FAKE DATA, no database]"
	}
	fmt.Fprintf(w, "\nticketbench simulation: %d users per engine, %s tickets, mix %s, %s%s\n\n",
		s.Users, HumanInt(s.Cfg.Tickets), s.Mix.Name, el, fake)

	order := make([]int, len(s.Engines))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := s.Engines[a], s.Engines[b]
		switch {
		case x.Failed != "" && y.Failed == "":
			return 1
		case x.Failed == "" && y.Failed != "":
			return -1
		case x.AvgRate > y.AvgRate:
			return -1
		case x.AvgRate < y.AvgRate:
			return 1
		}
		return 0
	})
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "#\tENGINE\tLOAD\tOPS\tOPS/S\tP50\tP99\tERRORS\tTIMEOUTS\tRUSHES\tBEST RUSH\tCONSISTENT\t")
	for r, i := range order {
		e := s.Engines[i]
		if e.Failed != "" {
			fmt.Fprintf(tw, "-\t%s\t\t\t\t\t\t\t\t\t\t%s\t\n", e.Label, e.Failed)
			continue
		}
		seed := "-"
		if e.Seed.Load > 0 {
			seed = Dur(e.Seed.Load)
		}
		cons := "-"
		if len(e.Rushes) > 0 {
			ok := 0
			for _, x := range e.Rushes {
				if x.Consistent {
					ok++
				}
			}
			cons = fmt.Sprintf("%d/%d", ok, len(e.Rushes))
		}
		best := "-"
		if e.BestRush > 0 {
			best = Dur(e.BestRush)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\t\n", r+1, e.Label, seed, HumanInt(e.Ops),
			HumanInt(int64(e.AvgRate)), Ms(e.AllP50), Ms(e.AllP99), e.Errs, e.TmOut, len(e.Rushes), best, cons)
	}
	_ = tw.Flush()
	if len(order) > 0 && s.Engines[order[0]].Failed == "" && s.Engines[order[0]].Ops > 0 {
		fmt.Fprintf(w, "\nwinner by throughput: %s\n", s.Engines[order[0]].Label)
	}
	fmt.Fprintln(w, "latency is measured inside the store around the database call; all engines ran at the same time on this host")
}

// Save writes summary.json, timeline.csv and operations.csv to dir.
func Save(dir string, s Snapshot, timeline map[string][]Point) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	type engineOut struct {
		Engine, Label, Version string
		Failed                 string `json:",omitempty"`
		Seed                   SeedState
		Ops, Errors, Timeouts  int64
		OpsPerSec              float64
		P50Ms, P99Ms           float64
		Rushes                 []RushResult
		Operations             []OpSnap
	}
	out := struct {
		Users, RushSeats int
		Tickets          int64
		Seed             uint64
		Mix              string
		Indexes, Fake    bool
		Think, Duration  string
		ChecksumAllEqual string
		Engines          []engineOut
	}{
		Users: s.Users, RushSeats: s.Cfg.RushSeats, Tickets: s.Cfg.Tickets, Seed: s.Cfg.Seed, Mix: s.Mix.Name,
		Indexes: s.Cfg.Indexes, Fake: s.Cfg.Fake, Think: s.Cfg.Think.String(), Duration: s.Elapsed.Round(time.Millisecond).String(),
		ChecksumAllEqual: s.Checksum,
	}
	for _, e := range s.Engines {
		out.Engines = append(out.Engines, engineOut{
			Engine: e.Name, Label: e.Label, Version: e.Version, Failed: e.Failed, Seed: e.Seed,
			Ops: e.Ops, Errors: e.Errs, Timeouts: e.TmOut, OpsPerSec: e.AvgRate, P50Ms: e.AllP50, P99Ms: e.AllP99,
			Rushes: e.Rushes, Operations: e.Ops2,
		})
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), b, 0o644); err != nil {
		return err
	}

	f, err := os.Create(filepath.Join(dir, "timeline.csv"))
	if err != nil {
		return err
	}
	cw := csv.NewWriter(f)
	_ = cw.Write([]string{"engine", "t_s", "ops_per_s", "errors", "timeouts", "p50_ms", "p95_ms", "p99_ms"})
	ff := func(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) }
	for _, e := range s.Engines {
		for _, p := range timeline[e.Name] {
			_ = cw.Write([]string{e.Name, ff(p.At.Seconds()), ff(p.Rate), strconv.FormatInt(p.Errs, 10), strconv.FormatInt(p.TimeOut, 10), ff(p.P50), ff(p.P95), ff(p.P99)})
		}
	}
	cw.Flush()
	if err := f.Close(); err != nil {
		return err
	}

	f, err = os.Create(filepath.Join(dir, "operations.csv"))
	if err != nil {
		return err
	}
	cw = csv.NewWriter(f)
	_ = cw.Write([]string{"engine", "scenario", "name", "count", "errors", "mean_ms", "p95_ms"})
	for _, e := range s.Engines {
		for _, o := range e.Ops2 {
			_ = cw.Write([]string{e.Name, o.ID, o.Name, strconv.FormatUint(o.Count, 10), strconv.FormatInt(o.Errs, 10), ff(o.MeanMs), ff(o.P95Ms)})
		}
	}
	cw.Flush()
	return f.Close()
}

// Timeline returns the whole time series of every engine.
func (s *Sim) Timeline() map[string][]Point {
	out := map[string][]Point{}
	for _, e := range s.engines {
		e.mu.Lock()
		out[e.name] = slices.Clone(e.series)
		e.mu.Unlock()
	}
	return out
}
