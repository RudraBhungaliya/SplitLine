# SplitLine

SplitLine is a reverse proxy that tests a new version of a service with real
traffic. Production answers every request. A copy goes to staging, and SplitLine
reports where the two answers differ. Staging can be slow, broken or down without
affecting a single client.

```text
client ──▶ SplitLine ──▶ production ──▶ client gets this answer
               │
               ├─ copy ─▶ bounded queue ─▶ staging ─▶ compare ─▶ drift report
               │
               └─ record ─▶ capture.slc ─▶ splitline replay ─▶ pass or fail in CI
```

## Try it

```sh
git clone https://github.com/RudraBhungaliya/SplitLine && cd SplitLine
docker compose up --build --detach
for i in $(seq 20); do curl -s http://localhost:8080/; echo; done
docker compose logs --follow splitline
```

Every answer has the production price of 10. Within ten seconds, the log shows
that staging calculates something else:

```text
level=WARN msg="shadow responses drifted" route=/ responses=20 most_common="[body $.price changed (20)]"
```

Edit [`demo/splitline.yaml`](demo/splitline.yaml) while it runs, for example to
add `$.price` to `ignore`, and the change applies within seconds.

## Install

With Go 1.27 or later:

```sh
go install github.com/RudraBhungaliya/SplitLine/cmd/splitline@latest
```

Or build the image with `docker build -t splitline .`

## Shadow your own service

```yaml
# splitline.yaml
listen: ":8080"
admin: 127.0.0.1:9090 # metrics and health checks, without authentication

upstreams:
  - name: production
    targets: [http://10.0.0.1:8080, http://10.0.0.2:8080]
  - name: staging
    targets: [http://10.0.1.1:8080]

routes:
  - path_prefix: /
    upstream: production
    shadow:
      upstream: staging
      sample_percent: 10

diff:
  ignore: [$.meta.request_id]
  presets: [uuid, timestamp]
```

```sh
splitline validate -c splitline.yaml
splitline up -c splitline.yaml --tui
```

**Staging receives real writes.** Give it its own database, and make sure that it
cannot charge cards or send email. `set_headers` can mark the copies.

[`testdata/splitline.yaml`](testdata/splitline.yaml) shows retries, circuit
breakers, health checks and logging. [ARCHITECTURE.md](ARCHITECTURE.md) describes
every feature and its limits.

## Record and replay

Recording is switched in the configuration, also while SplitLine runs:

```yaml
recording:
  enabled: true
  dir: captures
```

Later, send the same requests to a new build and compare the answers:

```sh
splitline replay -f captures/splitline-20270101T120000.000000-001.slc \
  --target http://localhost:8081 --rate 10x --diff --rules rules.yaml
```

`--rate` also takes a fixed rate such as `200rps`, or `burst`. The exit status is
0 if the replay passed, 1 for a regression and 2 if it could not run.

Common credentials are redacted before anything is written. Redaction only finds
what its rules name, so treat recordings as private.

## Commands

| Command | Purpose |
| --- | --- |
| `splitline up` | Run the proxy; `--tui` adds a live dashboard |
| `splitline validate` | Check a configuration file |
| `splitline replay` | Send a recording to a target |
| `splitline diff` | Compare two JSON files |
| `splitline ca init` | Create a local CA, so that `up` can serve HTTPS |
| `splitline version` | Print the version |

## Performance

From `make bench` on an Apple M5, with client, proxy and backend on the same
machine and ten requests at a time. Results vary by several microseconds.

| 2 KB JSON answer | Time per request |
| --- | --- |
| Without a proxy | 9 µs |
| Through SplitLine | 19 µs |
| Through SplitLine, with every request shadowed and compared | 25 µs |

An [end-to-end test](cmd/splitline/e2e_test.go) hangs staging completely and
checks that production answers stay correct and fast.

## Limits

- WebSockets are forwarded, but not shadowed or recorded.
- HTTP/3 and `CONNECT` are not supported.
- If staging cannot keep up, copies are dropped and counted, never waited for.
- Only JSON is compared by structure. Other bodies are compared as text.

## Development

`make check` runs formatting, vet, build and all tests with the race detector.

## License

[MIT](LICENSE)
