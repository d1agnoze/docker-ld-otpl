# Trạng thái dự án

Cập nhật: 2026-12-17. Thiết kế đã chốt: [design.md](design.md).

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

## Chưa kiểm chứng / còn lại

1. **E2E với Docker thật chưa chạy.** User `vdac` không thuộc group `docker`, Docker Desktop tắt.
   Cách chạy (cách B): xem mục bên dưới.
2. Chưa chạy thử: `Dockerfile`, `make plugin`, CI trên GitHub, `golangci-lint` (máy chưa cài).
3. Docker Hub: cần thêm secret `DOCKERHUB_USERNAME`, `DOCKERHUB_TOKEN` vào repo trước khi tag
   release đầu tiên (`v0.1.0`).
4. E2E với Loki và GreptimeDB chưa có (hiện chỉ có sink riêng + OTel Collector).
5. Sau MVP, theo thiết kế: queue trên đĩa (WAL), arm64, agent cho Podman.

## Khác với lúc chốt thiết kế

- Plugin mount `/etc` của host (read-only) vào `/host/etc` để đọc file `otlp-tls-*`: file TLS phải
  nằm dưới `/etc`.
- Plugin chạy `network: host`: endpoint phải truy cập được từ host (publish cổng, dùng
  `127.0.0.1`); tên service trong mạng compose không resolve được.
- Dùng `container.runtime.name` (semconv mới) thay cho `container.runtime`.

## Chạy E2E (cách B)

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
