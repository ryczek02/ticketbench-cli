package sim

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

// fakeProfile shapes a synthetic engine for --fake, the offline preview of
// the dashboard. The numbers only roughly follow the shape of the measured
// results; they are not measurements and the dashboard says so.
type fakeProfile struct {
	engine, version string
	slots           int                // operations served in parallel
	ms              map[string]float64 // mean latency per scenario
	loadPerM        time.Duration      // seeding time per million tickets
	bookMs          float64            // one booking attempt
	conflictRate    float64            // conflicts per seat per log10(clients)
}

var fakeProfiles = map[string]fakeProfile{
	"postgres": {"postgres", "17.6 (fake)", 48, map[string]float64{
		"R1": .08, "R2": .6, "R3": .3, "R4": .2, "J1": .4, "U1": .15, "U4": .15, "U5": .15, "R5": 4, "R6": 55, "J2": 8,
	}, 2400 * time.Millisecond, .25, .9},
	"mariadb": {"mariadb", "11.8.3 (fake)", 40, map[string]float64{
		"R1": .12, "R2": 1.4, "R3": .4, "R4": .3, "J1": .6, "U1": .2, "U4": .2, "U5": .2, "R5": 38, "R6": 390, "J2": 86,
	}, 2450 * time.Millisecond, .35, 1.4},
	"mongo": {"mongo", "8.0.15 (fake)", 48, map[string]float64{
		"R1": .15, "R2": .8, "R3": .4, "R4": .3, "J1": .5, "U1": .7, "U4": .3, "U5": .4, "R5": 12.6, "R6": 1290, "J2": 228,
	}, 3200 * time.Millisecond, .45, .6},
	"valkey": {"valkey", "8.1.4 (fake)", 24, map[string]float64{
		"R1": .05, "R2": 1.1, "R3": .2, "R4": .15, "J1": .4, "U1": .08, "U4": .08, "U5": .1, "R5": .3, "R6": .1, "J2": 244,
	}, 930 * time.Millisecond, .08, .2},
}

type fakeBackend struct {
	p     fakeProfile
	slots chan struct{}
	mu    sync.Mutex
	rng   *rand.Rand
}

func newFake(name string) (*fakeBackend, error) {
	p, ok := fakeProfiles[name]
	if !ok {
		return nil, fmt.Errorf("no fake profile for %q", name)
	}
	return &fakeBackend{p: p, slots: make(chan struct{}, p.slots), rng: rand.New(rand.NewPCG(uint64(len(name)), 7))}, nil
}

func (f *fakeBackend) noise() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return math.Exp(f.rng.NormFloat64() * 0.35)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (f *fakeBackend) Info(context.Context) (Info, error) {
	return Info{Engine: f.p.engine, Version: f.p.version}, nil
}

func (f *fakeBackend) Reset(ctx context.Context) error { return sleepCtx(ctx, 150*time.Millisecond) }

func (f *fakeBackend) Load(ctx context.Context, tickets int64, _ uint64) (LoadResult, error) {
	d := time.Duration(float64(f.p.loadPerM) * float64(tickets) / 1e6 * f.noise())
	if err := sleepCtx(ctx, d); err != nil {
		return LoadResult{}, err
	}
	return LoadResult{Took: d, Rows: tickets * 23 / 10, Checksum: "fake0000c0ffee00"}, nil
}

func (f *fakeBackend) SetIndexes(ctx context.Context, _ bool) error {
	return sleepCtx(ctx, 300*time.Millisecond)
}

func (f *fakeBackend) Execute(ctx context.Context, scenario string, _, _ int64, _ uint64, timeout time.Duration) (ExecResult, error) {
	select {
	case f.slots <- struct{}{}:
	case <-ctx.Done():
		return ExecResult{}, ctx.Err()
	}
	defer func() { <-f.slots }()
	ms, ok := f.p.ms[scenario]
	if !ok {
		ms = 0.5
	}
	d := time.Duration(ms * f.noise() * float64(time.Millisecond))
	if d > timeout {
		_ = sleepCtx(ctx, timeout)
		return ExecResult{ServerNs: timeout.Nanoseconds(), TimedOut: true}, nil
	}
	if err := sleepCtx(ctx, d); err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ServerNs: d.Nanoseconds(), Rows: 1}, nil
}

func (f *fakeBackend) Contend(ctx context.Context, clients, seats int, _ int64, _ uint64) (RushResult, error) {
	lc := math.Log10(float64(clients) + 1)
	conflicts := int64(float64(seats) * f.p.conflictRate * lc * f.noise())
	attempts := int64(seats) + conflicts
	par := math.Min(float64(clients), float64(f.p.slots))
	took := time.Duration(float64(attempts) * f.p.bookMs * f.noise() / par * (1 + lc/2) * float64(time.Millisecond))
	if err := sleepCtx(ctx, took); err != nil {
		return RushResult{}, err
	}
	p50 := time.Duration(f.p.bookMs * (1 + lc) * float64(time.Millisecond))
	return RushResult{
		Clients: clients, Seats: seats, Took: took, Attempts: attempts, Successes: int64(seats),
		Conflicts: conflicts, Consistent: true, P50: p50, P99: p50 * time.Duration(3+int(lc*2)),
	}, nil
}

func (f *fakeBackend) Close() error { return nil }
