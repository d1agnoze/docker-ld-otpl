#!/usr/bin/env bash
# E2E test and benchmark of the plugin against a real Docker daemon.
#
# It builds the plugin as docker-ld-otpl-e2e:latest, starts an OTLP sink (and an OTel Collector),
# runs log generators with the plugin as their log driver, checks what arrived and measures
# throughput, latency and the cost on the container. It only removes what it created
# (containers named dlo-e2e-*, the e2e plugin).
#
# Env: BENCH_LINES (200000), MIXED_ROUNDS (200), E2E_COLLECTOR (1), RESULTS (build/e2e-results.md)
set -euo pipefail
cd "$(dirname "$0")/../.."

PLUGIN=docker-ld-otpl-e2e:latest
TOOLS=docker-ld-otpl-e2e-tools:latest
P=dlo-e2e
SINK_HTTP=127.0.0.1:${SINK_HTTP_PORT:-14318}
SINK_GRPC=127.0.0.1:${SINK_GRPC_PORT:-14317}
COL_HTTP=127.0.0.1:${COLLECTOR_HTTP_PORT:-24318}
COL_GRPC=127.0.0.1:${COLLECTOR_GRPC_PORT:-24317}
METRICS=127.0.0.1:${METRICS_PORT:-19464} # not 9464: an installed plugin may hold it
BENCH_LINES=${BENCH_LINES:-200000}
MIXED_ROUNDS=${MIXED_ROUNDS:-200}
E2E_COLLECTOR=${E2E_COLLECTOR:-1}
COLLECTOR_IMAGE=${COLLECTOR_IMAGE:-otel/opentelemetry-collector-contrib:latest}
RESULTS=${RESULTS:-build/e2e-results.md}

FAILED=0
log() { printf '\n== %s\n' "$*" >&2; }
pass() { printf '  PASS %s\n' "$*" >&2; }
fail() { printf '  FAIL %s\n' "$*" >&2; FAILED=1; }
now_ns() { date +%s%N; }

cleanup() {
  local ids
  ids=$(docker ps -aq --filter "name=^${P}-" 2>/dev/null || true)
  [ -n "$ids" ] && docker rm -f $ids >/dev/null 2>&1 || true
  docker plugin disable -f "$PLUGIN" >/dev/null 2>&1 || true
  docker plugin rm -f "$PLUGIN" >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup

stats() { curl -sf "http://$SINK_HTTP/stats"; }
reset_sink() { curl -sf -X POST "http://$SINK_HTTP/reset" >/dev/null; }
metric() { # name filter -> sum of matching series, or "n/a"
  curl -sf "http://$METRICS/metrics" 2>/dev/null | awk -v n="$1" -v f="${2:-}" \
    '$1 ~ "^"n && index($1, f) { s += $2; found = 1 } END { if (found) printf "%.0f", s; else print "n/a" }' || echo n/a
}
metric_float() {
  curl -sf "http://$METRICS/metrics" 2>/dev/null | awk -v n="$1" '$1 == n { print $2; found = 1 } END { if (!found) print "n/a" }' || echo n/a
}

# wait_records N SECONDS: wait until the sink holds at least N records
wait_records() {
  local deadline=$(( $(date +%s) + $2 ))
  while [ "$(stats | jq .records)" -lt "$1" ]; do
    if [ "$(date +%s)" -ge "$deadline" ]; then return 1; fi
    sleep 0.2
  done
}

# run_logged NAME DRIVER_OPTS... -- LOADGEN_ARGS...: run loadgen detached, wait for it to exit
run_logged() {
  local name=$1; shift
  local opts=()
  while [ "$1" != "--" ]; do opts+=("$1"); shift; done
  shift
  docker run -d --name "$P-$name" "${opts[@]}" "$TOOLS" loadgen "$@" >/dev/null
  docker wait "$P-$name" >/dev/null
}

# iso_ns TIME: Docker's RFC 3339 time (nanosecond precision) to Unix nanoseconds
iso_ns() {
  python3 -c 'import sys, datetime as d
s = sys.argv[1].rstrip("Z")
head, _, frac = s.partition(".")
t = d.datetime.fromisoformat(head).replace(tzinfo=d.timezone.utc)
print(int(t.timestamp()) * 10**9 + int((frac or "0").ljust(9, "0")[:9]))' "$1"
}
started_ns() { iso_ns "$(docker inspect -f '{{.State.StartedAt}}' "$P-$1")"; }
finished_ns() { iso_ns "$(docker inspect -f '{{.State.FinishedAt}}' "$P-$1")"; }
# container_secs NAME: how long the container ran
container_secs() { python3 -c "print('%.3f' % (($(finished_ns "$1") - $(started_ns "$1")) / 1e9))"; }

mkdir -p "$(dirname "$RESULTS")"
{
  echo "# E2E results"
  echo
  echo "- date: $(date -Iseconds)"
  echo "- docker: $(docker version --format '{{.Server.Version}}') on $(docker info --format '{{.OperatingSystem}}')"
  echo "- cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | xargs) ($(nproc) threads)"
  echo
} >"$RESULTS"

log "build the tools image and the plugin"
docker build -q -t "$TOOLS" -f test/e2e/Dockerfile . >/dev/null
make -s plugin PLUGIN="${PLUGIN%:*}" TAG="${PLUGIN##*:}" >/dev/null
docker plugin set "$PLUGIN" METRICS_ADDR="$METRICS"
docker plugin enable "$PLUGIN" >/dev/null
pass "plugin $PLUGIN enabled"

log "start the OTLP sink"
docker run -d --name "$P-sink" -p "$SINK_HTTP:4318" -p "$SINK_GRPC:4317" "$TOOLS" sink >/dev/null
for _ in $(seq 50); do stats >/dev/null 2>&1 && break; sleep 0.2; done
stats >/dev/null || { fail "sink not reachable"; exit 1; }

if curl -sf "http://$METRICS/healthz" >/dev/null; then
  pass "plugin /healthz on $METRICS"
else
  echo "  (plugin metrics not reachable from this host: Docker Desktop runs plugins in a VM)" >&2
fi

DRV=(--log-driver "$PLUGIN" --log-opt "otlp-endpoint=http://$SINK_HTTP")

# ---------------------------------------------------------------- correctness
check_mixed() { # label rounds
  local expected=$(( $2 * 8 ))
  if ! wait_records "$expected" 30; then
    fail "$1: only $(stats | jq .records) of $expected records arrived"
    return
  fi
  sleep 1.5 # anything extra would show up now
  stats | python3 -c '
import json, sys
label, rounds = sys.argv[1], int(sys.argv[2])
s = json.load(sys.stdin)
want = {"records": 8 * rounds, "multiline": 3 * rounds, "with_time": 2 * rounds, "max_body_len": 50000}
sev = {"Info": 1, "Warn": 1, "Error": 2, "Unspecified": 2, "Fatal": 1, "Debug": 1}
got_sev, services = s["severity"], s["services"]
errs = [f"{k}={s[k]} want {v}" for k, v in want.items() if s[k] != v]
errs += [f"severity {k}={got_sev.get(k, 0)} want {v * rounds}" for k, v in sev.items() if got_sev.get(k, 0) != v * rounds]
if services.get("api") != rounds or services.get("mixed-svc") != 7 * rounds:
    errs.append(f"services={services}")
for k in ["container.id", "container.name", "container.image.name", "host.name", "service.name",
          "container.label.com.docker.compose.service"]:
    if k not in s["resource_attrs"]:
        errs.append(f"resource attribute {k} missing")
print("\n".join(errs))
sys.exit(1 if errs else 0)
' "$1" "$2" >&2 && pass "$1: $expected records, levels, multiline, 50KB line, resources" || fail "$1"
}

log "correctness over OTLP/HTTP ($MIXED_ROUNDS mixed rounds)"
reset_sink
run_logged mixed-http "${DRV[@]}" --log-opt otlp-multiline=auto --log-opt otlp-resource-keys=service.name \
  --label com.docker.compose.service=mixed-svc --log-opt labels=com.docker.compose.service -- -mode mixed -count "$MIXED_ROUNDS"
check_mixed "http" "$MIXED_ROUNDS"

log "correctness over OTLP/gRPC (50 mixed rounds)"
reset_sink
run_logged mixed-grpc --log-driver "$PLUGIN" --log-opt "otlp-endpoint=http://$SINK_GRPC" --log-opt otlp-protocol=grpc \
  --log-opt otlp-multiline=auto --log-opt otlp-resource-keys=service.name \
  --label com.docker.compose.service=mixed-svc --log-opt labels=com.docker.compose.service -- -mode mixed -count 50
check_mixed "grpc" 50

log "a bad option stops the container from starting"
if docker run --rm --name "$P-badopt" --log-driver "$PLUGIN" --log-opt otlp-endpoint=http://x --log-opt otlp-typo=1 \
  "$TOOLS" loadgen -count 1 >/dev/null 2>"build/e2e-badopt.err"; then
  fail "container started with otlp-typo"
else
  grep -q "unknown option" build/e2e-badopt.err && pass "rejected: $(grep -o 'otlp-typo[^\"]*' build/e2e-badopt.err | head -1)" || fail "unexpected error: $(cat build/e2e-badopt.err)"
fi

# ---------------------------------------------------------------- throughput
{
  echo "## Throughput ($BENCH_LINES lines per run, one container)"
  echo
  echo "| run | container ran | delivered | end-to-end | plugin CPU | plugin RSS |"
  echo "|---|---|---|---|---|---|"
} >>"$RESULTS"

bench() { # name mode extra-log-opts...
  local name=$1 mode=$2; shift 2
  reset_sink
  local cpu0
  cpu0=$(metric_float process_cpu_seconds_total)
  run_logged "bench-$name" "${DRV[@]}" "$@" -- -mode "$mode" -count "$BENCH_LINES"
  if ! wait_records "$BENCH_LINES" 120; then
    fail "bench $name: only $(stats | jq .records) of $BENCH_LINES arrived"
    return
  fi
  local ran start last secs rate cpu1 cpu rss
  ran=$(container_secs "bench-$name")
  start=$(started_ns "bench-$name")
  last=$(stats | jq .last_unix_nano)
  secs=$(python3 -c "print('%.3f' % (($last - $start) / 1e9))")
  rate=$(python3 -c "print('%d' % ($BENCH_LINES / max($secs, 1e-9)))")
  cpu1=$(metric_float process_cpu_seconds_total)
  if [ "$cpu0" != n/a ] && [ "$cpu1" != n/a ]; then cpu=$(python3 -c "print('%.2fs' % ($cpu1 - $cpu0))"); else cpu=n/a; fi
  rss=$(metric_float process_resident_memory_bytes)
  [ "$rss" != n/a ] && rss=$(python3 -c "print('%.0f MiB' % ($rss / 2**20))")
  echo "| $name | ${ran}s | $BENCH_LINES | ${secs}s (**${rate} lines/s**) | $cpu | $rss |" >>"$RESULTS"
  pass "bench $name: $rate lines/s end to end, container ran ${ran}s"
}

log "throughput"
bench json json
bench logfmt logfmt
bench raw-multiline raw --log-opt otlp-multiline=auto
bench json-grpc json --log-opt "otlp-endpoint=http://$SINK_GRPC" --log-opt otlp-protocol=grpc

log "baseline: the same container with Docker's json-file driver"
run_logged bench-jsonfile --log-driver json-file -- -mode json -count "$BENCH_LINES"
base=$(container_secs bench-jsonfile)
echo "| json-file driver (baseline) | ${base}s | - | - | - | - |" >>"$RESULTS"
pass "json-file baseline: container ran ${base}s"

# ---------------------------------------------------------------- non-blocking
log "endpoint down: the container must not block"
drop0=$(metric docker_otlp_records_dropped_total 'reason="queue_full"')
run_logged down --log-driver "$PLUGIN" --log-opt otlp-endpoint=http://127.0.0.1:1 --log-opt otlp-queue-size=8MiB \
  --log-opt otlp-shutdown-timeout=1s -- -mode json -count "$BENCH_LINES"
down=$(container_secs down)
drop1=$(metric docker_otlp_records_dropped_total 'reason="queue_full"')
{
  echo
  echo "## Endpoint down"
  echo
  echo "Same $BENCH_LINES JSON lines, endpoint refusing connections, 8MiB queue: container ran ${down}s"
  echo "(json-file baseline ${base}s). Records dropped for a full queue: $drop0 -> $drop1."
} >>"$RESULTS"
if python3 -c "import sys; sys.exit(0 if $down < max(3 * $base, $base + 5) else 1)"; then
  pass "container ran ${down}s with the endpoint down (baseline ${base}s)"
else
  fail "container slowed down to ${down}s with the endpoint down (baseline ${base}s)"
fi

# ---------------------------------------------------------------- latency
log "latency at a production-like rate (20 lines/s for 10s)"
reset_sink
run_logged latency "${DRV[@]}" -- -mode json -count 200 -rate 20
wait_records 200 30 || fail "latency: not all records arrived"
lat_avg=$(stats | jq .latency_ms_avg)
lat_max=$(stats | jq .latency_ms_max)
{
  echo
  echo "## Latency"
  echo
  echo "20 lines/s, default batch timeout (1s): line written -> received by the endpoint:"
  echo "avg ${lat_avg} ms, max ${lat_max} ms."
} >>"$RESULTS"
if python3 -c "import sys; sys.exit(0 if $lat_max < 2500 else 1)"; then
  pass "latency avg ${lat_avg}ms max ${lat_max}ms"
else
  fail "latency max ${lat_max}ms over 2.5s"
fi

# ---------------------------------------------------------------- collector
if [ "$E2E_COLLECTOR" = 1 ]; then
  log "compatibility with the OpenTelemetry Collector ($COLLECTOR_IMAGE)"
  docker run -d --name "$P-collector" -p "$COL_HTTP:4318" -p "$COL_GRPC:4317" \
    -e COLLECTOR_CONFIG="$(cat test/e2e/collector.yaml)" "$COLLECTOR_IMAGE" --config=env:COLLECTOR_CONFIG >/dev/null
  sleep 3
  run_logged col-http --log-driver "$PLUGIN" --log-opt "otlp-endpoint=http://$COL_HTTP" --log-opt otlp-multiline=auto \
    -- -mode mixed -count 20
  run_logged col-grpc --log-driver "$PLUGIN" --log-opt "otlp-endpoint=http://$COL_GRPC" --log-opt otlp-protocol=grpc \
    --log-opt otlp-multiline=auto -- -mode mixed -count 20
  got=0
  for _ in $(seq 50); do
    got=$(docker logs "$P-collector" 2>&1 | grep -o '"log records": [0-9]*' | awk '{s += $3} END {print s + 0}')
    [ "$got" -ge 320 ] && break
    sleep 0.2
  done
  if [ "$got" -eq 320 ]; then
    pass "collector received 320 records over HTTP and gRPC"
  else
    fail "collector received $got records, want 320"
    docker logs "$P-collector" 2>&1 | tail -20 >&2
  fi
  echo >>"$RESULTS"
  echo "OpenTelemetry Collector ($COLLECTOR_IMAGE): received $got of 320 records over OTLP/HTTP and OTLP/gRPC." >>"$RESULTS"
fi

log "results"
cat "$RESULTS" >&2
if [ "$FAILED" = 0 ]; then log "E2E PASSED"; else log "E2E FAILED"; exit 1; fi
