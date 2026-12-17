// Package core turns raw log lines into OTLP log records and ships them. It knows nothing about
// Docker: an adapter feeds it lines with a stream name and a timestamp.
package core

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Version is the plugin version, set at build time.
var Version = "dev"

// ScopeName is the instrumentation scope of every record.
const ScopeName = "github.com/d1agnoze/docker-ld-otpl"

const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

// ResourceKey moves a field of a log line to a resource attribute.
type ResourceKey struct {
	Field string
	Attr  string
}

// ExportConfig is what identifies an endpoint connection; equal configs share one.
type ExportConfig struct {
	Endpoint      string
	Protocol      string
	Compression   string
	Headers       map[string]string
	Insecure      bool
	TLSCA         string
	TLSCert       string
	TLSKey        string
	TLSSkipVerify bool
	Timeout       time.Duration
}

// Config is the whole configuration of one container's pipeline.
type Config struct {
	ExportConfig

	Format         string
	BodyMode       string
	MessageKeys    []string
	LevelDetection bool
	LevelKeys      []string
	TimeKeys       []string
	ResourceKeys   []ResourceKey
	MaxLineSize    int

	Multiline         string
	MultilineStart    *regexp.Regexp
	MultilineTimeout  time.Duration
	MultilineMaxLines int

	QueueSize       int
	BatchSize       int
	BatchMaxBytes   int
	BatchTimeout    time.Duration
	MaxInflight     int
	RetryMaxElapsed time.Duration
	ShutdownTimeout time.Duration
}

// DefaultConfig returns the defaults of every option; Endpoint stays empty because it is required.
func DefaultConfig() Config {
	return Config{
		ExportConfig: ExportConfig{
			Protocol:    ProtocolHTTP,
			Compression: "gzip",
			Timeout:     10 * time.Second,
		},
		Format:            "auto",
		BodyMode:          "message",
		MessageKeys:       []string{"msg", "message"},
		LevelDetection:    true,
		LevelKeys:         []string{"level", "lvl", "severity", "loglevel", "log.level"},
		TimeKeys:          []string{"ts", "time", "timestamp", "@timestamp"},
		MaxLineSize:       1 << 20,
		MultilineTimeout:  time.Second,
		MultilineMaxLines: 500,
		QueueSize:         32 << 20,
		BatchSize:         1000,
		BatchMaxBytes:     1 << 20,
		BatchTimeout:      time.Second,
		MaxInflight:       2,
		RetryMaxElapsed:   5 * time.Minute,
		ShutdownTimeout:   5 * time.Second,
	}
}

// OptionPrefix marks the options this package owns.
const OptionPrefix = "otlp-"

// ParseOptions reads the otlp-* options of a container. Options without the prefix are ignored:
// they belong to the runtime. An unknown otlp-* option or a bad value is an error.
func ParseOptions(opts map[string]string) (Config, error) {
	cfg := DefaultConfig()
	var errs []error
	fail := func(k, v string, err error) { errs = append(errs, fmt.Errorf("%s=%q: %w", k, v, err)) }

	for k, v := range opts {
		if !strings.HasPrefix(k, OptionPrefix) {
			continue
		}
		var err error
		switch k {
		case "otlp-endpoint":
			cfg.Endpoint = strings.TrimSpace(v)
		case "otlp-protocol":
			cfg.Protocol, err = oneOf(v, ProtocolHTTP, ProtocolGRPC)
		case "otlp-compression":
			cfg.Compression, err = oneOf(v, "gzip", "none")
		case "otlp-headers":
			cfg.Headers, err = parseHeaders(v)
		case "otlp-insecure":
			cfg.Insecure, err = strconv.ParseBool(v)
		case "otlp-tls-ca":
			cfg.TLSCA = v
		case "otlp-tls-cert":
			cfg.TLSCert = v
		case "otlp-tls-key":
			cfg.TLSKey = v
		case "otlp-tls-skip-verify":
			cfg.TLSSkipVerify, err = strconv.ParseBool(v)
		case "otlp-timeout":
			cfg.Timeout, err = positiveDuration(v)
		case "otlp-format":
			cfg.Format, err = oneOf(v, "auto", "json", "logfmt", "raw")
		case "otlp-body":
			cfg.BodyMode, err = oneOf(v, "message", "raw")
		case "otlp-message-keys":
			cfg.MessageKeys = splitList(v)
		case "otlp-level-detection":
			cfg.LevelDetection, err = strconv.ParseBool(v)
		case "otlp-level-keys":
			cfg.LevelKeys = splitList(v)
		case "otlp-time-keys":
			cfg.TimeKeys = splitList(v)
		case "otlp-resource-keys":
			cfg.ResourceKeys, err = parseResourceKeys(v)
		case "otlp-max-line-size":
			cfg.MaxLineSize, err = parseSize(v)
		case "otlp-multiline":
			cfg.Multiline, err = oneOf(v, "go", "java", "python", "auto")
		case "otlp-multiline-start":
			cfg.MultilineStart, err = regexp.Compile(v)
		case "otlp-multiline-timeout":
			cfg.MultilineTimeout, err = positiveDuration(v)
		case "otlp-multiline-max-lines":
			cfg.MultilineMaxLines, err = positiveInt(v)
		case "otlp-queue-size":
			cfg.QueueSize, err = parseSize(v)
		case "otlp-batch-size":
			cfg.BatchSize, err = positiveInt(v)
		case "otlp-batch-max-bytes":
			cfg.BatchMaxBytes, err = parseSize(v)
		case "otlp-batch-timeout":
			cfg.BatchTimeout, err = positiveDuration(v)
		case "otlp-max-inflight":
			cfg.MaxInflight, err = positiveInt(v)
		case "otlp-retry-max-elapsed":
			cfg.RetryMaxElapsed, err = positiveDuration(v)
		case "otlp-shutdown-timeout":
			cfg.ShutdownTimeout, err = positiveDuration(v)
		default:
			err = errors.New("unknown option")
		}
		if err != nil {
			fail(k, v, err)
		}
	}

	if cfg.Endpoint == "" {
		errs = append(errs, errors.New("otlp-endpoint is required"))
	} else if err := validateEndpoint(cfg.ExportConfig); err != nil {
		fail("otlp-endpoint", cfg.Endpoint, err)
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		errs = append(errs, errors.New("otlp-tls-cert and otlp-tls-key must be set together"))
	}
	if cfg.Multiline == "" && cfg.MultilineStart != nil {
		cfg.Multiline = "regex"
	}
	return cfg, errors.Join(errs...)
}

func validateEndpoint(c ExportConfig) error {
	if c.Protocol == ProtocolGRPC {
		_, _, err := grpcTarget(c)
		return err
	}
	_, err := httpURL(c.Endpoint)
	return err
}

// httpURL checks an HTTP endpoint and adds the default /v1/logs path when it has none.
func httpURL(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("must start with http:// or https://")
	}
	if u.Host == "" {
		return "", errors.New("missing host")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/logs"
	}
	return u.String(), nil
}

// grpcTarget returns the dial target and whether to use TLS, following the OTLP exporter spec:
// http:// means plaintext, https:// means TLS, no scheme means TLS unless otlp-insecure is set.
func grpcTarget(c ExportConfig) (target string, useTLS bool, err error) {
	e := c.Endpoint
	switch {
	case strings.HasPrefix(e, "http://"):
		e, useTLS = strings.TrimPrefix(e, "http://"), false
	case strings.HasPrefix(e, "https://"):
		e, useTLS = strings.TrimPrefix(e, "https://"), true
	default:
		useTLS = !c.Insecure
	}
	e = strings.TrimSuffix(e, "/")
	if e == "" || strings.Contains(e, "/") {
		return "", false, errors.New("gRPC endpoint must be host:port, optionally with http:// or https://")
	}
	return e, useTLS, nil
}

func oneOf(v string, allowed ...string) (string, error) {
	v = strings.TrimSpace(v)
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", fmt.Errorf("must be one of %s", strings.Join(allowed, ", "))
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseHeaders reads k1=v1,k2=v2. Values are percent-decoded as in OTEL_EXPORTER_OTLP_HEADERS,
// without turning '+' into a space, so base64 tokens survive.
func parseHeaders(v string) (map[string]string, error) {
	h := map[string]string{}
	for _, kv := range splitList(v) {
		k, val, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("header %q is not key=value", kv)
		}
		dec, err := url.PathUnescape(strings.TrimSpace(val))
		if err != nil {
			return nil, fmt.Errorf("header %q: %w", k, err)
		}
		h[k] = dec
	}
	return h, nil
}

func parseResourceKeys(v string) ([]ResourceKey, error) {
	var out []ResourceKey
	for _, s := range splitList(v) {
		field, attr, ok := strings.Cut(s, ":")
		if !ok {
			attr = field
		}
		if field == "" || attr == "" {
			return nil, fmt.Errorf("bad resource key %q", s)
		}
		out = append(out, ResourceKey{Field: field, Attr: attr})
	}
	return out, nil
}

func positiveDuration(v string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err == nil && d <= 0 {
		err = errors.New("must be positive")
	}
	return d, err
}

func positiveInt(v string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err == nil && n <= 0 {
		err = errors.New("must be positive")
	}
	return n, err
}

// parseSize reads a byte size such as 1048576, 512KiB, 32MiB or 1m. Units are binary.
func parseSize(v string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(v))
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') {
		i++
	}
	if i == 0 {
		return 0, errors.New("not a size")
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, err
	}
	mult := map[string]int{
		"": 1, "b": 1,
		"k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10,
		"m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
		"g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30,
	}[strings.TrimSpace(s[i:])]
	if mult == 0 {
		return 0, fmt.Errorf("unknown unit %q", s[i:])
	}
	if n <= 0 {
		return 0, errors.New("must be positive")
	}
	return n * mult, nil
}
