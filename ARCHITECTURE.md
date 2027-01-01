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
| CLI: `validate`, `version` | `cmd/splitline` | Done |
| Proxy, dynamic TLS | `internal/proxy`, `internal/tlsutil` | Phase 2 |
| Load balancing, circuit breaker | `internal/balancer`, `internal/circuit` | Phase 3 |
| Traffic shadowing | `internal/shadow` | Phase 4 |
| Response diffing | `internal/diff` | Phase 5 |
| Record and replay | `internal/cassette`, `internal/replay` | Phase 6 |
| Metrics, terminal dashboard | `internal/metrics`, `internal/tui` | Phase 7 |

The other CLI commands exist but exit with an error until their phase lands.

## Configuration

[`testdata/splitline.yaml`](testdata/splitline.yaml) is a complete example.

- **Strict.** Unknown keys are errors. `Validate` reports every problem at once.
- **Always valid.** `Load` and `Store` never return an unchecked configuration.
- **Ignore rules.** `path` is a [`path.Match`](https://pkg.go.dev/path#Match) glob
  over a slash-separated JSON path, so `*` matches exactly one level. `value` is a
  regular expression. A rule that sets both matches only when both match.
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

## Dependencies

| Module | Why not the standard library |
| --- | --- |
| `spf13/cobra` | Subcommands with POSIX short and long flags |
| `gopkg.in/yaml.v3` | No YAML support in the standard library |
| `fsnotify/fsnotify` | No file-change notification in the standard library |
