// Command sink is an OTLP logs receiver for the E2E tests. It serves OTLP/HTTP and OTLP/gRPC,
// and reports what it received as JSON on GET /stats (POST /reset clears it).
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/otlptest"
	"go.opentelemetry.io/collector/pdata/plog"
)

type stats struct {
	mu            sync.Mutex
	Severity      map[string]int64 `json:"severity"`       // by severity number name
	Services      map[string]int64 `json:"services"`       // by resource service.name
	Multiline     int64            `json:"multiline"`      // records whose body has a newline
	MaxBodyLen    int              `json:"max_body_len"`   // longest body seen
	WithTime      int64            `json:"with_time"`      // records whose Timestamp differs from ObservedTimestamp
	ResourceAttrs map[string]int64 `json:"resource_attrs"` // resource attribute keys seen
	LatencySum    time.Duration    // receive time minus Timestamp, for records with a parsed time
	LatencyMax    time.Duration
}

func newStats() *stats {
	return &stats{Severity: map[string]int64{}, Services: map[string]int64{}, ResourceAttrs: map[string]int64{}}
}

func (s *stats) add(ld plog.Logs) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		rl := ld.ResourceLogs().At(i)
		svc := ""
		if v, ok := rl.Resource().Attributes().Get("service.name"); ok {
			svc = v.AsString()
		}
		for k := range rl.Resource().Attributes().All() {
			s.ResourceAttrs[k]++
		}
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			lrs := rl.ScopeLogs().At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lr := lrs.At(k)
				s.Severity[lr.SeverityNumber().String()]++
				s.Services[svc]++
				body := lr.Body().AsString()
				if strings.Contains(body, "\n") {
					s.Multiline++
				}
				s.MaxBodyLen = max(s.MaxBodyLen, len(body))
				if lr.Timestamp() != lr.ObservedTimestamp() {
					s.WithTime++
					lat := now.Sub(lr.Timestamp().AsTime())
					s.LatencySum += lat
					s.LatencyMax = max(s.LatencyMax, lat)
				}
			}
		}
	}
}

func main() {
	httpAddr := flag.String("http", ":4318", "OTLP/HTTP and /stats address")
	grpcAddr := flag.String("grpc", ":4317", "OTLP/gRPC address")
	flag.Parse()

	st := newStats()
	sink := &otlptest.Sink{OnLogs: st.add}

	ln, err := net.Listen("tcp", *grpcAddr)
	if err != nil {
		log.Fatal(err)
	}
	sink.ServeGRPC(ln)

	mux := http.NewServeMux()
	mux.Handle("/v1/logs", sink)
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		first, last := sink.Window()
		st.mu.Lock()
		defer st.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"records": sink.Records(), "requests": sink.Requests(),
			"first": first.Format(time.RFC3339Nano), "last": last.Format(time.RFC3339Nano),
			"first_unix_nano": first.UnixNano(), "last_unix_nano": last.UnixNano(),
			"severity": st.Severity, "services": st.Services, "multiline": st.Multiline,
			"max_body_len": st.MaxBodyLen, "with_time": st.WithTime, "resource_attrs": st.ResourceAttrs,
			"latency_ms_avg": avgMs(st.LatencySum, st.WithTime), "latency_ms_max": st.LatencyMax.Milliseconds(),
		})
	})
	mux.HandleFunc("/reset", func(w http.ResponseWriter, _ *http.Request) {
		sink.Reset()
		st.mu.Lock()
		clear(st.Severity)
		clear(st.Services)
		clear(st.ResourceAttrs)
		st.Multiline, st.MaxBodyLen, st.WithTime, st.LatencySum, st.LatencyMax = 0, 0, 0, 0, 0
		st.mu.Unlock()
	})
	log.Printf("sink: http %s grpc %s", *httpAddr, *grpcAddr)
	log.Fatal(http.ListenAndServe(*httpAddr, mux))
}

func avgMs(sum time.Duration, n int64) float64 {
	if n == 0 {
		return 0
	}
	return float64(sum.Milliseconds()) / float64(n)
}
