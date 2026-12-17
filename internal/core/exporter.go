package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	grpcgzip "google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Exporter sends one OTLP request. It returns how many records the endpoint rejected in a
// partial success.
type Exporter interface {
	Export(ctx context.Context, req plogotlp.ExportRequest) (rejected int64, err error)
	Protocol() string
	Close() error
}

// RetryableError marks a failure worth retrying. After is the delay the endpoint asked for.
type RetryableError struct {
	Err   error
	After time.Duration
}

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

// HostRoot is where the plugin sees the host's files (TLS certificates under /etc). Paths that
// do not exist as given are looked up under it.
var HostRoot = "/host"

func hostPath(p string) string {
	if _, err := os.Stat(p); err == nil || HostRoot == "" {
		return p
	}
	if alt := filepath.Join(HostRoot, p); fileExists(alt) {
		return alt
	}
	return p
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func tlsConfig(c ExportConfig) (*tls.Config, error) {
	cfg := &tls.Config{InsecureSkipVerify: c.TLSSkipVerify} //nolint:gosec // opt-in by the user
	if c.TLSCA != "" {
		pem, err := os.ReadFile(hostPath(c.TLSCA))
		if err != nil {
			return nil, fmt.Errorf("otlp-tls-ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("otlp-tls-ca: no certificate found")
		}
		cfg.RootCAs = pool
	}
	if c.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(hostPath(c.TLSCert), hostPath(c.TLSKey))
		if err != nil {
			return nil, fmt.Errorf("otlp-tls-cert/key: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// NewExporter builds the exporter for an endpoint.
func NewExporter(c ExportConfig) (Exporter, error) {
	tc, err := tlsConfig(c)
	if err != nil {
		return nil, err
	}
	if c.Protocol == ProtocolGRPC {
		return newGRPCExporter(c, tc)
	}
	return newHTTPExporter(c, tc)
}

var userAgent = "docker-ld-otpl/" + Version

// ---- HTTP ----

type httpExporter struct {
	url     string
	headers map[string]string
	gzip    bool
	client  *http.Client
}

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func newHTTPExporter(c ExportConfig, tc *tls.Config) (*httpExporter, error) {
	u, err := httpURL(c.Endpoint)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tc
	tr.MaxIdleConnsPerHost = 8
	tr.Proxy = nil // the plugin has no proxy settings: do not pick up ones by surprise
	return &httpExporter{
		url: u, headers: c.Headers, gzip: c.Compression == "gzip",
		client: &http.Client{Transport: tr},
	}, nil
}

func (e *httpExporter) Protocol() string { return ProtocolHTTP }

func (e *httpExporter) Close() error {
	e.client.CloseIdleConnections()
	return nil
}

func (e *httpExporter) Export(ctx context.Context, req plogotlp.ExportRequest) (int64, error) {
	body, err := req.MarshalProto()
	if err != nil {
		return 0, err
	}
	if e.gzip {
		var buf bytes.Buffer
		buf.Grow(len(body) / 4)
		zw := gzipPool.Get().(*gzip.Writer)
		zw.Reset(&buf)
		_, _ = zw.Write(body)
		err = zw.Close()
		gzipPool.Put(zw)
		if err != nil {
			return 0, err
		}
		body = buf.Bytes()
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	hr.Header.Set("Content-Type", "application/x-protobuf")
	hr.Header.Set("User-Agent", userAgent)
	if e.gzip {
		hr.Header.Set("Content-Encoding", "gzip")
	}
	for k, v := range e.headers {
		hr.Header.Set(k, v)
	}
	resp, err := e.client.Do(hr)
	if err != nil {
		return 0, &RetryableError{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if len(respBody) == 0 || !strings.Contains(resp.Header.Get("Content-Type"), "protobuf") {
			return 0, nil
		}
		r := plogotlp.NewExportResponse()
		if err := r.UnmarshalProto(respBody); err != nil {
			return 0, nil // the data was accepted; an odd response body is not worth a retry
		}
		return r.PartialSuccess().RejectedLogRecords(), nil
	case resp.StatusCode == 429, resp.StatusCode == 502, resp.StatusCode == 503, resp.StatusCode == 504:
		return 0, &RetryableError{
			Err:   fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(respBody)),
			After: retryAfter(resp.Header.Get("Retry-After")),
		}
	default:
		return 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(respBody))
	}
}

func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func snippet(b []byte) string {
	const max = 256
	s := strings.TrimSpace(string(b))
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

// ---- gRPC ----

type grpcExporter struct {
	conn   *grpc.ClientConn
	client plogotlp.GRPCClient
	md     metadata.MD
}

func newGRPCExporter(c ExportConfig, tc *tls.Config) (*grpcExporter, error) {
	target, useTLS, err := grpcTarget(c)
	if err != nil {
		return nil, err
	}
	creds := insecure.NewCredentials()
	if useTLS {
		creds = credentials.NewTLS(tc)
	}
	opts := []grpc.DialOption{grpc.WithTransportCredentials(creds), grpc.WithUserAgent(userAgent)}
	if c.Compression == "gzip" {
		opts = append(opts, grpc.WithDefaultCallOptions(grpc.UseCompressor(grpcgzip.Name)))
	}
	conn, err := grpc.NewClient(target, opts...) // connects lazily: a down endpoint is not an error here
	if err != nil {
		return nil, err
	}
	md := metadata.MD{}
	for k, v := range c.Headers {
		md.Set(strings.ToLower(k), v)
	}
	return &grpcExporter{conn: conn, client: plogotlp.NewGRPCClient(conn), md: md}, nil
}

func (e *grpcExporter) Protocol() string { return ProtocolGRPC }
func (e *grpcExporter) Close() error     { return e.conn.Close() }

func (e *grpcExporter) Export(ctx context.Context, req plogotlp.ExportRequest) (int64, error) {
	if len(e.md) > 0 {
		ctx = metadata.NewOutgoingContext(ctx, e.md)
	}
	resp, err := e.client.Export(ctx, req)
	if err == nil {
		return resp.PartialSuccess().RejectedLogRecords(), nil
	}
	st := status.Convert(err)
	var after time.Duration
	for _, d := range st.Details() {
		if ri, ok := d.(*errdetails.RetryInfo); ok && ri.GetRetryDelay() != nil {
			after = ri.GetRetryDelay().AsDuration()
		}
	}
	switch st.Code() {
	case codes.Canceled, codes.DeadlineExceeded, codes.Aborted, codes.OutOfRange, codes.Unavailable, codes.DataLoss:
		return 0, &RetryableError{Err: err, After: after}
	case codes.ResourceExhausted:
		if after > 0 { // only a server that says when to come back is worth retrying (OTLP spec)
			return 0, &RetryableError{Err: err, After: after}
		}
	}
	return 0, err
}

// ---- pool ----

// ExporterPool shares one exporter between pipelines with the same ExportConfig.
type ExporterPool struct {
	mu sync.Mutex
	m  map[string]*pooled
}

type pooled struct {
	Exporter
	refs int
}

func NewExporterPool() *ExporterPool { return &ExporterPool{m: map[string]*pooled{}} }

func poolKey(c ExportConfig) string {
	keys := make([]string, 0, len(c.Headers))
	for k := range c.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%s|%t|%s|%s|%s|%t", c.Endpoint, c.Protocol, c.Compression, c.Insecure,
		c.TLSCA, c.TLSCert, c.TLSKey, c.TLSSkipVerify)
	for _, k := range keys {
		fmt.Fprintf(&b, "|%s=%s", k, c.Headers[k])
	}
	return b.String()
}

// Acquire returns the shared exporter for c and a function to release it.
func (p *ExporterPool) Acquire(c ExportConfig) (Exporter, func(), error) {
	key := poolKey(c)
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[key]
	if !ok {
		exp, err := NewExporter(c)
		if err != nil {
			return nil, nil, err
		}
		e = &pooled{Exporter: exp}
		p.m[key] = e
	}
	e.refs++
	var once sync.Once
	return e.Exporter, func() {
		once.Do(func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if e.refs--; e.refs == 0 {
				delete(p.m, key)
				_ = e.Close()
			}
		})
	}, nil
}

// ---- request ----

// buildRequest groups a batch by resource into one OTLP request.
func buildRequest(batch []Record) plogotlp.ExportRequest {
	logs := plog.NewLogs()
	slices := make(map[*Resource]plog.LogRecordSlice, 2)
	for i := range batch {
		r := &batch[i]
		lrs, ok := slices[r.Resource]
		if !ok {
			rl := logs.ResourceLogs().AppendEmpty()
			putAttrs(rl.Resource().Attributes(), r.Resource.Attrs)
			sl := rl.ScopeLogs().AppendEmpty()
			sl.Scope().SetName(ScopeName)
			sl.Scope().SetVersion(Version)
			lrs = sl.LogRecords()
			slices[r.Resource] = lrs
		}
		lr := lrs.AppendEmpty()
		lr.SetTimestamp(pcommon.Timestamp(r.Time))
		lr.SetObservedTimestamp(pcommon.Timestamp(r.ObservedTime))
		lr.SetSeverityNumber(r.SeverityNumber)
		lr.SetSeverityText(r.SeverityText)
		putValue(lr.Body(), r.Body)
		putAttrs(lr.Attributes(), r.Attrs)
	}
	return plogotlp.NewExportRequestFromLogs(logs)
}

func putAttrs(m pcommon.Map, attrs []Attr) {
	m.EnsureCapacity(len(attrs))
	for _, a := range attrs {
		putValue(m.PutEmpty(a.Key), a.Value)
	}
}

func putValue(v pcommon.Value, x any) {
	switch t := x.(type) {
	case string:
		v.SetStr(t)
	case int64:
		v.SetInt(t)
	case float64:
		v.SetDouble(t)
	case bool:
		v.SetBool(t)
	default:
		if err := v.FromRaw(x); err != nil {
			v.SetStr(fmt.Sprint(x))
		}
	}
}
