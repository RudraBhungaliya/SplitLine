# SplitLine — Engineering & Repository Constitution

## Project Identity
- **Name:** SplitLine
- **Repository:** https://github.com/RudraBhungaliya/SplitLine
- **License:** MIT License (create `LICENSE` in the very first phase with `Copyright (c) 2027 Rudra Bhungaliya`)
- **Language & Runtime:** Go 1.27 (pure Go, zero CGO unless explicitly justified; standard library first)
- **What it is:** A production-grade, programmable Layer-7 reverse proxy, asynchronous traffic-shadowing gateway, structural response diffing engine, and binary cassette record/replay CLI built in Go.

## Core Problem SplitLine Solves
When engineering teams rewrite a backend service, migrate a database, or ship a canary deployment, unit tests miss real-world payload quirks. SplitLine sits in front of production, forwards live HTTP/1.1 & HTTP/2 traffic normally to the primary upstream, asynchronously tees cloned requests to a secondary/staging upstream using bounded worker pools (zero blocking on the hot path), diffs JSON/status/latency responses while stripping noisy fields, and records sanitized traffic streams to disk as compact binary cassettes for deterministic replay at 1x, 10x, or burst load rates.

## Repository Layout
```text
splitline/
├── cmd/
│   └── splitline/              # Main CLI entrypoint (up, diff, replay, validate, ca, version)
├── internal/
│   ├── config/                 # YAML config loader, JSON schema validation, fsnotify hot-reload
│   ├── proxy/                  # L7 HTTP/1.1 & HTTP/2 reverse proxy, hop-by-hop handling, streaming
│   ├── tlsutil/                # Dynamic in-memory CA, on-the-fly leaf cert generation, SNI cache
│   ├── balancer/               # EWMA latency adaptive load balancer, round-robin, active/passive health checks
│   ├── circuit/                # Lock-free/atomic circuit breaker (Closed, Open, Half-Open)
│   ├── shadow/                 # Async teeing dispatcher, bounded worker pools, backpressure drop policies, sampling %
│   ├── diff/                   # Structural JSON diff engine, status/header/latency checks, ignore-rule matcher
│   ├── cassette/               # Binary recorder/reader format (CRC32 checksums, zstd compression, PII/header sanitizer)
│   ├── replay/                 # Deterministic load generator (1x, Nx, burst, fixed RPS), rate limiter, live stats
│   ├── metrics/                # Prometheus metrics registry, OpenTelemetry trace ID propagation
│   └── tui/                    # Bubble Tea live terminal dashboard (RPS, p50/p95/p99, drift counts, drop rate)
├── pkg/
│   └── api/                    # Public Go types for programmatic embedding (Config, DiffReport, CassetteFrame)
├── testdata/                   # Sample YAML configs, golden diff fixtures, mock upstream scripts
├── benchmarks/                 # Load & allocation benchmarks (go test -bench=. -benchmem)
├── ARCHITECTURE.md
├── CLAUDE.md
├── LICENSE                     # MIT License
├── Makefile
└── README.md
```

## Non-Negotiable Technical Standards
- **Hot-path performance:** Reuse buffers with `sync.Pool` in proxy forwarding and body teeing. Avoid unnecessary allocations on the primary upstream path.
- **Isolation:** Shadow/staging latency, timeouts, or 5xx storms must NEVER block, delay, or fail the primary response. Enforce bounded channels/worker pools with explicit drop counters.
- **Concurrency safety:** Every package MUST pass `go test -race ./...` cleanly. Zero leaked goroutines (verify with `context.Context` cancellation and `goleak` or runtime profiles where appropriate).
- **Modern Go idioms:** Use Go 1.27 standard library features (`net/http`, `log/slog`, `encoding/json/v2` where helpful, `context`, `sync/atomic`, `errors.Join`). Keep external dependencies minimal and justified (`gopkg.in/yaml.v3`, `github.com/fsnotify/fsnotify`, `github.com/prometheus/client_golang`, `github.com/charmbracelet/bubbletea`, `github.com/spf13/cobra`).
- **CLI commands to support:**
  - `splitline up -c splitline.yaml` (starts proxy, shadowing, metrics, optional TUI)
  - `splitline validate -c splitline.yaml` (validates routes, rules, upstreams)
  - `splitline ca init` (generates local root CA for dynamic TLS termination)
  - `splitline replay -f capture.slc --target http://localhost:8081 --rate 10x` (replays cassette)
  - `splitline diff -a primary.json -b shadow.json --rules rules.yaml` (standalone diff check)
  - `splitline version`

## Git Workflow, Branching & Commit Rules
- Target 60 to 150 small, atomic, meaningful commits across feature branches until SplitLine is 100% functional, tested, benchmarked, and documented. Never dump the entire codebase into a few giant commits.
- **Branch per cohesive feature/phase slice:** Work on descriptive feature branches (e.g., `feat/proxy-core`, `feat/shadow-dispatcher`, `feat/diff-engine`) and merge each completed slice back into `main` via a standard merge commit Pull Request (avoid squash-only merges so individual commit history stays intact).
- **Conventional Commit format:** Every commit message must use `feat(scope):`, `fix(scope):`, `test(scope):`, `perf(scope):`, `docs:`, `chore:`, or `refactor(scope):`.
- **Co-authorship attribution:** Every commit produced collaboratively MUST include the exact trailer after a blank line at the end of the commit message:

  ```text
  feat(proxy): implement zero-copy body teeing with bounded ring buffer

  Clones request bodies up to max_body_bytes without blocking the primary
  upstream response writer.

  Co-authored-by: Claude <noreply@anthropic.com>
  ```

  (Commits made strictly by the repository owner alone may omit the trailer.)
- **Verification before every commit:** Run `go vet ./...`, `go build ./...`, and the relevant package's `go test -race`. Never commit broken builds.
- **No shortcuts:** Do not generate empty, dummy, or filler commits. Every commit must advance real functionality, tests, benchmarks, error handling, or documentation.

## Build Roadmap (Target: 85–130 Commits across 8 Phases)
- **Phase 1 — Repo Foundation & Config (8–12 commits):** Go module init, LICENSE (MIT), Makefile, ARCHITECTURE.md, Cobra CLI skeleton, YAML config structs, validation, fsnotify hot-reload with atomic pointer swap, unit tests.
- **Phase 2 — L7 Proxy Core & Dynamic TLS (15–22 commits):** HTTP/1.1 & HTTP/2 reverse proxy, connection pooling, timeout budgets, hop-by-hop header stripping, graceful shutdown, in-memory CA + SNI leaf cert cache, integration tests.
- **Phase 3 — Adaptive Load Balancing & Circuit Breaker (10–15 commits):** Round-robin + EWMA latency balancer, active/passive health checks, atomic 3-state circuit breaker, retry policy for idempotent methods, race tests.
- **Phase 4 — Async Traffic Shadowing Engine (14–20 commits):** Request cloning & `sync.Pool` body buffering, sampling rate & header-filter routing, bounded worker pool dispatcher, backpressure drop policies, shadow-only header injection, chaos/slow-staging isolation tests.
- **Phase 5 — Structural Diff & Drift Engine (14–20 commits):** Recursive JSON diffing, status/header/latency threshold comparison, ignore rules (glob paths, regex, timestamps, UUIDs), array order-insensitive mode, structured JSON/human diff formatters, golden fixture tests.
- **Phase 6 — Binary Cassette Record & Replay (14–20 commits):** Compact binary frame format (`SLCF` magic header + version + length + CRC32 + payload), zstd compression, PII/auth header sanitizer, `splitline replay` engine (1x, Nx, burst, fixed RPS), replay-against-target diff summary.
- **Phase 7 — Observability & Bubble Tea TUI (10–15 commits):** Prometheus `/metrics` endpoint, `/healthz` & `/readyz`, structured `slog` access logs, trace ID propagation, live Bubble Tea dashboard (throughput, latency percentiles, drift alerts, drop counts).
- **Phase 8 — Benchmarks, End-to-End Tests & Docs (8–12 commits):** Allocation & throughput benchmarks, full end-to-end mock prod vs. staging test suite, Dockerfile + `docker-compose.yml` demo stack, polished README.md with quickstart and architecture diagram.
