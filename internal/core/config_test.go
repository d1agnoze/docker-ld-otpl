package core

import (
	"strings"
	"testing"
	"time"
)

func TestParseOptionsDefaults(t *testing.T) {
	cfg, err := ParseOptions(map[string]string{"otlp-endpoint": "http://collector:4318", "mode": "non-blocking", "labels": "a"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Protocol != ProtocolHTTP || cfg.Compression != "gzip" || cfg.BatchSize != 1000 ||
		cfg.QueueSize != 32<<20 || cfg.BatchTimeout != time.Second || cfg.Multiline != "" {
		t.Errorf("defaults: %+v", cfg)
	}
}

func TestParseOptionsAll(t *testing.T) {
	cfg, err := ParseOptions(map[string]string{
		"otlp-endpoint":          "collector:4317",
		"otlp-protocol":          "grpc",
		"otlp-insecure":          "true",
		"otlp-headers":           "Authorization=Basic dXNlcjpwYXNz==,X-Greptime-DB-Name=public,X-Enc=a%2Cb",
		"otlp-resource-keys":     "service.name, svc:service.version",
		"otlp-queue-size":        "8MiB",
		"otlp-batch-max-bytes":   "512k",
		"otlp-multiline-start":   `^\d{4}-`,
		"otlp-retry-max-elapsed": "1m",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Headers["Authorization"] != "Basic dXNlcjpwYXNz==" || cfg.Headers["X-Enc"] != "a,b" {
		t.Errorf("headers: %#v", cfg.Headers)
	}
	if len(cfg.ResourceKeys) != 2 || cfg.ResourceKeys[1] != (ResourceKey{"svc", "service.version"}) {
		t.Errorf("resource keys: %#v", cfg.ResourceKeys)
	}
	if cfg.QueueSize != 8<<20 || cfg.BatchMaxBytes != 512<<10 || cfg.Multiline != "regex" {
		t.Errorf("cfg: %+v", cfg)
	}
}

func TestParseOptionsErrors(t *testing.T) {
	tests := []struct {
		opts map[string]string
		want string
	}{
		{map[string]string{}, "otlp-endpoint is required"},
		{map[string]string{"otlp-endpoint": "collector:4318"}, "must start with http"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-typo": "1"}, "unknown option"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-protocol": "http/json"}, "must be one of"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-multiline-start": "("}, "otlp-multiline-start"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-queue-size": "12XB"}, "unknown unit"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-batch-size": "0"}, "must be positive"},
		{map[string]string{"otlp-endpoint": "http://x", "otlp-tls-cert": "/a"}, "set together"},
		{map[string]string{"otlp-endpoint": "http://x/a", "otlp-protocol": "grpc"}, "host:port"},
	}
	for _, tt := range tests {
		_, err := ParseOptions(tt.opts)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseOptions(%v) = %v, want %q", tt.opts, err, tt.want)
		}
	}
}

func TestHTTPURL(t *testing.T) {
	tests := map[string]string{
		"http://c:4318":                        "http://c:4318/v1/logs",
		"http://c:4318/":                       "http://c:4318/v1/logs",
		"https://loki/otlp/v1/logs":            "https://loki/otlp/v1/logs",
		"http://greptime:4000/v1/otlp/v1/logs": "http://greptime:4000/v1/otlp/v1/logs",
	}
	for in, want := range tests {
		if got, err := httpURL(in); err != nil || got != want {
			t.Errorf("httpURL(%q) = %q %v, want %q", in, got, err, want)
		}
	}
}

func TestGRPCTarget(t *testing.T) {
	tests := []struct {
		endpoint string
		insecure bool
		target   string
		tls      bool
	}{
		{"collector:4317", false, "collector:4317", true},
		{"collector:4317", true, "collector:4317", false},
		{"http://collector:4317", false, "collector:4317", false},
		{"https://collector:4317/", true, "collector:4317", true},
	}
	for _, tt := range tests {
		target, useTLS, err := grpcTarget(ExportConfig{Endpoint: tt.endpoint, Insecure: tt.insecure})
		if err != nil || target != tt.target || useTLS != tt.tls {
			t.Errorf("grpcTarget(%q, %v) = %q %v %v", tt.endpoint, tt.insecure, target, useTLS, err)
		}
	}
}
