// Package otlptest is an OTLP logs receiver for tests and benchmarks: it keeps what it gets and
// can be told to fail.
package otlptest

import (
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc"
	_ "google.golang.org/grpc/encoding/gzip" // let the server read gzip requests
	"google.golang.org/grpc/metadata"
)

// Sink receives OTLP logs over HTTP and gRPC.
type Sink struct {
	// Keep makes the sink store every request; otherwise it only counts.
	Keep bool
	// Fail, if set, decides the response to a request: an HTTP status (0 means success) and,
	// for gRPC, an error.
	Fail func() (httpStatus int, grpcErr error)
	// Rejected is reported as partial success in every successful response.
	Rejected int64
	// OnLogs, if set, is called with every request received, from the serving goroutine.
	OnLogs func(plog.Logs)

	records  atomic.Int64
	requests atomic.Int64
	first    atomic.Int64 // unix nanos of the first record received
	last     atomic.Int64

	mu      sync.Mutex
	logs    []plog.Logs
	headers []map[string][]string
}

// Records returns how many log records were received.
func (s *Sink) Records() int64 { return s.records.Load() }

// Requests returns how many requests were received, failed ones included.
func (s *Sink) Requests() int64 { return s.requests.Load() }

// Window returns when the first and the last record arrived.
func (s *Sink) Window() (time.Time, time.Time) {
	return time.Unix(0, s.first.Load()), time.Unix(0, s.last.Load())
}

// Logs returns the requests kept so far.
func (s *Sink) Logs() []plog.Logs {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]plog.Logs(nil), s.logs...)
}

// Headers returns the headers (HTTP) or metadata (gRPC) of the requests kept so far.
func (s *Sink) Headers() []map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string][]string(nil), s.headers...)
}

// Reset forgets everything received.
func (s *Sink) Reset() {
	s.mu.Lock()
	s.logs, s.headers = nil, nil
	s.mu.Unlock()
	s.records.Store(0)
	s.requests.Store(0)
	s.first.Store(0)
	s.last.Store(0)
}

func (s *Sink) receive(ld plog.Logs, hdr map[string][]string) {
	n := int64(ld.LogRecordCount())
	now := time.Now().UnixNano()
	s.first.CompareAndSwap(0, now)
	s.last.Store(now)
	s.records.Add(n)
	if s.OnLogs != nil {
		s.OnLogs(ld)
	}
	if s.Keep {
		s.mu.Lock()
		s.logs = append(s.logs, ld)
		s.headers = append(s.headers, hdr)
		s.mu.Unlock()
	}
}

// ServeHTTP implements POST /v1/logs (and any path) with protobuf bodies.
func (s *Sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	if s.Fail != nil {
		if code, _ := s.Fail(); code != 0 {
			if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "1")
			}
			http.Error(w, "induced failure", code)
			return
		}
	}
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body = zr
	}
	data, err := io.ReadAll(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req := plogotlp.NewExportRequest()
	if err := req.UnmarshalProto(data); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.receive(req.Logs(), r.Header.Clone())
	resp := plogotlp.NewExportResponse()
	if s.Rejected > 0 {
		resp.PartialSuccess().SetRejectedLogRecords(s.Rejected)
	}
	out, _ := resp.MarshalProto()
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(out)
}

type grpcServer struct {
	plogotlp.UnimplementedGRPCServer
	s *Sink
}

func (g *grpcServer) Export(ctx context.Context, req plogotlp.ExportRequest) (plogotlp.ExportResponse, error) {
	g.s.requests.Add(1)
	if g.s.Fail != nil {
		if _, err := g.s.Fail(); err != nil {
			return plogotlp.NewExportResponse(), err
		}
	}
	md, _ := metadata.FromIncomingContext(ctx)
	g.s.receive(req.Logs(), md)
	resp := plogotlp.NewExportResponse()
	if g.s.Rejected > 0 {
		resp.PartialSuccess().SetRejectedLogRecords(g.s.Rejected)
	}
	return resp, nil
}

// ServeGRPC serves the OTLP logs gRPC service on ln until the returned stop is called.
func (s *Sink) ServeGRPC(ln net.Listener) (stop func()) {
	srv := grpc.NewServer()
	plogotlp.RegisterGRPCServer(srv, &grpcServer{s: s})
	go func() { _ = srv.Serve(ln) }()
	return srv.Stop
}
