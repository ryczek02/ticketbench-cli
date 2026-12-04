// Package sim runs a live load simulation against the four store services
// and keeps the statistics the dashboard draws: the same virtual users hit
// every database at the same time, so the engines race side by side.
package sim

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Tick is the sampling period of the time series.
const Tick = 500 * time.Millisecond

// maxSnapPoints bounds the time series copied into a snapshot (the widest
// chart shows fewer points); Timeline returns all of them.
const maxSnapPoints = 600

// window is the number of ticks the "current" latency quantiles cover.
const window = 10

// Store names one store service.
type Store struct {
	Name string // postgres, mariadb, mongo, valkey
	Addr string
}

// DefaultStores are the store services as docker compose publishes them.
var DefaultStores = []Store{
	{"postgres", "localhost:7001"},
	{"mariadb", "localhost:7002"},
	{"mongo", "localhost:7003"},
	{"valkey", "localhost:7004"},
}

// Config of one simulation.
type Config struct {
	Users       int
	Duration    time.Duration // 0 = until stopped
	Tickets     int64
	Seed        uint64
	NoSeed      bool // use the data already loaded
	Indexes     bool
	Mix         *Mix
	Think       time.Duration
	Ramp        time.Duration
	RushEvery   time.Duration // 0 = only on demand
	RushSeats   int
	RushClients int // 0 = number of users, at most 1000
	Stores      []Store
	Fake        bool
	Timeout     time.Duration
	Conns       int
}

// Phase of the simulation.
type Phase int32

const (
	PhaseSeed Phase = iota
	PhaseRun
	PhaseDone
)

func (p Phase) String() string {
	return [...]string{"SEEDING", "LIVE", "DONE"}[p]
}

// Seeding stages of one engine.
const (
	StageWait    = "waiting"
	StageReset   = "reset"
	StageLoad    = "load"
	StageIndexes = "indexes"
	StageReady   = "ready"
	StageSkipped = "skipped"
	StageFailed  = "failed"
)

// SeedState is the seeding progress of one engine.
type SeedState struct {
	Stage      string
	StageStart time.Time
	Started    time.Time
	Reset      time.Duration
	Load       time.Duration // server-side load time
	Indexes    time.Duration
	Total      time.Duration
	Rows       int64
	Checksum   string
	Err        string
	Rank       int // 1 = seeded first
}

// Event is one line of the event log.
type Event struct {
	At     time.Time
	Engine int // -1 for general events
	Text   string
	Good   bool
	Bad    bool
}

type opAgg struct {
	hist Hist
	errs int64
}

type tickData struct {
	ops, errs, tmo int64
	hist           Hist
}

// Point is one closed tick of an engine's time series.
type Point struct {
	At            time.Duration
	Rate          float64 // successful operations per second
	Errs, TimeOut int64
	P50, P95, P99 float64 // ms
}

type engine struct {
	idx     int
	name    string
	label   string
	version string
	b       Backend

	mu        sync.Mutex
	seed      SeedState
	failed    string
	cur       tickData
	recent    []Hist // last `window` closed ticks
	series    []Point
	total     Hist
	ops       int64
	errs      int64
	tmo       int64
	perOp     map[string]*opAgg
	lastErr   string
	lastErrAt time.Time
	rushes    []RushResult
	rushOn    bool
	rushStart time.Time
	rushErr   string

	users []context.CancelFunc // guarded by Sim.usersMu
}

// Sim is a running simulation.
type Sim struct {
	cfg     Config
	engines []*engine

	mix     atomic.Pointer[Mix]
	paused  atomic.Bool
	target  atomic.Int64 // virtual users per engine
	manual  atomic.Bool  // +/- was used: the ramp stops
	phase   atomic.Int32
	started time.Time    // creation, the clock of the seeding phase
	runAt   atomic.Int64 // unix nano: start of the load phase
	endAt   atomic.Int64 // unix nano: end of the load phase, freezes the clock

	usersMu sync.Mutex
	wg      sync.WaitGroup

	evMu     sync.Mutex
	events   []Event
	evTotal  int
	leader   int
	pending  int
	pendingN int
	checksum string

	rushNow  chan struct{}
	rushSeq  atomic.Int64
	rushNext atomic.Int64 // unix nano of the next scheduled rush
}

// Labels of the engines in the dashboard.
var engineLabels = map[string]string{
	"postgres": "PostgreSQL",
	"mariadb":  "MariaDB",
	"mongo":    "MongoDB",
	"valkey":   "Valkey",
}

// New connects to every store (or builds the fake ones) and checks that
// each answers. It fails when any store is unreachable.
func New(ctx context.Context, cfg Config) (*Sim, error) {
	if cfg.Users < 1 {
		return nil, errors.New("users must be at least 1")
	}
	if cfg.Mix == nil {
		cfg.Mix = Mixes[0]
	}
	if cfg.Conns < 1 {
		cfg.Conns = 8
	}
	s := &Sim{cfg: cfg, leader: -1, pending: -1, rushNow: make(chan struct{}, 1), started: time.Now()}
	s.mix.Store(cfg.Mix)
	var errs []string
	for i, st := range cfg.Stores {
		var b Backend
		var err error
		if cfg.Fake {
			b, err = newFake(st.Name)
		} else {
			b, err = dialStore(st.Addr, cfg.Conns)
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s (%s): %v", st.Name, st.Addr, err))
			continue
		}
		label := engineLabels[st.Name]
		if label == "" {
			label = st.Name
		}
		e := &engine{idx: i, name: st.Name, label: label, b: b, perOp: map[string]*opAgg{}}
		e.seed.Stage = StageWait
		ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := b.Info(ictx)
		cancel()
		if err != nil {
			_ = b.Close()
			errs = append(errs, fmt.Sprintf("%s (%s): %s", st.Name, st.Addr, errText(err)))
			continue
		}
		e.version = shortVersion(info.Version)
		s.engines = append(s.engines, e)
	}
	if len(errs) > 0 {
		s.Close()
		return nil, fmt.Errorf("stores not reachable:\n  %s", strings.Join(errs, "\n  "))
	}
	if len(s.engines) == 0 {
		return nil, errors.New("no stores selected")
	}
	return s, nil
}

// shortVersion trims "PostgreSQL 17.6 (Debian ...) on aarch64..." to the
// version number and keeps short strings as they are.
func shortVersion(v string) string {
	f := strings.Fields(v)
	for _, w := range f {
		if w != "" && w[0] >= '0' && w[0] <= '9' {
			if i := strings.Index(w, "-"); i > 0 && strings.Contains(w, "MariaDB") {
				w = w[:i]
			}
			return strings.TrimSuffix(w, ",")
		}
	}
	if len(v) > 16 {
		return v[:16]
	}
	return v
}

// Close releases the connections.
func (s *Sim) Close() {
	for _, e := range s.engines {
		_ = e.b.Close()
	}
}

// Config returns the configuration.
func (s *Sim) Config() Config { return s.cfg }

// TogglePause stops or resumes sending operations.
func (s *Sim) TogglePause() bool {
	p := !s.paused.Load()
	s.paused.Store(p)
	if p {
		s.event(-1, "paused", false, false)
	} else {
		s.event(-1, "resumed", false, false)
	}
	return p
}

// CycleMix switches every user to the next operation mix.
func (s *Sim) CycleMix() *Mix {
	m := nextMix(s.mix.Load())
	s.mix.Store(m)
	s.event(-1, "mix -> "+m.Name+": "+m.Desc, false, false)
	return m
}

// ScaleUsers changes the number of users per engine by a factor.
func (s *Sim) ScaleUsers(up bool) {
	if s.Phase() != PhaseRun {
		return
	}
	n := s.target.Load()
	step := max(1, n/4)
	if up {
		n += step
	} else {
		n = max(1, n-step)
	}
	n = min(n, 5000)
	s.manual.Store(true)
	s.target.Store(n)
	s.event(-1, fmt.Sprintf("users per engine -> %d", n), false, false)
}

// Rush asks for a ticket rush now.
func (s *Sim) Rush() {
	select {
	case s.rushNow <- struct{}{}:
	default:
	}
}

// Phase returns the current phase.
func (s *Sim) Phase() Phase { return Phase(s.phase.Load()) }

func (s *Sim) since() time.Duration {
	if at := s.runAt.Load(); at > 0 {
		if end := s.endAt.Load(); end > 0 {
			return time.Duration(end - at)
		}
		return time.Since(time.Unix(0, at))
	}
	return time.Since(s.started)
}

func (s *Sim) event(engine int, text string, good, bad bool) {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	s.events = append(s.events, Event{At: time.Now(), Engine: engine, Text: text, Good: good, Bad: bad})
	s.evTotal++
	if len(s.events) > 200 {
		s.events = slices.Clone(s.events[100:])
	}
}

// Run seeds the databases (unless NoSeed), then drives the load until ctx
// ends or the duration passes.
func (s *Sim) Run(ctx context.Context) error {
	s.phase.Store(int32(PhaseSeed))
	if err := s.seedAll(ctx); err != nil {
		s.phase.Store(int32(PhaseDone))
		return err
	}
	if ctx.Err() != nil {
		s.phase.Store(int32(PhaseDone))
		return nil
	}
	// Let the seeding result stay on screen for a moment.
	_ = sleepCtx(ctx, 1500*time.Millisecond)

	// The duration ends the run by cancelling, not by a deadline: a deadline
	// would travel to the stores with every request, and the stores would
	// report DeadlineExceeded a moment before the client notices it itself.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.cfg.Duration > 0 {
		t := time.AfterFunc(s.cfg.Duration, cancel)
		defer t.Stop()
	}
	s.runAt.Store(time.Now().UnixNano())
	s.phase.Store(int32(PhaseRun))
	s.event(-1, fmt.Sprintf("doors open: %d users per engine, mix %s", s.cfg.Users, s.mix.Load().Name), true, false)

	var bg sync.WaitGroup
	bg.Add(3)
	go func() { defer bg.Done(); s.collect(ctx) }()
	go func() { defer bg.Done(); s.manageUsers(ctx) }()
	go func() { defer bg.Done(); s.rushLoop(ctx) }()
	<-ctx.Done()
	s.endAt.Store(time.Now().UnixNano())
	bg.Wait()
	s.usersMu.Lock()
	for _, e := range s.engines {
		for _, c := range e.users {
			c()
		}
		e.users = nil
	}
	s.usersMu.Unlock()
	s.wg.Wait()
	s.phase.Store(int32(PhaseDone))
	return nil
}

// ---------------------------------------------------------------- seeding

func (s *Sim) setSeed(e *engine, f func(*SeedState)) {
	e.mu.Lock()
	f(&e.seed)
	e.mu.Unlock()
}

func (s *Sim) seedAll(ctx context.Context) error {
	if s.cfg.NoSeed {
		for _, e := range s.engines {
			s.setSeed(e, func(st *SeedState) { st.Stage = StageSkipped })
		}
		s.event(-1, "seeding skipped, using the data already loaded", false, false)
		return nil
	}
	s.event(-1, fmt.Sprintf("seeding %s tickets into %d databases at once", HumanInt(s.cfg.Tickets), len(s.engines)), false, false)
	var wg sync.WaitGroup
	var rank atomic.Int32
	for _, e := range s.engines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.seedOne(ctx, e)
			if err != nil {
				s.setSeed(e, func(st *SeedState) { st.Stage, st.Err = StageFailed, errText(err) })
				e.mu.Lock()
				e.failed = "seeding failed: " + errText(err)
				e.mu.Unlock()
				if ctx.Err() == nil {
					s.event(e.idx, "seeding failed: "+errText(err), false, true)
				}
				return
			}
			r := int(rank.Add(1))
			var took time.Duration
			s.setSeed(e, func(st *SeedState) {
				st.Rank, st.Stage, st.Total = r, StageReady, time.Since(st.Started)
				took = st.Total
			})
			s.event(e.idx, fmt.Sprintf("seeded in %s (%s)", Dur(took), ordinal(r)), r == 1, false)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	sums := map[string][]string{}
	ready := 0
	for _, e := range s.engines {
		if e.seed.Stage == StageReady {
			sums[e.seed.Checksum] = append(sums[e.seed.Checksum], e.label)
			ready++
		}
	}
	if ready == 0 {
		return errors.New("seeding failed on every database")
	}
	switch len(sums) {
	case 1:
		for k := range sums {
			s.checksum = k
		}
		s.event(-1, "checksums match: every database holds the same rows ("+s.checksum+")", true, false)
	default:
		var parts []string
		for k, v := range sums {
			parts = append(parts, k+"="+strings.Join(v, "+"))
		}
		s.event(-1, "checksum mismatch: "+strings.Join(parts, " "), false, true)
	}
	return nil
}

func (s *Sim) seedOne(ctx context.Context, e *engine) error {
	now := time.Now()
	s.setSeed(e, func(st *SeedState) { st.Started, st.Stage, st.StageStart = now, StageReset, now })
	t := time.Now()
	if err := e.b.Reset(ctx); err != nil {
		return fmt.Errorf("reset: %w", err)
	}
	s.setSeed(e, func(st *SeedState) { st.Reset, st.Stage, st.StageStart = time.Since(t), StageLoad, time.Now() })
	lr, err := e.b.Load(ctx, s.cfg.Tickets, s.cfg.Seed)
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	s.setSeed(e, func(st *SeedState) {
		st.Load, st.Rows, st.Checksum, st.Stage, st.StageStart = lr.Took, lr.Rows, lr.Checksum, StageIndexes, time.Now()
	})
	t = time.Now()
	if err := e.b.SetIndexes(ctx, s.cfg.Indexes); err != nil {
		return fmt.Errorf("indexes: %w", err)
	}
	s.setSeed(e, func(st *SeedState) { st.Indexes = time.Since(t) })
	return nil
}

// ---------------------------------------------------------------- load

func (s *Sim) live() []*engine {
	var out []*engine
	for _, e := range s.engines {
		e.mu.Lock()
		ok := e.failed == ""
		e.mu.Unlock()
		if ok {
			out = append(out, e)
		}
	}
	return out
}

// manageUsers ramps the users up and keeps every engine at the target.
func (s *Sim) manageUsers(ctx context.Context) {
	start := time.Now()
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	ramping := s.cfg.Ramp > 0
	if !ramping {
		s.target.Store(int64(s.cfg.Users))
	}
	for {
		if ramping && s.manual.Load() {
			ramping = false
		}
		if ramping {
			f := float64(time.Since(start)) / float64(s.cfg.Ramp)
			if f >= 1 {
				f, ramping = 1, false
			}
			s.target.Store(max(1, int64(f*float64(s.cfg.Users))))
		}
		n := int(s.target.Load())
		s.usersMu.Lock()
		for _, e := range s.live() {
			for len(e.users) < n {
				uctx, cancel := context.WithCancel(ctx)
				id := len(e.users)
				e.users = append(e.users, cancel)
				s.wg.Add(1)
				go s.user(uctx, e, id)
			}
			for len(e.users) > n {
				e.users[len(e.users)-1]()
				e.users = e.users[:len(e.users)-1]
			}
		}
		s.usersMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// user is one virtual user. User k draws the same sequence of operations on
// every engine, so all databases get the same work.
func (s *Sim) user(ctx context.Context, e *engine, id int) {
	defer s.wg.Done()
	r := rand.New(rand.NewPCG(s.cfg.Seed, uint64(id)+1))
	for ctx.Err() == nil {
		if s.paused.Load() {
			_ = sleepCtx(ctx, 100*time.Millisecond)
			continue
		}
		op := s.mix.Load().pick(r)
		it := r.Int64N(1000)
		res, err := e.b.Execute(ctx, op, it, s.cfg.Tickets, s.cfg.Seed, s.cfg.Timeout)
		if ctx.Err() != nil {
			return
		}
		s.record(e, op, res, err)
		if s.cfg.Think > 0 {
			_ = sleepCtx(ctx, time.Duration(float64(s.cfg.Think)*(0.5+r.Float64())))
		}
	}
}

func (s *Sim) record(e *engine, op string, res ExecResult, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.perOp[op]
	if a == nil {
		a = &opAgg{}
		e.perOp[op] = a
	}
	switch {
	case err != nil:
		e.cur.errs++
		e.errs++
		a.errs++
		msg := op + ": " + errText(err)
		e.lastErr = msg
		if time.Since(e.lastErrAt) > 10*time.Second {
			e.lastErrAt = time.Now()
			s.event(e.idx, "error "+msg, false, true)
		}
	case res.TimedOut:
		e.cur.tmo++
		e.tmo++
	default:
		e.cur.ops++
		e.ops++
		e.cur.hist.Add(res.ServerNs)
		e.total.Add(res.ServerNs)
		a.hist.Add(res.ServerNs)
	}
}

// collect closes a tick every Tick and watches for a new leader.
func (s *Sim) collect(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		at := s.since()
		for _, e := range s.engines {
			e.mu.Lock()
			d := e.cur
			e.cur = tickData{}
			e.recent = append(e.recent, d.hist)
			if len(e.recent) > window {
				e.recent = e.recent[1:]
			}
			e.series = append(e.series, Point{
				At: at, Rate: float64(d.ops) / Tick.Seconds(), Errs: d.errs, TimeOut: d.tmo,
				P50: d.hist.Quantile(.5) / 1e6, P95: d.hist.Quantile(.95) / 1e6, P99: d.hist.Quantile(.99) / 1e6,
			})
			e.mu.Unlock()
		}
		s.watchLeader()
	}
}

// watchLeader logs a lead change once the new leader holds it for 2 s.
func (s *Sim) watchLeader() {
	best, bestRate := -1, 0.0
	for _, e := range s.engines {
		e.mu.Lock()
		r := avgRate(e.series, 6)
		e.mu.Unlock()
		if r > bestRate {
			best, bestRate = e.idx, r
		}
	}
	s.evMu.Lock()
	if best == s.leader || best < 0 {
		s.pending, s.pendingN = -1, 0
		s.evMu.Unlock()
		return
	}
	if best != s.pending {
		s.pending, s.pendingN = best, 0
	}
	s.pendingN++
	fire := s.pendingN >= 4
	first := s.leader < 0
	if fire {
		s.leader, s.pending, s.pendingN = best, -1, 0
	}
	s.evMu.Unlock()
	if fire {
		verb := "takes the lead"
		if first {
			verb = "leads"
		}
		s.event(best, fmt.Sprintf("%s with %s ops/s", verb, HumanInt(int64(bestRate))), true, false)
	}
}

func avgRate(ps []Point, n int) float64 {
	if len(ps) == 0 {
		return 0
	}
	n = min(n, len(ps))
	var sum float64
	for _, p := range ps[len(ps)-n:] {
		sum += p.Rate
	}
	return sum / float64(n)
}

// ---------------------------------------------------------------- rush

func (s *Sim) rushLoop(ctx context.Context) {
	every := s.cfg.RushEvery
	var timer *time.Timer
	var tc <-chan time.Time
	arm := func() {
		if every <= 0 {
			s.rushNext.Store(0)
			return
		}
		// The first rush comes after the ramp, later ones every `every`.
		d := every
		if s.rushSeq.Load() == 0 {
			d = max(s.cfg.Ramp+5*time.Second, min(every, 10*time.Second))
		}
		s.rushNext.Store(time.Now().Add(d).UnixNano())
		if timer == nil {
			timer = time.NewTimer(d)
			tc = timer.C
		} else {
			timer.Reset(d)
		}
	}
	arm()
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tc:
		case <-s.rushNow:
			if timer != nil && !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		if !s.paused.Load() {
			s.rushNext.Store(0)
			s.rush(ctx)
		}
		arm()
	}
}

// rush starts the contention test on every engine at the same moment and
// waits until all of them sold the seats.
func (s *Sim) rush(ctx context.Context) {
	n := int(s.rushSeq.Add(1))
	clients := s.cfg.RushClients
	if clients <= 0 {
		clients = min(int(s.target.Load()), 1000)
	}
	clients = max(clients, 1)
	s.event(-1, fmt.Sprintf("TICKET RUSH #%d: %d fans fight for the same %d seats", n, clients, s.cfg.RushSeats), false, false)
	var wg sync.WaitGroup
	type fin struct {
		e   *engine
		res RushResult
	}
	var mu sync.Mutex
	var done []fin
	for _, e := range s.live() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.mu.Lock()
			e.rushOn, e.rushStart, e.rushErr = true, time.Now(), ""
			e.mu.Unlock()
			res, err := e.b.Contend(ctx, clients, s.cfg.RushSeats, s.cfg.Tickets, s.cfg.Seed)
			e.mu.Lock()
			e.rushOn = false
			if err != nil {
				e.rushErr = errText(err)
			} else {
				e.rushes = append(e.rushes, res)
			}
			e.mu.Unlock()
			if err != nil {
				if ctx.Err() == nil {
					s.event(e.idx, fmt.Sprintf("rush #%d failed: %s", n, errText(err)), false, true)
				}
				return
			}
			mu.Lock()
			done = append(done, fin{e, res})
			mu.Unlock()
			mark := "✓ consistent"
			if !res.Consistent {
				mark = "✗ INCONSISTENT"
			}
			s.event(e.idx, fmt.Sprintf("rush #%d: sold %d seats in %s, %s tries, %s conflicts, %s",
				n, res.Successes, Dur(res.Took), HumanInt(res.Attempts), HumanInt(res.Conflicts), mark), false, !res.Consistent)
		}()
	}
	wg.Wait()
	if len(done) < 2 {
		return
	}
	slices.SortFunc(done, func(a, b fin) int { return cmp.Compare(a.res.Took, b.res.Took) })
	var parts []string
	for _, d := range done {
		parts = append(parts, d.e.label+" "+Dur(d.res.Took))
	}
	s.event(done[0].e.idx, fmt.Sprintf("wins rush #%d: %s", n, strings.Join(parts, " › ")), true, false)
}

// ---------------------------------------------------------------- snapshot

// OpSnap is the summary of one operation on one engine.
type OpSnap struct {
	ID     string
	Name   string
	Share  float64 // % of the mix
	Count  uint64
	Errs   int64
	MeanMs float64
	P95Ms  float64
}

// EngineSnap is everything the dashboard shows about one engine.
type EngineSnap struct {
	Idx     int
	Name    string
	Label   string
	Version string
	Failed  string
	Seed    SeedState
	Users   int

	Rate    float64 // ops/s over the last second
	AvgRate float64 // ops/s since the start
	Series  []Point

	P50, P95, P99    float64 // ms, last `window` ticks
	AllP50, AllP99   float64 // ms, whole run
	Ops, Errs, TmOut int64
	LastErr          string
	Ops2             []OpSnap

	Rushes   []RushResult
	RushOn   bool
	RushFor  time.Duration
	RushErr  string
	BestRush time.Duration
}

// Snapshot is a consistent copy of the state for drawing.
type Snapshot struct {
	Phase    Phase
	Started  bool // the load phase has begun
	Elapsed  time.Duration
	Cfg      Config
	Mix      *Mix
	Users    int
	Paused   bool
	Engines  []EngineSnap
	Events   []Event // the most recent events
	EvTotal  int     // events emitted so far
	RushSeq  int
	RushIn   time.Duration // time to the next scheduled rush, 0 = none
	Checksum string
}

// Snapshot copies the current state.
func (s *Sim) Snapshot() Snapshot {
	snap := Snapshot{
		Phase: s.Phase(), Started: s.runAt.Load() > 0, Elapsed: s.since(), Cfg: s.cfg, Mix: s.mix.Load(),
		Users: int(s.target.Load()), Paused: s.paused.Load(), RushSeq: int(s.rushSeq.Load()),
	}
	if nx := s.rushNext.Load(); nx > 0 {
		snap.RushIn = max(0, time.Until(time.Unix(0, nx)))
	}
	s.usersMu.Lock()
	users := make([]int, len(s.engines))
	for i, e := range s.engines {
		users[i] = len(e.users)
	}
	s.usersMu.Unlock()
	for i, e := range s.engines {
		e.mu.Lock()
		es := EngineSnap{
			Idx: e.idx, Name: e.name, Label: e.label, Version: e.version, Failed: e.failed, Seed: e.seed,
			Users: users[i], Series: slices.Clone(e.series[max(0, len(e.series)-maxSnapPoints):]),
			Ops: e.ops, Errs: e.errs, TmOut: e.tmo, LastErr: e.lastErr,
			Rushes: slices.Clone(e.rushes), RushOn: e.rushOn, RushErr: e.rushErr,
			AllP50: e.total.Quantile(.5) / 1e6, AllP99: e.total.Quantile(.99) / 1e6,
		}
		if e.rushOn {
			es.RushFor = time.Since(e.rushStart)
		}
		var w Hist
		for k := range e.recent {
			w.Merge(&e.recent[k])
		}
		es.P50, es.P95, es.P99 = w.Quantile(.5)/1e6, w.Quantile(.95)/1e6, w.Quantile(.99)/1e6
		for _, o := range snap.Mix.Ops {
			os := OpSnap{ID: o.ID, Name: OpName(o.ID), Share: snap.Mix.Share(o.ID)}
			if a := e.perOp[o.ID]; a != nil {
				os.Count, os.Errs, os.MeanMs, os.P95Ms = a.hist.Count(), a.errs, a.hist.Mean()/1e6, a.hist.Quantile(.95)/1e6
			}
			es.Ops2 = append(es.Ops2, os)
		}
		e.mu.Unlock()
		es.Rate = avgRate(es.Series, 2)
		if el := snap.Elapsed.Seconds(); el > 0 && snap.Phase != PhaseSeed {
			es.AvgRate = float64(es.Ops) / el
		}
		for _, r := range es.Rushes {
			if es.BestRush == 0 || r.Took < es.BestRush {
				es.BestRush = r.Took
			}
		}
		snap.Engines = append(snap.Engines, es)
	}
	s.evMu.Lock()
	snap.Events = slices.Clone(s.events)
	snap.EvTotal = s.evTotal
	snap.Checksum = s.checksum
	s.evMu.Unlock()
	return snap
}

// ---------------------------------------------------------------- helpers

func errText(err error) string {
	if st, ok := status.FromError(err); ok {
		switch st.Code() {
		case codes.Unavailable:
			return "unavailable: " + firstLine(st.Message())
		case codes.DeadlineExceeded:
			return "deadline exceeded"
		case codes.Canceled:
			return "canceled"
		}
		return firstLine(st.Message())
	}
	return firstLine(err.Error())
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func ordinal(n int) string {
	switch n {
	case 1:
		return "1st"
	case 2:
		return "2nd"
	case 3:
		return "3rd"
	}
	return fmt.Sprintf("%dth", n)
}

// HumanInt formats 1234567 as "1 234 567".
func HumanInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprint(n)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// Short formats 12345 as "12.3k".
func Short(v float64) string {
	switch {
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 10e3:
		return fmt.Sprintf("%.0fk", v/1e3)
	case v >= 1e3:
		return fmt.Sprintf("%.1fk", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

// Ms formats a latency given in milliseconds.
func Ms(ms float64) string {
	switch {
	case ms <= 0:
		return "–"
	case ms < 1:
		return fmt.Sprintf("%.2fms", ms)
	case ms < 10:
		return fmt.Sprintf("%.1fms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0fms", ms)
	}
	return fmt.Sprintf("%.2fs", ms/1000)
}

// Dur formats a duration compactly.
func Dur(d time.Duration) string { return Ms(float64(d) / 1e6) }
