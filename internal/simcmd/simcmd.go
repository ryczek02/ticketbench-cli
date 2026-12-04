// Package simcmd is the command line of the simulation binary.
package simcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/ryczek02/ticketbench-cli/internal/sim"
	"github.com/ryczek02/ticketbench-cli/internal/sim/ui"
	"github.com/ryczek02/ticketbench-contracts/pkg/version"
	"github.com/spf13/cobra"
)

type options struct {
	duration    time.Duration
	tickets     string
	seed        uint64
	noSeed      bool
	indexes     bool
	mix         string
	think       time.Duration
	ramp        time.Duration
	rushEvery   time.Duration
	rushSeats   int
	rushClients int
	stores      string
	engines     string
	fake        bool
	headless    bool
	out         string
	noSave      bool
	timeout     time.Duration
	conns       int
}

// Execute runs the command and returns the exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var o options
	cmd := &cobra.Command{
		Use:   "simulation [users]",
		Short: "Live race of PostgreSQL, MariaDB, MongoDB and Valkey under the same crowd of ticket buyers",
		Long: `simulation seeds every database with the same ticket dataset (a race of its
own), then starts [users] virtual users per database. User k performs the
same sequence of operations on every engine, so all four get identical work
at the same time. Every few seconds a ticket rush sends a crowd of fans at
the same seats to show how each engine handles contention.

The dashboard shows throughput, latency percentiles, per-operation latency,
ticket rush results and live standings. Latency is the time inside the store
around the database call (the gRPC hop is not included).

Keys: q quit, space pause, r ticket rush now, m next mix, +/- users.`,
		Example: `  simulation 200                    # 200 users per database, 1M tickets
  simulation 50 --tickets 500k --mix browse
  simulation 500 -d 2m --rush-every 30s
  simulation 100 --no-seed           # reuse the data already loaded
  simulation 100 --fake              # offline preview, no databases`,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.String(),
		RunE: func(cmd *cobra.Command, args []string) error {
			users := 100
			if len(args) == 1 {
				n, err := strconv.Atoi(args[0])
				if err != nil || n < 1 {
					return fmt.Errorf("users must be a positive number, got %q", args[0])
				}
				users = n
			}
			return run(cmd.Context(), o, users, stdout, stderr)
		},
	}
	cmd.SetArgs(args)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	f := cmd.Flags()
	f.DurationVarP(&o.duration, "duration", "d", 0, "stop after this long (0 = until q)")
	f.StringVarP(&o.tickets, "tickets", "t", "1M", "dataset size in tickets (500k, 1M, 10M)")
	f.Uint64Var(&o.seed, "seed", 42, "generator seed")
	f.BoolVar(&o.noSeed, "no-seed", false, "skip seeding and use the data already loaded (same --tickets and --seed)")
	f.BoolVar(&o.indexes, "indexes", true, "create secondary indexes after seeding")
	f.StringVarP(&o.mix, "mix", "m", "mixed", "operation mix: mixed, browse, write, analytics")
	f.DurationVar(&o.think, "think", 0, "think time between two operations of a user (0 = closed loop)")
	f.DurationVar(&o.ramp, "ramp", 5*time.Second, "ramp-up time to reach all users")
	f.DurationVar(&o.rushEvery, "rush-every", 20*time.Second, "time between ticket rushes (0 = only on r)")
	f.IntVar(&o.rushSeats, "rush-seats", 500, "seats in a ticket rush")
	f.IntVar(&o.rushClients, "rush-fans", 0, "fans in a ticket rush (0 = number of users, at most 1000)")
	f.StringVar(&o.stores, "stores", "", "store addresses, e.g. postgres=localhost:7001,valkey=db:7004 (default: the docker compose ports)")
	f.StringVarP(&o.engines, "engines", "e", "postgres,mariadb,mongo,valkey", "engines that take part")
	f.BoolVar(&o.fake, "fake", false, "synthetic engines, no databases needed (preview of the dashboard)")
	f.BoolVar(&o.headless, "headless", false, "print status lines instead of the dashboard (default when stdout is not a terminal)")
	f.StringVarP(&o.out, "out", "o", "", "results directory (default results/sim-<time>)")
	f.BoolVar(&o.noSave, "no-save", false, "do not write result files")
	f.DurationVar(&o.timeout, "timeout", 10*time.Second, "timeout of one operation")
	f.IntVar(&o.conns, "conns", 8, "gRPC connections per store")
	if err := cmd.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func parseCount(s string) (int64, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "_", ""))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "k"), strings.HasSuffix(s, "K"):
		mult, s = 1_000, s[:len(s)-1]
	case strings.HasSuffix(s, "M"), strings.HasSuffix(s, "m"):
		mult, s = 1_000_000, s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("bad number %q", s)
	}
	return int64(v * float64(mult)), nil
}

func stores(o options) ([]sim.Store, error) {
	addr := map[string]string{}
	for _, s := range sim.DefaultStores {
		addr[s.Name] = s.Addr
	}
	if o.stores != "" {
		for _, p := range strings.Split(o.stores, ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if !ok || k == "" || v == "" {
				return nil, fmt.Errorf("--stores: expected name=host:port, got %q", p)
			}
			addr[k] = v
		}
	}
	var out []sim.Store
	for _, n := range strings.Split(o.engines, ",") {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		a, ok := addr[n]
		if !ok {
			return nil, fmt.Errorf("no address for engine %q (use --stores %s=host:port)", n, n)
		}
		out = append(out, sim.Store{Name: n, Addr: a})
	}
	if len(out) == 0 {
		return nil, errors.New("no engines selected")
	}
	return out, nil
}

func run(ctx context.Context, o options, users int, stdout, stderr io.Writer) error {
	tickets, err := parseCount(o.tickets)
	if err != nil {
		return fmt.Errorf("--tickets: %w", err)
	}
	if tickets < 5000 {
		return errors.New("--tickets: at least 5k")
	}
	mix, err := sim.MixByName(o.mix)
	if err != nil {
		return err
	}
	st, err := stores(o)
	if err != nil {
		return err
	}
	cfg := sim.Config{
		Users: users, Duration: o.duration, Tickets: tickets, Seed: o.seed, NoSeed: o.noSeed, Indexes: o.indexes,
		Mix: mix, Think: o.think, Ramp: o.ramp, RushEvery: o.rushEvery, RushSeats: o.rushSeats,
		RushClients: o.rushClients, Stores: st, Fake: o.fake, Timeout: o.timeout, Conns: o.conns,
	}
	s, err := sim.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("%w\n\nstart the stack first (./ticketbench.sh up), or preview the dashboard with --fake", err)
	}
	defer s.Close()

	headless := o.headless || !term.IsTerminal(os.Stdout.Fd())
	var snap sim.Snapshot
	if headless {
		snap, err = ui.Headless(ctx, s, stdout, 2*time.Second)
	} else {
		snap, err = ui.Run(ctx, s)
	}
	if err != nil {
		return err
	}
	if !snap.Started {
		fmt.Fprintln(stderr, "stopped before the load started")
		return nil
	}
	sim.Summary(stdout, snap)
	if !o.noSave {
		dir := o.out
		if dir == "" {
			dir = filepath.Join("results", "sim-"+time.Now().Format("20060102-150405"))
		}
		if err := sim.Save(dir, snap, s.Timeline()); err != nil {
			return fmt.Errorf("save results: %w", err)
		}
		fmt.Fprintln(stdout, "results:", dir)
	}
	return nil
}
