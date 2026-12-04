# ticketbench-cli

[![CI](https://github.com/ryczek02/ticketbench-cli/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/ryczek02/ticketbench-cli/actions/workflows/ci.yml) [![Release](https://img.shields.io/github/v/release/ryczek02/ticketbench-cli?sort=semver)](https://github.com/ryczek02/ticketbench-cli/releases) [![Go](https://img.shields.io/github/go-mod/go-version/ryczek02/ticketbench-cli)](go.mod) [![License: MIT](https://img.shields.io/github/license/ryczek02/ticketbench-cli)](LICENSE)

`tbench` is the command line client of ticketbench. It builds a benchmark
plan, sends it to `bench-runner` over gRPC, writes the streamed results to
CSV and turns them into LaTeX tables and pgfplots data. Part of
[ryczek02/ticketbench](https://github.com/ryczek02/ticketbench).

## Install

Download an archive from the releases page (`edge` follows `main`, `v*` are
versioned), or:

```
go install github.com/ryczek02/ticketbench-cli/cmd/tbench@latest
docker run --rm --network host ghcr.io/ryczek02/ticketbench-cli ping
```

## Commands

| Command | What it does |
|---|---|
| `tbench ping` | Runner version and the status, server version and strategies of every store |
| `tbench scenarios` | The 27 scenarios (24 CRUD + 3 JSON) |
| `tbench gen --tickets 1M` | Dataset layout and checksum without a database; `--csv dir` exports it |
| `tbench run --scenarios R1,R2 --reps 10` | Selected scenarios on one size, indexes off, on or both |
| `tbench contend --clients 1,10,100,1000` | Contention test for all booking strategies |
| `tbench matrix --config matrix.yaml` | The full plan: sizes x stores x scenarios x index modes, plans, contention, tracing overhead |
| `tbench plan --config matrix.yaml` | Print the steps of a matrix without running it |
| `tbench report results/<run> --out dir` | Summary CSVs, `.dat` files for pgfplots, `.tex` tables, hypothesis checks |

## simulation: live race in the terminal

`simulation` is a second binary in this module. It talks to the four store
services directly (ports 7001-7004), seeds them with the same dataset and
starts N virtual users per database, all at the same time. A dashboard
(Bubble Tea) shows each engine side by side:

- seeding race: reset, bulk load and index build per engine, checksum check;
- throughput chart on a shared scale, p50/p95/p99 latency, p99 trend, errors;
- average latency per operation, compared across engines;
- ticket rush every 20 s: N fans race for the same 500 seats (the contention
  test), with time, conflicts and a consistency check;
- standings, a throughput race chart and an event log.

```
go run ./cmd/simulation 200                 # 200 users per database, 1M tickets
simulation 50 --tickets 500k --mix browse   # read-only mix
simulation 500 -d 2m --rush-every 30s
simulation 100 --no-seed                    # reuse the loaded data
simulation 100 --fake                       # synthetic engines, no Docker
simulation 100 --headless                   # status lines instead of the dashboard
```

Keys: `q` quit, `space` pause, `r` ticket rush now, `m` next mix
(`mixed`, `browse`, `write`, `analytics`), `+`/`-` users.

User k sends the same sequence of operations to every engine. Only
repeatable scenarios are used (reads R1-R6, J1-J2 and idempotent updates U1,
U4, U5); bookings come from the ticket rush. Latency is the server-side time
around the database call. All engines share the host, so the numbers show
how they behave side by side under the same load, not their isolated peak.
At the end the standings are printed and `results/sim-<time>/` gets
`summary.json`, `timeline.csv` (one row per engine every 0.5 s) and
`operations.csv`.

Global flags: `--runner` (default `localhost:7070`, env `TBENCH_RUNNER`) and
`--trace` (sample the root span, default true).

Sizes accept suffixes: `500k`, `1M`, `10M`.

## Output

```
results/<run id>/
  meta.json          config, versions of every store, trace id of every segment
  scenarios.csv      one row per repetition: server_ms, e2e_ms, prepare_ms, rows, trace_id
  contention.csv     one row per round: throughput, conflicts, p50/p95/p99 latency, consistency
  loads.csv          reset, bulk load and index build times, row counts, checksum
  stats.csv          storage size with and without indexes
  errors.csv         failed steps
  plans/<size>/<store>/indexes-on|off/<scenario>.txt|json
```

Rows are appended as they arrive, so an interrupted run keeps what it
measured. `report` accepts several result directories, so a single segment
can be re-run and merged.

## Tracing

Every segment (one dataset size on one store) is a separate trace. The CLI
starts the root span, the runner and the store continue it, and the database
driver spans hang below the store span. The trace id is written into every
result row, so a slow repetition can be opened in Jaeger with
`http://localhost:16686/trace/<trace_id>`.

To export the CLI span as well, point it at the collector:

```
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317 OTEL_EXPORTER_OTLP_INSECURE=true tbench matrix ...
```

The tracing overhead experiment repeats a few scenarios twice on the same
data. The first pass uses a sampled root span, the second an unsampled one
that keeps the trace id but records nothing. `report` writes the difference
to `tables/overhead.tex`.

## Hypotheses

`report` checks both hypotheses from the project brief:

- H1: with more concurrent clients, the throughput advantage of Valkey and
  MongoDB over PostgreSQL and MariaDB grows. For each size and pair it
  computes the throughput ratio at every client count and the Spearman
  correlation with the client count.
- H2: differences between engines grow with the number of records. For each
  scenario and index mode it compares the slowest to fastest ratio at the
  smallest and at the largest size.

## Development

```
go test ./...                     # unit tests, no Docker
goreleaser release --snapshot     # local cross-builds into dist/
```

CI runs golangci-lint, tests with the race detector and Go benchmarks. It
builds archives for linux, darwin and windows (amd64, arm64) with GoReleaser:
pushes to `main` refresh the `edge` prerelease, `v*` tags publish a release.
It also pushes a multi-arch image `ghcr.io/ryczek02/ticketbench-cli`.

## Authors

Łukasz Ryczko, Łukasz Pacholec. MIT license.
