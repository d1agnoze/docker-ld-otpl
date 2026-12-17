# Trạng thái dự án

Cập nhật: 2026-12-17, sau khi CI của PR #1 xanh. Thiết kế đã chốt: [design.md](design.md).

## Đã xong (MVP)

| Phần | Vị trí | Ghi chú |
|---|---|---|
| Lõi xử lý độc lập với Docker | `internal/core` | parse JSON/logfmt, level, timestamp, resource, multiline, queue RAM, exporter gRPC + HTTP/protobuf, retry, pool kết nối |
| Adapter Docker | `internal/dockerdriver` | socket plugin, đọc FIFO (giải mã `LogEntry` bằng `protowire`, không import daemon), ghép partial, log-opts, resource từ metadata |
| Telemetry | `internal/telemetry` | `/metrics` (`docker_otlp_*`), `/healthz`, pprof, log có rate-limit |
| Entrypoint | `cmd/docker-ld-otpl` | chỉ đọc 2 biến môi trường: `METRICS_ADDR`, `PPROF` |
| Đóng gói plugin | `plugin/config.json`, `Dockerfile`, `Makefile` | `make enable` / `make push` |
| Công cụ E2E | `test/e2e/` | `run.sh`, sink OTLP có `/stats`, loadgen, config OTel Collector |
| CI/CD | `.github/workflows/` | `ci.yml` (vet, lint, test, bench, e2e), `release.yml` (tag `v*` → Docker Hub `vdac/docker-ld-otpl`) |

## Đã kiểm chứng

- `go vet` sạch, `go test -race ./...` qua, chạy 5 lần liên tiếp không flaky.
- Integration test qua socket plugin + FIFO giả lập Docker: dòng 40KB cắt 16KB được ghép lại, option
  sai bị từ chối, endpoint chết không làm container bị block.
- Kịch bản hỗn hợp (giống E2E) chạy trong process: đúng số record, severity, multiline, resource.
- Benchmark toàn plugin (FIFO → parse → gzip → HTTP → receiver), i5-14500:

  | Định dạng | dòng/s mỗi container |
  |---|---|
  | JSON | ~108k |
  | logfmt | ~366k |
  | raw + `multiline=auto` | ~83k |

  Riêng processor: JSON ~6.6µs/dòng, logfmt ~1.8µs, raw ~0.4µs.
- Binary chạy thử: `/healthz`, `/metrics`, pprof, `Plugin.Activate`, `LogDriver.Capabilities`.
- `golangci-lint` v2.16: 0 lỗi.

### E2E với Docker thật (CI, PR #1, commit `59b438d`)

Docker 29.4.2 trên Ubuntu 26.04, runner 4 thread. `Dockerfile`, `make plugin`, cài và bật plugin
đều chạy được. Tất cả các bước đều qua:

- Đúng dữ liệu qua OTLP/HTTP (1600 record) và OTLP/gRPC (400 record): level, multiline
  Java/Python/Go, dòng 50KB ghép từ các mảnh 16KB, `service.name` lấy từ dòng log, label compose,
  resource `container.*` và `host.name`.
- Option `otlp-*` sai thì container không start được.
- OTel Collector (`otel/opentelemetry-collector-contrib:latest`) nhận đủ 320/320 record qua HTTP
  và gRPC.
- Độ trễ ở 20 dòng/s (giống tải prod): trung bình 489ms, tối đa 1001ms (giới hạn là
  `otlp-batch-timeout=1s`).
- Endpoint chết: container chạy xong trong 0.54s, bằng lúc endpoint sống; 58164 record bị bỏ do
  queue 8MiB đầy và được đếm trong metric.

Throughput, 100k dòng, một container:

| Lần chạy | container chạy | tới endpoint | dòng/s | CPU plugin | RSS plugin |
|---|---|---|---|---|---|
| JSON, HTTP | 0.68s | 0.76s | ~131k | 1.16s | 22 MiB |
| logfmt, HTTP | 0.32s | 0.38s | ~264k | 0.48s | 46 MiB |
| raw + `multiline=auto` | 0.49s | 0.64s | ~157k | 0.82s | 26 MiB |
| JSON, gRPC | 0.69s | 0.77s | ~130k | 1.19s | 25 MiB |
| driver `json-file` (so sánh) | 0.20s | - | - | - | - |

Lưu ý: với burst trên ~130k dòng/s, plugin là điểm nghẽn. Ở chế độ mặc định `mode=blocking` của
Docker, container ghi chậm lại (0.68s so với 0.20s của `json-file` cho 100k dòng JSON). Nếu cần
container không bao giờ chậm lại kể cả khi burst cực lớn, dùng thêm `--log-opt mode=non-blocking`
(Docker bỏ log khi buffer của nó đầy). Với tải prod (7–16 dòng/s) thì không ảnh hưởng.

## Còn lại

1. Docker Hub: cần thêm secret `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` vào repo trước khi tag
   release đầu tiên (`v0.1.0`). `release.yml` chưa chạy lần nào.
2. E2E với Loki và GreptimeDB chưa có (hiện có sink riêng + OTel Collector).
3. Sau MVP, theo thiết kế: queue trên đĩa (WAL), arm64, agent cho Podman.

## Khác với lúc chốt thiết kế

- Plugin mount `/etc` của host (read-only) vào `/host/etc` để đọc file `otlp-tls-*`: file TLS phải
  nằm dưới `/etc`.
- Plugin chạy `network: host`: endpoint phải truy cập được từ host (publish cổng, dùng
  `127.0.0.1`); tên service trong mạng compose không resolve được.
- Dùng `container.runtime.name` (semconv mới) thay cho `container.runtime`.

## Chạy E2E trên máy

CI chạy E2E trên mỗi PR. Để chạy trên máy (cần quyền vào Docker daemon; ở máy dev hiện tại
`vdac` không thuộc group `docker` nên phải dùng `sudo`):

```sh
sudo make e2e                 # build plugin + công cụ trong Docker, cần mạng để kéo golang:1.27-alpine
sudo chown -R "$USER" build   # make chạy bằng root nên build/ thuộc root
cat build/e2e-results.md
```

Tuỳ chọn: `BENCH_LINES=200000` (số dòng mỗi lần đo), `MIXED_ROUNDS=200`, `E2E_COLLECTOR=0` để bỏ
bước OTel Collector (kéo image `otel/opentelemetry-collector-contrib`). Ví dụ:
`sudo make e2e BENCH_LINES=500000`.

Script chỉ xoá những gì nó tạo ra: container `dlo-e2e-*` và plugin `docker-ld-otpl-e2e:latest`.
Nó dùng cổng `127.0.0.1:14317/14318` (sink), `24317/24318` (Collector), `19464` (metrics plugin).
