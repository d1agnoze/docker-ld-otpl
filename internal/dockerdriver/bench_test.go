package dockerdriver

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/otlptest"
)

// BenchmarkPlugin pushes b.N JSON lines through the whole plugin: Docker's FIFO framing, the
// plugin API, parsing, batching, gzip, HTTP and the OTLP receiver. It reports lines/s.
func BenchmarkPlugin(b *testing.B) {
	for _, tc := range []struct {
		name string
		line string
		opts map[string]string
	}{
		{"json", `{"ts":"2026-12-17T09:59:59.123Z","level":"info","msg":"request served","method":"GET","path":"/api/v1/items","status":200,"duration_ms":12.5}`, nil},
		{"logfmt", `ts=2026-12-17T09:59:59.123Z level=info msg="request served" method=GET path=/api/v1/items status=200 duration_ms=12.5`, nil},
		{"raw-multiline", `2026-12-17 09:59:59 INFO request served GET /api/v1/items 200 12.5ms`, map[string]string{"otlp-multiline": "auto"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			sink := &otlptest.Sink{}
			srv := httptest.NewServer(sink)
			defer srv.Close()
			docker, d := startPlugin(b)
			opts := map[string]string{"otlp-endpoint": srv.URL, "otlp-queue-size": "256MiB", "otlp-batch-timeout": "100ms"}
			for k, v := range tc.opts {
				opts[k] = v
			}
			fifoPath, w, errMsg := docker.start("bench", opts)
			if errMsg != "" {
				b.Fatal(errMsg)
			}
			line := []byte(tc.line)
			chunk := make([]byte, 0, 1<<20)

			b.SetBytes(int64(len(line)))
			b.ResetTimer()
			start := time.Now()
			for i := 0; i < b.N; i++ {
				chunk = appendEntry(chunk, &logEntry{Source: "stdout", TimeNano: time.Now().UnixNano(), Line: line})
				if len(chunk) > 512<<10 || i == b.N-1 {
					if _, err := w.Write(chunk); err != nil {
						b.Fatal(err)
					}
					chunk = chunk[:0]
				}
			}
			for sink.Records() < int64(b.N) {
				if time.Since(start) > 2*time.Minute {
					b.Fatalf("only %d of %d records arrived", sink.Records(), b.N)
				}
				time.Sleep(time.Millisecond)
			}
			b.StopTimer()
			b.ReportMetric(float64(b.N)/time.Since(start).Seconds(), "lines/s")
			docker.stop(fifoPath, w)
			d.Shutdown()
		})
	}
}
