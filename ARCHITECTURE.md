# Architecture

SplitLine sits in front of a production service. It forwards each request to the
primary upstream, copies a sample to a shadow upstream, and compares the two
responses. Shadow work must never delay or fail the primary response.

```text
client ──▶ proxy ──▶ balancer / circuit ──▶ primary upstream
             │
             └─ sampled copy ─▶ bounded queue ─▶ workers ──▶ shadow upstream
                                 (full: drop               │
                                  and count)               ▼
                                                  diff ─▶ metrics / TUI
                                                  cassette ─▶ replay
```

## Status

| Part | Package | State |
| --- | --- | --- |
| Configuration and hot reload | `internal/config` | Done |
| CLI: `up`, `validate`, `diff`, `replay`, `ca init`, `version` | `cmd/splitline` | Done |
| Proxy, dynamic TLS | `internal/proxy`, `internal/tlsutil` | Done |
| Load balancing, circuit breaker | `internal/balancer`, `internal/circuit` | Done |
| Traffic shadowing | `internal/shadow` | Done |
| Response diffing | `internal/diff` | Done |
| Recording | `internal/cassette` | Done |
| Replay | `internal/replay` | Done |
| Metrics and health endpoints | `internal/metrics` | Done |
| Access log, request IDs | `internal/proxy` | Done |
| Terminal dashboard | `internal/tui` | Done |

## Configuration

[`testdata/splitline.yaml`](testdata/splitline.yaml) is a complete example.

- **Strict.** Unknown keys are errors. `Validate` reports every problem at once.
- **Always valid.** `Load` and `Store` never return an unchecked configuration.
- **Diff rules.** The `diff` block and the files for `splitline diff --rules` have
  the same format. Any path that a diff reports can be pasted into `ignore`.
- **No self-shadowing.** A route's shadow upstream must differ from its primary,
  otherwise sampled writes would run twice in production.

### Hot reload

`Store` keeps the live `*Config` in an `atomic.Pointer`. A request calls
`Current()` once and uses that version until it finishes. A loaded `Config` is
never modified, so readers need no lock.

`Store.Watch` watches the parent directory, not the file, because editors and
Kubernetes replace the file rather than write to it. After an event it waits
100 ms for the save to finish, then reloads if the content changed. If the new
file is broken, it logs the error and keeps the previous configuration.

It also checks the content every 2 seconds, because fsnotify can miss changes on
macOS. Events make a reload prompt; the check guarantees it.

Routes, upstreams and diff rules apply from the next request. `listen`, `admin`,
`tls`, `timeouts`, `shadowing` and `logging.format` are read once at startup; changing them logs a warning.

## Proxy

`internal/proxy` wraps the standard library's `httputil.ReverseProxy`, which
strips hop-by-hop headers and relays streams, trailers and WebSocket upgrades.

- **Routing.** A route with a matching `host` beats any-host routes, then the
  longest `path_prefix` wins. Prefixes match whole segments: `/api` covers
  `/api/users`, not `/apiary`.
- **Transparency.** The client's `Host`, path escaping, query and body encoding
  reach the upstream unchanged.
- **Forwarding headers.** Client-sent `X-Forwarded-*` and `Forwarded` headers are
  replaced, because anyone can forge them. Behind another load balancer,
  upstreams therefore see that balancer's address as the client.
- **Protocols.** Clients may use HTTP/1.1 or HTTP/2, with or without TLS.
  Upstreams use HTTP/1.1, or HTTP/2 when an `https` target negotiates it.
- **Errors.** Timeouts return 504, other upstream failures 502, and 503 means
  that no target is available. If a response
  fails midway, the connection is broken so the client can tell.
- **Shutdown.** SIGINT or SIGTERM closes the listener and lets running requests
  finish for `timeouts.shutdown`. A second signal stops immediately.

| Timeout | Default | Bounds |
| --- | --- | --- |
| `timeouts.read_header` | 10s | Client sending its request headers |
| `timeouts.connect` | 5s | Connecting to an upstream; separately, its TLS handshake |
| `timeouts.response_header` | 30s | Upstream starting to respond |
| `timeouts.idle` | 90s | Unused keep-alive connections |
| `timeouts.shutdown` | 15s | Draining after a stop signal |
| `routes[].timeout` | none | The whole exchange; leave unset for streams and WebSockets |

## Load balancing

Each upstream has its own `balancer.Balancer`. Everything except plain
round-robin is opt-in per upstream.

- **`balance: round_robin`** (default) gives targets turns. **`balance: ewma`**
  picks the shortest expected wait: a moving average of time to response headers,
  multiplied by the requests already waiting. The average fades over about 10
  seconds, so a slow target is tried again. Failures count as at least one second,
  otherwise a target that fails instantly would look fastest.
- **`circuit_breaker`** watches real traffic. After `failures` in a row, the target
  is skipped for `cooldown`, then gets one trial request. It uses only atomics, and
  a trial that never finishes delays the next one but cannot block it.
- **`health_check`** polls `path` on each target. Two failures in a row remove a
  target; one 2xx answer returns it.
- **`retries`** is how many other targets to try. Only GET, HEAD, OPTIONS, TRACE,
  PUT and DELETE requests without a body are retried, because repeating others
  could apply a change twice.

A failure is a connection error, a timeout, or a 502, 503 or 504 response. A 500
is not, because it may be the fault of one request. A client that disconnects
does not count against the target.

If every target is skipped, clients get 503. With a single target, an open circuit
therefore rejects all its traffic until the cooldown ends.

A reload keeps the latencies, circuits and health of upstreams whose own settings
did not change.

## Shadowing

A route with a `shadow` block copies a sample of its requests to a second
upstream. Clients only ever get the primary's response.

1. `Pool.Tee` decides whether to copy the request. If so, the body is recorded
   into a pooled buffer while it streams to the primary.
2. When the primary response ends, `Copy.Submit` queues the copy. It never waits:
   if the queue is full, a copy is dropped.
3. A fixed set of workers sends the copies through the same forwarding code as
   production traffic, including the shadow upstream's balancing and circuit
   breaker.
4. The worker compares both responses under the `diff` rules. Differences are
   collected and logged every 10 seconds, with paths but without values, which
   may be private.

| `routes[].shadow` | Default | Meaning |
| --- | --- | --- |
| `upstream` | required | Where copies go |
| `sample_percent` | required | Share of matching requests to copy, up to 100 |
| `match_headers` | none | Copy only requests that have all these header values |
| `set_headers` | none | Headers set on the copy only |
| `max_body_bytes` | 1 MiB | Skip requests with a larger body; compare larger responses without their body |

| `shadowing` (all routes) | Default | Meaning |
| --- | --- | --- |
| `workers` | 64 | Copies sent at the same time |
| `queue` | 1024 | Copies waiting for a worker |
| `drop` | `newest` | Drop the `newest` or `oldest` copy when the queue is full |
| `max_memory_bytes` | 64 MiB | Request and response bodies held by all copies |
| `timeout` | 10s | For one copy, including its response |

Before shadowing production traffic, note that:

- **Writes are copied too.** The shadow service must not share a database with
  production or contact real customers. `set_headers` lets it recognize copies.
- **Credentials are copied too.** Cookies and `Authorization` headers reach the
  shadow upstream, so it needs the same protection as production.
- **Order is not guaranteed.** Workers send copies in parallel.
- **Some requests are never copied:** WebSocket upgrades, and requests whose body
  the primary did not read to the end.
- **Queued copies are discarded at shutdown.**

Shadow errors are counted, not logged one by one, so a staging outage cannot
flood the log. `up` logs the totals when it exits.

## Diffing

`internal/diff` compares status, headers, body and latency. It compares JSON by
structure and everything else byte by byte. `splitline diff` uses the same engine
on two files.

| Rule | Effect |
| --- | --- |
| `ignore` | Skip a path and everything below it. `*` matches one key or index, `**` any depth |
| `mask` | Blank out text that matches a regular expression |
| `presets` | Ready-made masks: `uuid`, and `timestamp` for ISO 8601 with a time |
| `unordered` | Arrays whose order does not matter |
| `ignore_headers` | More headers to skip, besides hop-by-hop ones, `Date`, `Age` and `Content-Length` |
| `latency` | `max_delta_ms` and `max_ratio`; exceeding either is a difference |

Live latency is measured up to the response headers. Gzip bodies are
decompressed first; other encodings are compared without their body.

## Recording

With `recording.enabled: true`, a background goroutine writes requests and
responses to `.slc` files. The format is described in
[`internal/cassette/format.go`](internal/cassette/format.go). Recording can be
switched by a reload, and a full or slow disk never affects traffic.

| `recording` | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Record while true |
| `dir` | `captures` | Created if missing; files are readable only by their owner |
| `sample_percent` | 100 | Share of requests to record |
| `compress` | `true` | Use zstd |
| `max_body_bytes` | 1 MiB | Skip larger requests; leave out larger response bodies |
| `max_memory_bytes` | 64 MiB | Bodies waiting to be written |
| `max_file_bytes` | 100 MiB | Start a new file when this is reached |
| `max_files` | 10 | Stop recording when the last file is full; nothing is deleted |
| `redact.headers` | common credentials | Replace these header values |
| `redact.strip_headers` | none | Remove these headers |
| `redact.query` | common credentials | Replace these URL parameters |
| `redact.fields` | `password`, `secret` and tokens | Replace these paths in JSON and form bodies |

Setting a `redact` list replaces its defaults. Redaction only finds what the
rules name. It does not look inside HTML, XML or plain text, so treat recordings
as private. A body that the rules cannot check, such as malformed JSON or a
multipart upload, is left out.

## Replay

```sh
splitline replay -f capture.slc --target http://localhost:8081 --rate 10x --diff
```

- **`--rate`** is a speed (`1x`, `10x`), a fixed rate (`200rps`) or `burst`.
  `--concurrency` bounds the requests in flight. If the target cannot keep up,
  the report says how far the replay fell behind.
- **`--diff`** compares responses with the recorded ones, with the same rules as
  `splitline diff`. Redacted values match anything.
- **`--header`** supplies credentials, because recordings do not contain them.
- **Exit status:** 0 passed, 1 regression, 2 could not run. Failed requests and new
  5xx statuses are regressions; with `--diff`, so is any difference.

A replay repeats writes too, so the target must be a system where that is safe.

## Metrics and health

`admin: 127.0.0.1:9090` serves these endpoints. They have no authentication, so
keep them off public addresses.

- **`/metrics`** uses the Prometheus format. Names start with `splitline_`.
- **`/healthz`** returns 200 while the process runs.
- **`/readyz`** returns 503 from the stop signal until the last request is done.
  Broken upstreams do not affect it, because one failing backend would otherwise
  take every SplitLine instance out of rotation.

The proxy counts with atomics, and `internal/metrics` reads them when Prometheus
asks.

## Logging and tracing

`logging.format` is `text` or `json`, and logs go to standard error. With
`logging.access: true`, each request gets a line with its status, size and
duration. `sample_percent` thins these out, but server errors are always logged.

The query string is never logged, because it may hold secrets. `headers` selects
request headers to include; credentials such as `Authorization` and `Cookie` are
redacted. Setting `redact_headers` replaces that list.

Every request has an `X-Request-ID`, created unless the client sent one. The
primary, the shadow copy and the logs share it. A W3C `traceparent` is passed on
to both, but never created: its sampling flag would switch tracing off, or force
it, in every service behind SplitLine.

## Dashboard

`splitline up --tui` shows request rates, latency percentiles, circuits, the
shadow queue, drops and the latest drifts. Rates and percentiles cover the last
10 seconds. Percentiles come from histogram buckets and are at most 19% too high.

`q` or Ctrl+C closes the dashboard and stops the proxy gracefully. The screen
shows only the last log lines; add `2> splitline.log` to keep all of them. If the
dashboard itself fails, the proxy keeps running.

## TLS

`splitline ca init` creates a root CA. With these settings, `up` serves HTTPS:

```yaml
tls:
  ca_cert: ca.pem # relative to the working directory
  ca_key: ca.key
```

`tlsutil.Issuer` signs a seven-day certificate for each SNI host name on first
use and renews it a day before expiry. Certificates and their keys stay in
memory. At most 1,024 are cached, because clients choose the names. Only clients
that trust `ca.pem` accept them, so this suits internal traffic and testing, not
public visitors.

## Dependencies

| Module | Why not the standard library |
| --- | --- |
| `spf13/cobra` | Subcommands with POSIX short and long flags |
| `gopkg.in/yaml.v3` | No YAML support in the standard library |
| `fsnotify/fsnotify` | No file-change notification in the standard library |
| `klauspost/compress` | No public zstd package in the standard library |
| `prometheus/client_golang` | The Prometheus exposition format |
| `charm.land/bubbletea`, `charm.land/lipgloss` | Terminal dashboard; version 2, as version 1 queries the terminal in every command |
