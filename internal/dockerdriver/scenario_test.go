package dockerdriver

import (
	"bufio"
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/loadgen"
	"github.com/d1agnoze/docker-ld-otpl/internal/otlptest"
	"go.opentelemetry.io/collector/pdata/plog"
)

// dockerCopy mimics Docker's copier: it cuts a stream into lines without their newline, and
// lines over 16KB into pieces carrying partial metadata.
func dockerCopy(r io.Reader, source string, emit func([]byte)) {
	const piece = 16 * 1024
	br := bufio.NewReaderSize(r, 1<<20)
	id := 0
	for {
		line, err := br.ReadBytes('\n')
		line = bytes.TrimSuffix(line, []byte("\n"))
		if len(line) > 0 || err == nil {
			now := time.Now().UnixNano()
			if len(line) <= piece {
				emit(appendEntry(nil, &logEntry{Source: source, TimeNano: now, Line: line}))
			} else {
				id++
				for ord, off := 1, 0; off < len(line); ord++ {
					end := min(off+piece, len(line))
					emit(appendEntry(nil, &logEntry{Source: source, TimeNano: now, Line: line[off:end], Partial: true,
						HasMeta: true, ID: source + string(rune('a'+id%26)), Ordinal: int32(ord), Last: end == len(line)}))
					off = end
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// TestMixedScenario runs the E2E mixed workload through the plugin without Docker, so the
// expectations of the real E2E test are checked on every go test.
func TestMixedScenario(t *testing.T) {
	const rounds = 50
	var mu sync.Mutex
	severity := map[string]int{}
	services := map[string]int{}
	multiline, maxBody, withTime := 0, 0, 0
	sink := &otlptest.Sink{OnLogs: func(ld plog.Logs) {
		mu.Lock()
		defer mu.Unlock()
		for i := 0; i < ld.ResourceLogs().Len(); i++ {
			rl := ld.ResourceLogs().At(i)
			svc, _ := rl.Resource().Attributes().Get("service.name")
			lrs := rl.ScopeLogs().At(0).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				severity[lr.SeverityNumber().String()]++
				services[svc.AsString()]++
				body := lr.Body().AsString()
				if strings.Contains(body, "\n") {
					multiline++
				}
				maxBody = max(maxBody, len(body))
				if lr.Timestamp() != lr.ObservedTimestamp() {
					withTime++
				}
			}
		}
	}}
	srv := httptest.NewServer(sink)
	defer srv.Close()
	docker, d := startPlugin(t)
	fifoPath, w, errMsg := docker.start("mixed", map[string]string{
		"otlp-endpoint": srv.URL, "otlp-batch-timeout": "50ms",
		"otlp-multiline": "auto", "otlp-resource-keys": "service.name",
	})
	if errMsg != "" {
		t.Fatal(errMsg)
	}

	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	var wmu sync.Mutex
	write := func(b []byte) {
		wmu.Lock()
		defer wmu.Unlock()
		if _, err := w.Write(b); err != nil {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); dockerCopy(outR, "stdout", write) }()
	go func() { defer wg.Done(); dockerCopy(errR, "stderr", write) }()
	if err := loadgen.Write(outW, errW, "mixed", rounds, 0); err != nil {
		t.Fatal(err)
	}
	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	docker.stop(fifoPath, w)
	d.Shutdown()

	mu.Lock()
	defer mu.Unlock()
	if got := sink.Records(); got != rounds*loadgen.MixedRecords {
		t.Errorf("records = %d, want %d (severity %v)", got, rounds*loadgen.MixedRecords, severity)
	}
	for name, n := range loadgen.MixedSeverity {
		if severity[name] != n*rounds {
			t.Errorf("severity %s = %d, want %d", name, severity[name], n*rounds)
		}
	}
	if multiline != loadgen.MixedMultiline*rounds {
		t.Errorf("multiline = %d, want %d", multiline, loadgen.MixedMultiline*rounds)
	}
	if withTime != loadgen.MixedWithTime*rounds {
		t.Errorf("with time = %d, want %d", withTime, loadgen.MixedWithTime*rounds)
	}
	if maxBody != loadgen.MixedLongLine {
		t.Errorf("max body = %d, want %d", maxBody, loadgen.MixedLongLine)
	}
	if services["api"] != rounds || services["mixed"] != (loadgen.MixedRecords-1)*rounds {
		t.Errorf("services = %v", services)
	}
}
