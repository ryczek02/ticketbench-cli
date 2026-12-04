package sim

import (
	"bytes"
	"context"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistQuantiles(t *testing.T) {
	var h Hist
	for i := int64(1); i <= 10000; i++ {
		h.Add(i * 1000) // 1 µs .. 10 ms
	}
	for _, c := range []struct{ q, want float64 }{{.5, 5e6}, {.95, 9.5e6}, {.99, 9.9e6}} {
		got := h.Quantile(c.q)
		if math.Abs(got-c.want)/c.want > 0.05 {
			t.Errorf("q%.2f = %.0f, want %.0f ±5%%", c.q, got, c.want)
		}
	}
	if h.Count() != 10000 || h.Max() != 10_000_000 {
		t.Errorf("count %d max %d", h.Count(), h.Max())
	}
	var m Hist
	m.Merge(&h)
	m.Merge(&h)
	if m.Count() != 20000 || m.Quantile(.5) != h.Quantile(.5) {
		t.Errorf("merge: count %d", m.Count())
	}
	var empty Hist
	if empty.Quantile(.99) != 0 || empty.Mean() != 0 {
		t.Error("empty histogram must report 0")
	}
	h.Add(-5)
	h.Add(1 << 62)
}

func TestMixPick(t *testing.T) {
	m, err := MixByName("MIXED")
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 2))
	n := 200_000
	got := map[string]int{}
	for range n {
		got[m.pick(r)]++
	}
	for _, o := range m.Ops {
		share := 100 * float64(got[o.ID]) / float64(n)
		if math.Abs(share-m.Share(o.ID)) > 0.5 {
			t.Errorf("%s: %.2f%%, want %.2f%%", o.ID, share, m.Share(o.ID))
		}
	}
	if _, err := MixByName("nope"); err == nil {
		t.Error("unknown mix accepted")
	}
	if nextMix(Mixes[len(Mixes)-1]) != Mixes[0] {
		t.Error("nextMix does not wrap")
	}
}

func TestFormat(t *testing.T) {
	cases := map[string]string{
		HumanInt(1234567): "1 234 567", HumanInt(12): "12", HumanInt(-1000): "-1 000",
		Short(999): "999", Short(1500): "1.5k", Short(25_000): "25k", Short(3_200_000): "3.2M",
		Ms(0): "–", Ms(0.123): "0.12ms", Ms(4.56): "4.6ms", Ms(45.6): "46ms", Ms(1500): "1.50s",
		shortVersion("PostgreSQL 17.12 (Debian 17.12-1.pgdg13+1) on aarch64"): "17.12",
		shortVersion("11.8.9-MariaDB-ubu2404"):                                "11.8.9",
		shortVersion("8.0.38"):                                                "8.0.38",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestFakeRun(t *testing.T) {
	cfg := Config{
		Users: 8, Duration: 7 * time.Second, Tickets: 50_000, Seed: 42, Indexes: true, Mix: Mixes[0],
		Ramp: 300 * time.Millisecond, RushEvery: time.Second, RushSeats: 50, Stores: DefaultStores,
		Fake: true, Timeout: time.Second,
	}
	s, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	snap := s.Snapshot()
	if d := snap.Elapsed - cfg.Duration; d < 0 || d > 200*time.Millisecond {
		t.Errorf("elapsed %s, want the configured %s", snap.Elapsed, cfg.Duration)
	}
	if snap.Phase != PhaseDone || !snap.Started || snap.Checksum == "" {
		t.Fatalf("phase %v started %v checksum %q", snap.Phase, snap.Started, snap.Checksum)
	}
	for _, e := range snap.Engines {
		if e.Seed.Stage != StageReady || e.Seed.Rank < 1 {
			t.Errorf("%s: seed %+v", e.Name, e.Seed)
		}
		if e.Ops == 0 || e.Errs != 0 || len(e.Series) == 0 || e.AllP50 <= 0 {
			t.Errorf("%s: ops %d errs %d points %d p50 %.3f", e.Name, e.Ops, e.Errs, len(e.Series), e.AllP50)
		}
		if len(e.Rushes) == 0 || !e.Rushes[0].Consistent {
			t.Errorf("%s: rushes %+v", e.Name, e.Rushes)
		}
	}
	var log []string
	for _, ev := range snap.Events {
		log = append(log, ev.Text)
	}
	joined := strings.Join(log, "\n")
	for _, want := range []string{"checksums match", "doors open", "TICKET RUSH #1", "wins rush #1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("event log lacks %q:\n%s", want, joined)
		}
	}

	var out bytes.Buffer
	Summary(&out, snap)
	if !strings.Contains(out.String(), "winner by throughput") {
		t.Errorf("summary:\n%s", out.String())
	}
	dir := t.TempDir()
	if err := Save(dir, snap, s.Timeline()); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"summary.json", "timeline.csv", "operations.csv"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil || len(bytes.Split(b, []byte("\n"))) < 3 {
			t.Errorf("%s: %v, %d bytes", f, err, len(b))
		}
	}
}

func TestUnreachableStore(t *testing.T) {
	cfg := Config{Users: 1, Tickets: 50_000, Stores: []Store{{"postgres", "127.0.0.1:1"}}, Timeout: time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := New(ctx, cfg); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("err = %v", err)
	}
}
