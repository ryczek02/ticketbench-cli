package sim

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	tbv1 "github.com/ryczek02/ticketbench-contracts/gen/ticketbench/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

// Backend is one database as the simulation sees it: the store service of
// the engine, or a synthetic stand-in (--fake).
type Backend interface {
	Info(ctx context.Context) (Info, error)
	Reset(ctx context.Context) error
	Load(ctx context.Context, tickets int64, seed uint64) (LoadResult, error)
	SetIndexes(ctx context.Context, on bool) error
	Execute(ctx context.Context, scenario string, iteration int64, tickets int64, seed uint64, timeout time.Duration) (ExecResult, error)
	Contend(ctx context.Context, clients, seats int, tickets int64, seed uint64) (RushResult, error)
	Close() error
}

// Info describes the engine behind a backend.
type Info struct {
	Engine  string
	Version string
}

// LoadResult is the outcome of seeding one database.
type LoadResult struct {
	Took     time.Duration
	Rows     int64
	Checksum string
}

// ExecResult is the outcome of one operation.
type ExecResult struct {
	ServerNs int64
	Rows     int64
	TimedOut bool
}

// RushResult is one ticket rush: many clients racing for the same seats.
type RushResult struct {
	Clients    int
	Seats      int
	Took       time.Duration
	Attempts   int64
	Successes  int64
	Conflicts  int64
	Errors     int64
	Consistent bool
	P50, P99   time.Duration
}

// grpcBackend talks to a store service (store-postgres, store-mariadb, ...).
// Several connections spread the HTTP/2 streams of many virtual users.
type grpcBackend struct {
	conns   []*grpc.ClientConn
	clients []tbv1.StoreServiceClient
	next    atomic.Uint64
}

func dialStore(addr string, conns int) (*grpcBackend, error) {
	b := &grpcBackend{}
	for range conns {
		c, err := grpc.NewClient(addr,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(16<<20)),
		)
		if err != nil {
			_ = b.Close()
			return nil, err
		}
		b.conns = append(b.conns, c)
		b.clients = append(b.clients, tbv1.NewStoreServiceClient(c))
	}
	return b, nil
}

func (b *grpcBackend) c() tbv1.StoreServiceClient {
	return b.clients[b.next.Add(1)%uint64(len(b.clients))]
}

// quiet attaches a W3C traceparent with the "not sampled" flag. Stores use a
// parent-based sampler, so they skip span recording for simulation traffic
// (thousands of operations per second would flood Jaeger), while their
// Prometheus metrics still count every operation.
func quiet(ctx context.Context) context.Context {
	var tid [16]byte
	var sid [8]byte
	_, _ = rand.Read(tid[:])
	_, _ = rand.Read(sid[:])
	return metadata.AppendToOutgoingContext(ctx, "traceparent", "00-"+hex.EncodeToString(tid[:])+"-"+hex.EncodeToString(sid[:])+"-00")
}

func (b *grpcBackend) Info(ctx context.Context) (Info, error) {
	r, err := b.c().Info(quiet(ctx), &tbv1.InfoRequest{})
	if err != nil {
		return Info{}, err
	}
	return Info{Engine: r.Engine, Version: r.ServerVersion}, nil
}

func (b *grpcBackend) Reset(ctx context.Context) error {
	_, err := b.c().Reset(quiet(ctx), &tbv1.ResetRequest{})
	return err
}

func (b *grpcBackend) Load(ctx context.Context, tickets int64, seed uint64) (LoadResult, error) {
	r, err := b.c().Load(quiet(ctx), &tbv1.LoadRequest{Dataset: &tbv1.DatasetSpec{Tickets: tickets, Seed: seed}, BatchSize: 5000, Workers: 4})
	if err != nil {
		return LoadResult{}, err
	}
	var rows int64
	for _, n := range r.Rows {
		rows += n
	}
	return LoadResult{Took: time.Duration(r.ServerNs), Rows: rows, Checksum: r.Checksum}, nil
}

func (b *grpcBackend) SetIndexes(ctx context.Context, on bool) error {
	_, err := b.c().SetIndexes(quiet(ctx), &tbv1.SetIndexesRequest{Enabled: on})
	return err
}

func (b *grpcBackend) Execute(ctx context.Context, scenario string, iteration, tickets int64, seed uint64, timeout time.Duration) (ExecResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	r, err := b.c().Execute(quiet(ctx), &tbv1.ExecuteRequest{
		Scenario: scenario, Iteration: iteration,
		Dataset:   &tbv1.DatasetSpec{Tickets: tickets, Seed: seed},
		TimeoutMs: timeout.Milliseconds(),
	})
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{ServerNs: r.ServerNs, Rows: r.Rows, TimedOut: r.TimedOut}, nil
}

func (b *grpcBackend) Contend(ctx context.Context, clients, seats int, tickets int64, seed uint64) (RushResult, error) {
	r, err := b.c().Contend(quiet(ctx), &tbv1.ContendRequest{
		Dataset: &tbv1.DatasetSpec{Tickets: tickets, Seed: seed},
		Clients: int32(clients), HotTickets: int32(seats), Rounds: 1,
	})
	if err != nil {
		return RushResult{}, err
	}
	if len(r.Rounds) == 0 {
		return RushResult{}, fmt.Errorf("contend returned no rounds")
	}
	rd := r.Rounds[0]
	return RushResult{
		Clients: clients, Seats: seats, Took: time.Duration(rd.DurationNs),
		Attempts: rd.Attempts, Successes: rd.Successes, Conflicts: rd.Conflicts, Errors: rd.Errors,
		Consistent: rd.Consistent, P50: time.Duration(rd.P50Ns), P99: time.Duration(rd.P99Ns),
	}, nil
}

func (b *grpcBackend) Close() error {
	for _, c := range b.conns {
		_ = c.Close()
	}
	return nil
}
