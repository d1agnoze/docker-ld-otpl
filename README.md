# docker-ld-otpl

A Docker logging driver that ships container logs to any OpenTelemetry (OTLP) endpoint, such as the
OpenTelemetry Collector, Grafana Loki or Alloy, or GreptimeDB.

- **Never blocks the container.** The FIFO is always drained into a bounded in-memory queue. When
  the endpoint is slow or down, records are retried, then dropped and counted.
- **OTLP over HTTP/protobuf or gRPC**, gzip, custom headers and TLS. Requests are built with the
  OpenTelemetry Collector's `pdata`.
- **Understands the line.** It detects JSON and logfmt per line and takes the body from `msg`, the
  level from `level` (or a keyword in plain text, as Loki does) and the time from `ts`. It flattens
  the remaining fields into attributes.
- **Resource attributes from the line.** For example, `service.name` in a JSON log becomes the
  record's resource, next to `container.*`, `host.name` and the labels you pick.
- **Multiline** stack traces (Java, Python, Go or a regex), and Docker's 16KB partial lines joined
  back.
- **Self-telemetry.** Prometheus `/metrics`, `/healthz` and optional pprof.

Design notes (Vietnamese): [docs/design.md](docs/design.md).

## Install

Requires Docker Engine ≥ 20.10, Linux amd64.

```sh
docker plugin install vdac/docker-ld-otpl:latest --alias otlp --grant-all-permissions
```

`docker logs` keeps working through Docker's dual logging cache. Podman does not support Docker
logging plugins.

## Use

The plugin runs in the host's network namespace, so `otlp-endpoint` must be reachable from the
host. Publish the backend's port and use `127.0.0.1`, or use a hostname the host can resolve.
Compose service names do not resolve from the plugin.

```sh
docker run --log-driver otlp \
  --log-opt otlp-endpoint=http://127.0.0.1:4318 \
  --log-opt otlp-resource-keys=service.name \
  my-app
```

```yaml
# compose.yaml
x-logging: &otlp
  driver: otlp
  options:
    otlp-endpoint: http://127.0.0.1:4318         # OTel Collector, OTLP/HTTP
    otlp-multiline: auto
    otlp-resource-keys: service.name,service.version
    labels: com.docker.compose.project

services:
  api:
    image: my-api
    logging: *otlp
```

Other backends:

```yaml
# OTel Collector over gRPC
otlp-endpoint: http://127.0.0.1:4317
otlp-protocol: grpc

# Grafana Loki 3.x (native OTLP)
otlp-endpoint: http://127.0.0.1:3100/otlp/v1/logs
otlp-headers: X-Scope-OrgID=tenant1

# GreptimeDB
otlp-endpoint: http://127.0.0.1:4000/v1/otlp/v1/logs
otlp-headers: X-Greptime-DB-Name=public,X-Greptime-Log-Table-Name=app_logs
```

Options live on the container, in `--log-opt` or `logging.options`. They are visible in
`docker inspect`, so keep long-lived secrets out of `otlp-headers` where that matters. An unknown
`otlp-*` option or a bad value stops the container from starting, with the reason. An unreachable
endpoint does not.

## Options

| Option | Default | |
|---|---|---|
| `otlp-endpoint` | **required** | HTTP: full URL; `/v1/logs` is added when it has no path. gRPC: `host:port`, `http://host:port` (plaintext) or `https://host:port` |
| `otlp-protocol` | `http/protobuf` | or `grpc` |
| `otlp-compression` | `gzip` | or `none` |
| `otlp-headers` | | `k1=v1,k2=v2`, values percent-decoded |
| `otlp-insecure` | `false` | gRPC endpoint without scheme: plaintext |
| `otlp-tls-ca`, `otlp-tls-cert`, `otlp-tls-key` | | host paths, under `/etc` (mounted read-only into the plugin) |
| `otlp-tls-skip-verify` | `false` | |
| `otlp-timeout` | `10s` | per request |
| `otlp-format` | `auto` | `json`, `logfmt`, `raw` |
| `otlp-body` | `message` | `raw` keeps the whole line as body |
| `otlp-message-keys` | `msg,message` | |
| `otlp-level-detection` | `true` | |
| `otlp-level-keys` | `level,lvl,severity,loglevel,log.level` | case-insensitive; pino numbers (30, 50...) work |
| `otlp-time-keys` | `ts,time,timestamp,@timestamp` | RFC 3339, `2006-01-02 15:04:05[.frac]`, epoch s/ms/µs/ns |
| `otlp-resource-keys` | | fields moved to the resource; `svc:service.name` renames |
| `otlp-max-line-size` | `1MiB` | longer lines are cut and get `log.truncated=true` |
| `otlp-multiline` | off | `go`, `java`, `python`, `auto` |
| `otlp-multiline-start` | | regex: a matching line starts a record |
| `otlp-multiline-timeout` | `1s` | |
| `otlp-multiline-max-lines` | `500` | |
| `otlp-queue-size` | `32MiB` | per container; when full, new records are dropped |
| `otlp-batch-size` | `1000` | records |
| `otlp-batch-max-bytes` | `1MiB` | uncompressed |
| `otlp-batch-timeout` | `1s` | |
| `otlp-max-inflight` | `2` | concurrent requests per container |
| `otlp-retry-max-elapsed` | `5m` | |
| `otlp-shutdown-timeout` | `5s` | flush time when the container stops |
| `labels`, `labels-regex`, `env`, `env-regex` | | standard Docker options: become `container.label.<k>` / `container.env.<k>` resource attributes |

## What a record looks like

`{"ts":"2026-12-17T10:00:00Z","level":"error","msg":"db timeout","user_id":42,"service.name":"api"}`
with `otlp-resource-keys=service.name` becomes:

- **Resource:** `service.name=api`, `container.id`, `container.name`, `container.image.name`,
  `container.image.tags`, `container.runtime.name=docker`, `host.name` and the labels or env you
  picked. Without a `service.name` in the line, it falls back to the
  `com.docker.compose.service` label, then the container name.
- **Body:** `db timeout`.
- **Severity:** `ERROR` (17), with text `error`.
- **Timestamp:** `2026-12-17T10:00:00Z`. The observed timestamp is when Docker read the line.
- **Attributes:** `user_id=42` and `log.iostream=stdout`.

Lines with no level field are scanned for a level keyword (whole words, first 1KB). A line with no
level at all stays UNSPECIFIED: stderr does not imply an error.

## Self-telemetry

The plugin serves `METRICS_ADDR` (default `127.0.0.1:9464`) on the host:

- `/metrics`: series named `docker_otlp_*`. They cover lines and bytes received, records exported
  and dropped (by reason), requests, retries, queue size, batch size, export latency and active
  containers.
- `/healthz`.
- `/debug/pprof/`, when `PPROF=true`.

```sh
docker plugin disable otlp
docker plugin set otlp METRICS_ADDR=0.0.0.0:9464 PPROF=true
docker plugin enable otlp
```

These two variables are the only plugin-wide settings.

## Develop

```sh
make test     # unit + integration tests (race detector)
make bench    # parser and whole-plugin benchmarks
make enable   # build the rootfs, create and enable vdac/docker-ld-otpl:dev locally
make e2e      # E2E test and benchmark against the local Docker daemon
```
