# docker-ld-otpl: thiết kế

Docker logging driver (managed plugin v2) nhận log container và gửi tới endpoint OTLP
(OTel Collector, Loki/Alloy, GreptimeDB...).

## 1. Dạng sản phẩm

- Docker managed plugin (v2), Go, module `github.com/d1agnoze/docker-ld-otpl`.
- Cần Docker ≥ 20.10. Plugin không làm `ReadLogs`: `docker logs` chạy nhờ dual logging
  (cache `local` của daemon, tắt bằng `cache-disabled=true`).
- Podman không hỗ trợ Docker logging plugin. Lõi xử lý (`internal/core`) độc lập với Docker để
  sau này viết agent cho Podman (đọc `journald`/`k8s-file`).
- Phát hành: Docker Hub `vdac/docker-ld-otpl`, chỉ amd64, SemVer từ `v0.1.0`.

## 2. Cấu hình

Toàn bộ qua `--log-opt` / `logging.options` của từng container. Ngoại lệ duy nhất là biến
môi trường của plugin cho telemetry: `METRICS_ADDR` (mặc định `127.0.0.1:9464`), `PPROF`
(mặc định `false`).

| Option | Mặc định | Ghi chú |
|---|---|---|
| `otlp-endpoint` | **bắt buộc** | HTTP: URL không có path thì thêm `/v1/logs`. gRPC: `host:port`, `http://` (không TLS), `https://` (TLS) |
| `otlp-protocol` | `http/protobuf` | hoặc `grpc` |
| `otlp-compression` | `gzip` | hoặc `none` |
| `otlp-headers` | | `k1=v1,k2=v2`, value được URL-decode (theo spec OTel) |
| `otlp-insecure` | `false` | gRPC không có scheme: tắt TLS |
| `otlp-tls-ca`, `otlp-tls-cert`, `otlp-tls-key` | | đường dẫn file trên host, phải nằm dưới `/etc` (plugin mount `/etc` của host read-only) |
| `otlp-tls-skip-verify` | `false` | |
| `otlp-format` | `auto` | `json`, `logfmt`, `raw` |
| `otlp-body` | `message` | `raw`: body là dòng gốc |
| `otlp-message-keys` | `msg,message` | |
| `otlp-level-detection` | `true` | |
| `otlp-level-keys` | `level,lvl,severity,loglevel,log.level` | không phân biệt hoa thường |
| `otlp-time-keys` | `ts,time,timestamp,@timestamp` | |
| `otlp-resource-keys` | | `service.name,svc:service.name` (`field:attr` để đổi tên) |
| `otlp-max-line-size` | `1MiB` | |
| `otlp-multiline` | tắt | `go`, `java`, `python`, `auto` |
| `otlp-multiline-start` | | regex, ghi đè preset |
| `otlp-multiline-timeout` | `1s` | |
| `otlp-multiline-max-lines` | `500` | |
| `otlp-queue-size` | `32MiB` | queue RAM mỗi container, đầy thì bỏ log mới |
| `otlp-batch-size` | `1000` | record |
| `otlp-batch-max-bytes` | `1MiB` | trước khi nén |
| `otlp-batch-timeout` | `1s` | tính từ record đầu của batch |
| `otlp-timeout` | `10s` | mỗi request |
| `otlp-max-inflight` | `2` | request song song mỗi container |
| `otlp-retry-max-elapsed` | `5m` | |
| `otlp-shutdown-timeout` | `5s` | flush khi container dừng |
| `labels`, `labels-regex`, `env`, `env-regex` | | option chuẩn Docker, thành resource `container.label.<k>` / `container.env.<k>` |

Option `otlp-*` không biết, hoặc giá trị sai: `StartLogging` trả lỗi, container không start.
Option khác (của Docker: `mode`, `max-buffer-size`, `cache-*`, `tag`...) được bỏ qua.

## 3. Xử lý một dòng log

1. **Partial**: Docker cắt dòng > 16KB; plugin ghép lại theo từng stream, tối đa
   `otlp-max-line-size`, phần thừa bị cắt và gắn `log.truncated=true`.
2. **Multiline** (nếu bật): gom theo từng stream; dòng JSON không bao giờ bị gộp (flush record
   đang gom, rồi đi riêng). Flush khi có record mới, hết timeout (tính từ dòng cuối), đủ
   max-lines hoặc max-line-size.
   - `java`: dòng `\s+at `, `... N more`, `Caused by:`, `Suppressed:` là tiếp diễn.
   - `python`: `Traceback (most recent call last):` mở khối; dòng thụt lề và dòng exception
     cuối là tiếp diễn; hỗ trợ exception lồng nhau.
   - `go`: `panic:` / `fatal error:` mở khối; dòng trống, `goroutine N [...]:`, frame, dòng
     thụt lề, `created by` là tiếp diễn.
   - `auto`: tiếp diễn nếu một trong ba quy tắc trên nói tiếp diễn.
3. **Định dạng**: JSON object (dòng bắt đầu `{`), logfmt chặt (mọi token đều là `k=v`,
   ≥ 2 cặp), còn lại raw. Object lồng được làm phẳng `a.b.c` tới độ sâu 5, sâu hơn thì
   serialize JSON; mảng giữ dạng array; số/bool giữ kiểu.
4. **Body**: `message` mode lấy trường message, không có thì dòng gốc; `raw` mode luôn dòng gốc.
5. **Level**: trường level (string, hoặc số kiểu pino 10..60), không có thì quét từ khoá có
   ranh giới từ trong 1KB đầu (`fatal|panic|critical|crit` > `error|err` > `warn|warning` >
   `info` > `debug` > `trace`). `SeverityText` giữ chữ gốc. Không thấy: UNSPECIFIED.
6. **Timestamp**: `ObservedTimestamp` là thời gian Docker. `Timestamp` lấy từ trường thời gian
   (RFC3339[Nano], `2006-01-02 15:04:05[.frac]` UTC, epoch s/ms/µs/ns theo độ lớn); lệch
   > ±24h so với Docker hoặc parse lỗi thì dùng thời gian Docker và giữ trường làm attribute.
7. **Attributes**: phần còn lại, cộng `log.iostream=stdout|stderr`.

## 4. Resource

Ghép theo thứ tự (sau ghi đè trước):
1. Docker: `container.id`, `container.name`, `container.image.name`, `container.image.tags`,
   `container.image.id`, `container.runtime.name=docker`, `host.name`.
2. Label/env được chọn qua `labels`, `labels-regex`, `env`, `env-regex`.
3. Trường trong dòng log theo `otlp-resource-keys` (chỉ JSON/logfmt), được *chuyển* khỏi
   attributes.

`service.name` mặc định: label `com.docker.compose.service`, rồi tên container. Resource được
intern theo nội dung để các record cùng resource dùng chung, và để gom `ResourceLogs` khi gửi.

## 5. Gửi đi

- Queue RAM giới hạn byte theo container (interface `Queue` để thêm WAL sau). Đầy: bỏ log mới,
  đếm metric. Reader FIFO không bao giờ chờ downstream.
- Batch: 1000 record / 1MiB / 1s. Tối đa 2 request song song mỗi container.
- Dựng request bằng `pdata` (`plogotlp`), gửi gRPC hoặc HTTP/protobuf, gzip.
- Kết nối dùng chung giữa các container có cùng endpoint/protocol/headers/TLS.
- Retry: exponential backoff 1s → 30s có jitter, tối đa 5m, tôn trọng `Retry-After` /
  `RetryInfo`. Theo spec OTLP: HTTP 429/502/503/504; gRPC CANCELLED, DEADLINE_EXCEEDED,
  ABORTED, OUT_OF_RANGE, UNAVAILABLE, DATA_LOSS, RESOURCE_EXHAUSTED có RetryInfo. Còn lại bỏ
  ngay. Partial success: đếm số record bị từ chối.
- `StopLogging`: đọc FIFO tới EOF, flush multiline/partial, gửi phần còn lại trong
  `otlp-shutdown-timeout`.

## 6. Lỗi và log nội bộ

- Cấu hình sai: container không start. Endpoint chết: container vẫn chạy, log được retry.
- Log nội bộ ra stderr của plugin (vào log của `dockerd`), cùng một lỗi tối đa 1 lần/phút cho
  mỗi container.

## 7. Telemetry

Plugin chạy `network: host` nên `otlp-endpoint` phải truy cập được từ host (publish cổng backend
và dùng `127.0.0.1`); tên service trong mạng compose không resolve được từ plugin, giống Loki
driver. HTTP tại `METRICS_ADDR`: `/metrics` (Prometheus), `/healthz`,
`/debug/pprof/` (khi `PPROF=true`). Metric tiền tố `docker_otlp_`, label `container` cho các
counter/gauge theo container (xoá khi container dừng).

## 8. Hiệu năng

Tải prod thực tế khoảng 7–16 dòng/s. Ưu tiên: chi phí lúc rảnh thấp (không preallocate,
không busy loop), chịu burst không block container, độ trễ tới backend khoảng 1–2s.
50k dòng/s mỗi container là benchmark để phát hiện hồi quy.

## 9. Cấu trúc code

```
cmd/docker-ld-otpl/      entrypoint plugin
internal/core/           lõi độc lập: parse, level, time, multiline, resource, queue, export, pipeline
internal/dockerdriver/   adapter Docker: socket plugin, FIFO, LogEntry, partial, log-opts
internal/telemetry/      metrics, server HTTP, log có rate-limit
plugin/config.json       manifest plugin
test/e2e/                E2E + benchmark với Docker thật
```

## 10. Kiểm thử

Unit test, integration test (server OTLP giả, FIFO giả lập Docker), benchmark trong process,
E2E với Docker thật (plugin + sink OTLP + loadgen + OTel Collector).
