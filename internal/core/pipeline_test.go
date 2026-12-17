package core_test

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/core"
	"github.com/d1agnoze/docker-ld-otpl/internal/otlptest"
	"github.com/d1agnoze/docker-ld-otpl/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/collector/pdata/plog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var runID atomic.Int64

// uniqueName keeps metric series apart between tests and between -count runs.
func uniqueName(base string) string {
	return fmt.Sprintf("%s-%d", base, runID.Add(1))
}

func newPipeline(t *testing.T, name string, opts map[string]string) *core.Pipeline {
	t.Helper()
	cfg, err := core.ParseOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	p, err := core.NewPipeline(cfg, name, []core.Attr{{Key: "service.name", Value: name}}, core.NewExporterPool())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func allRecords(sink *otlptest.Sink) []plog.LogRecord {
	var out []plog.LogRecord
	for _, ld := range sink.Logs() {
		for i := 0; i < ld.ResourceLogs().Len(); i++ {
			rl := ld.ResourceLogs().At(i)
			for j := 0; j < rl.ScopeLogs().Len(); j++ {
				lrs := rl.ScopeLogs().At(j).LogRecords()
				for k := 0; k < lrs.Len(); k++ {
					out = append(out, lrs.At(k))
				}
			}
		}
	}
	return out
}

func TestPipelineHTTP(t *testing.T) {
	sink := &otlptest.Sink{Keep: true}
	srv := httptest.NewServer(sink)
	defer srv.Close()

	p := newPipeline(t, "http-test", map[string]string{
		"otlp-endpoint":      srv.URL,
		"otlp-headers":       "X-Greptime-DB-Name=public",
		"otlp-batch-timeout": "50ms",
		"otlp-resource-keys": "service.name",
	})
	now := time.Now().UnixNano()
	p.Input([]byte(`{"level":"error","msg":"boom","service.name":"api"}`), "stderr", now, false)
	p.Input([]byte(`level=info msg=ok`), "stdout", now, false)
	p.Input([]byte(`plain WARN text`), "stdout", now, false)
	waitFor(t, "3 records", func() bool { return sink.Records() == 3 })
	p.Close()

	recs := allRecords(sink)
	bodies := []string{recs[0].Body().AsString(), recs[1].Body().AsString(), recs[2].Body().AsString()}
	if strings.Join(bodies, "|") != "boom|ok|plain WARN text" {
		t.Errorf("bodies = %q", bodies)
	}
	if recs[0].SeverityNumber() != plog.SeverityNumberError || recs[2].SeverityNumber() != plog.SeverityNumberWarn {
		t.Errorf("severities wrong")
	}
	ld := sink.Logs()[0]
	if n := ld.ResourceLogs().Len(); n != 2 {
		t.Errorf("want 2 resources (api + base), got %d", n)
	}
	svc, _ := ld.ResourceLogs().At(0).Resource().Attributes().Get("service.name")
	if svc.AsString() != "api" {
		t.Errorf("first resource service.name = %q", svc.AsString())
	}
	if got := sink.Headers()[0]["X-Greptime-Db-Name"]; len(got) != 1 || got[0] != "public" {
		t.Errorf("header missing: %v", sink.Headers()[0])
	}
	if sc := ld.ResourceLogs().At(0).ScopeLogs().At(0).Scope().Name(); sc != core.ScopeName {
		t.Errorf("scope = %q", sc)
	}
}

func TestPipelineGRPC(t *testing.T) {
	sink := &otlptest.Sink{Keep: true}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := sink.ServeGRPC(ln)
	defer stop()

	p := newPipeline(t, "grpc-test", map[string]string{
		"otlp-endpoint":      "http://" + ln.Addr().String(),
		"otlp-protocol":      "grpc",
		"otlp-headers":       "authorization=Bearer t0k",
		"otlp-batch-timeout": "50ms",
	})
	for i := 0; i < 100; i++ {
		p.Input([]byte(`{"msg":"x"}`), "stdout", time.Now().UnixNano(), false)
	}
	waitFor(t, "100 records", func() bool { return sink.Records() == 100 })
	p.Close()
	if md := sink.Headers()[0]["authorization"]; len(md) != 1 || md[0] != "Bearer t0k" {
		t.Errorf("metadata = %v", sink.Headers()[0])
	}
}

func TestPipelineRetriesThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	sink := &otlptest.Sink{Fail: func() (int, error) {
		if calls.Add(1) <= 2 {
			return http.StatusServiceUnavailable, nil // Retry-After: 1
		}
		return 0, nil
	}}
	srv := httptest.NewServer(sink)
	defer srv.Close()

	name := uniqueName("retry-test")
	p := newPipeline(t, name, map[string]string{"otlp-endpoint": srv.URL, "otlp-batch-timeout": "10ms"})
	p.Input([]byte("hello"), "stdout", time.Now().UnixNano(), false)
	waitFor(t, "delivery after retries", func() bool { return sink.Records() == 1 })
	p.Close()
	if got := testutil.ToFloat64(telemetry.ExportRetries.WithLabelValues(name)); got != 2 {
		t.Errorf("retries = %v", got)
	}
}

func TestPipelinePermanentErrorDrops(t *testing.T) {
	sink := &otlptest.Sink{Fail: func() (int, error) { return http.StatusBadRequest, nil }}
	srv := httptest.NewServer(sink)
	defer srv.Close()

	name := uniqueName("perm-test")
	p := newPipeline(t, name, map[string]string{"otlp-endpoint": srv.URL, "otlp-batch-timeout": "10ms"})
	p.Input([]byte("hello"), "stdout", time.Now().UnixNano(), false)
	p.Close()
	if sink.Requests() != 1 {
		t.Errorf("a 400 must not be retried: %d requests", sink.Requests())
	}
	if got := testutil.ToFloat64(telemetry.RecordsDropped.WithLabelValues(name, "rejected")); got != 1 {
		t.Errorf("dropped = %v", got)
	}
}

func TestPipelinePartialSuccess(t *testing.T) {
	sink := &otlptest.Sink{Rejected: 1}
	srv := httptest.NewServer(sink)
	defer srv.Close()

	name := uniqueName("partial-test")
	// batch-size 2: both records go in one request, so one partial success of 1.
	p := newPipeline(t, name, map[string]string{"otlp-endpoint": srv.URL, "otlp-batch-size": "2"})
	p.Input([]byte("a"), "stdout", time.Now().UnixNano(), false)
	p.Input([]byte("b"), "stdout", time.Now().UnixNano(), false)
	p.Close()
	if got := testutil.ToFloat64(telemetry.RecordsDropped.WithLabelValues(name, "rejected")); got != 1 {
		t.Errorf("rejected = %v", got)
	}
	if got := testutil.ToFloat64(telemetry.RecordsExported.WithLabelValues(name)); got != 1 {
		t.Errorf("exported = %v", got)
	}
}

func TestPipelineGRPCRetryable(t *testing.T) {
	var calls atomic.Int32
	sink := &otlptest.Sink{Fail: func() (int, error) {
		if calls.Add(1) == 1 {
			return 0, status.Error(codes.Unavailable, "try later")
		}
		return 0, nil
	}}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	stop := sink.ServeGRPC(ln)
	defer stop()

	p := newPipeline(t, "grpc-retry", map[string]string{
		"otlp-endpoint": ln.Addr().String(), "otlp-protocol": "grpc", "otlp-insecure": "true",
		"otlp-batch-timeout": "10ms",
	})
	p.Input([]byte("a"), "stdout", time.Now().UnixNano(), false)
	waitFor(t, "delivery", func() bool { return sink.Records() == 1 })
	p.Close()
}

// The endpoint hangs: Input must stay fast, the queue fills, the rest is dropped and counted.
func TestPipelineNeverBlocksAndDropsWhenFull(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)

	name := uniqueName("full-test")
	p := newPipeline(t, name, map[string]string{
		"otlp-endpoint":         srv.URL,
		"otlp-queue-size":       "64KiB",
		"otlp-batch-size":       "10",
		"otlp-batch-timeout":    "10ms",
		"otlp-shutdown-timeout": "200ms",
	})
	line := []byte(strings.Repeat("x", 200))
	start := time.Now()
	for i := 0; i < 5000; i++ {
		p.Input(line, "stdout", time.Now().UnixNano(), false)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Input blocked: %v for 5000 lines", d)
	}
	dropped := testutil.ToFloat64(telemetry.RecordsDropped.WithLabelValues(name, "queue_full"))
	if dropped == 0 {
		t.Fatal("expected queue_full drops")
	}
	start = time.Now()
	p.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Close ignored the shutdown timeout: %v", d)
	}
}

func TestPipelineMultiline(t *testing.T) {
	sink := &otlptest.Sink{Keep: true}
	srv := httptest.NewServer(sink)
	defer srv.Close()

	p := newPipeline(t, "ml-test", map[string]string{
		"otlp-endpoint": srv.URL, "otlp-multiline": "java", "otlp-batch-timeout": "10ms",
	})
	now := time.Now().UnixNano()
	for _, l := range []string{"ERROR failed", "java.lang.RuntimeException: x", "\tat a.B.c(B.java:1)", "INFO next"} {
		p.Input([]byte(l), "stderr", now, false)
	}
	p.Close()
	recs := allRecords(sink)
	if len(recs) != 3 || recs[1].Body().AsString() != "java.lang.RuntimeException: x\n\tat a.B.c(B.java:1)" {
		t.Fatalf("got %d records", len(recs))
	}
}
