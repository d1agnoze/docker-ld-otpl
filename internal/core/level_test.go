package core

import (
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
)

func TestLevelFromValue(t *testing.T) {
	tests := []struct {
		v    any
		sev  plog.SeverityNumber
		text string
		ok   bool
	}{
		{"INFO", plog.SeverityNumberInfo, "INFO", true},
		{"Warning", plog.SeverityNumberWarn, "Warning", true},
		{"err", plog.SeverityNumberError, "err", true},
		{"critical", plog.SeverityNumberFatal, "critical", true},
		{"verbose", plog.SeverityNumberUnspecified, "verbose", true}, // unknown name kept as text
		{int64(30), plog.SeverityNumberInfo, "info", true},
		{int64(50), plog.SeverityNumberError, "error", true},
		{float64(60), plog.SeverityNumberFatal, "fatal", true},
		{int64(10), plog.SeverityNumberTrace, "trace", true},
		{int64(500), 0, "", false},
		{true, 0, "", false},
	}
	for _, tt := range tests {
		sev, text, ok := levelFromValue(tt.v)
		if sev != tt.sev || text != tt.text || ok != tt.ok {
			t.Errorf("levelFromValue(%v) = %v %q %v, want %v %q %v", tt.v, sev, text, ok, tt.sev, tt.text, tt.ok)
		}
	}
}

func TestScanLevel(t *testing.T) {
	tests := []struct {
		line string
		sev  plog.SeverityNumber
		text string
	}{
		{"2024-01-01 ERROR something broke", plog.SeverityNumberError, "ERROR"},
		{"[WARN] disk almost full", plog.SeverityNumberWarn, "WARN"},
		{"info: started; error: none", plog.SeverityNumberError, "error"}, // highest wins
		{"processed 0 errors", plog.SeverityNumberUnspecified, ""},        // whole words only
		{"error_count=3", plog.SeverityNumberUnspecified, ""},
		{"panic: runtime error", plog.SeverityNumberFatal, "panic"},
		{"debugger attached", plog.SeverityNumberUnspecified, ""},
		{"GET /health 200", plog.SeverityNumberUnspecified, ""},
		{"Debug mode on", plog.SeverityNumberDebug, "Debug"},
	}
	for _, tt := range tests {
		sev, text := scanLevel([]byte(tt.line))
		if sev != tt.sev || text != tt.text {
			t.Errorf("scanLevel(%q) = %v %q, want %v %q", tt.line, sev, text, tt.sev, tt.text)
		}
	}
}

func TestScanLevelOnlyFirstKB(t *testing.T) {
	line := strings.Repeat("x ", 600) + "ERROR"
	if sev, _ := scanLevel([]byte(line)); sev != plog.SeverityNumberUnspecified {
		t.Errorf("keyword past 1KB was found")
	}
}
