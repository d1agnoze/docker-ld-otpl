package core

import (
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
)

func attrMap(attrs []Attr) map[string]any {
	m := map[string]any{}
	for _, a := range attrs {
		m[a.Key] = a.Value
	}
	return m
}

func testProcessor(t *testing.T, opts map[string]string) *Processor {
	t.Helper()
	if opts == nil {
		opts = map[string]string{}
	}
	opts["otlp-endpoint"] = "http://localhost:4318"
	cfg, err := ParseOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	return NewProcessor(&cfg, []Attr{{"service.name", "web"}, {"container.name", "web-1"}})
}

var dockerTime = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC).UnixNano()

func TestProcessJSON(t *testing.T) {
	p := testProcessor(t, map[string]string{"otlp-resource-keys": "service.name,svc:service.version"})
	line := `{"ts":"2026-12-17T09:59:59Z","level":"error","msg":"db timeout","user_id":42,"service.name":"api","svc":"1.2"}`
	r := p.Process([]byte(line), "stderr", dockerTime, false)

	if r.Body != "db timeout" {
		t.Errorf("body = %v", r.Body)
	}
	if r.SeverityNumber != plog.SeverityNumberError || r.SeverityText != "error" {
		t.Errorf("severity = %v %q", r.SeverityNumber, r.SeverityText)
	}
	if want := dockerTime - int64(time.Second); r.Time != want || r.ObservedTime != dockerTime {
		t.Errorf("time = %d observed = %d", r.Time, r.ObservedTime)
	}
	attrs := attrMap(r.Attrs)
	if len(attrs) != 2 || attrs["user_id"] != int64(42) || attrs["log.iostream"] != "stderr" {
		t.Errorf("attrs = %#v", attrs)
	}
	res := attrMap(r.Resource.Attrs)
	if res["service.name"] != "api" || res["service.version"] != "1.2" || res["container.name"] != "web-1" {
		t.Errorf("resource = %#v", res)
	}
	// The same resource fields give the same interned resource.
	r2 := p.Process([]byte(line), "stderr", dockerTime, false)
	if r2.Resource != r.Resource {
		t.Errorf("resource not interned")
	}
	// No resource field: the base resource.
	r3 := p.Process([]byte(`{"msg":"x"}`), "stdout", dockerTime, false)
	if r3.Resource != p.resources.base {
		t.Errorf("expected base resource")
	}
}

func TestProcessLogfmt(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`time=2026-12-17T10:00:00Z lvl=WARN message="disk full" path=/data`), "stdout", dockerTime, false)
	if r.Body != "disk full" || r.SeverityNumber != plog.SeverityNumberWarn || r.SeverityText != "WARN" {
		t.Errorf("record = %+v", r)
	}
	if a := attrMap(r.Attrs); a["path"] != "/data" || len(a) != 2 {
		t.Errorf("attrs = %#v", a)
	}
}

func TestProcessRawAndKeywordLevel(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`2026-12-17 10:00:00 WARN cache miss`), "stdout", dockerTime, true)
	if r.Body != "2026-12-17 10:00:00 WARN cache miss" || r.SeverityNumber != plog.SeverityNumberWarn || r.SeverityText != "WARN" {
		t.Errorf("record = %+v", r)
	}
	if r.Time != dockerTime {
		t.Errorf("raw line must keep the runtime time")
	}
	if a := attrMap(r.Attrs); a["log.truncated"] != true {
		t.Errorf("attrs = %#v", a)
	}
}

func TestProcessJSONWithoutLevelScansLine(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`{"msg":"request failed with error"}`), "stdout", dockerTime, false)
	if r.SeverityNumber != plog.SeverityNumberError {
		t.Errorf("severity = %v", r.SeverityNumber)
	}
}

func TestProcessNoLevel(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`GET /health 200`), "stderr", dockerTime, false)
	if r.SeverityNumber != plog.SeverityNumberUnspecified || r.SeverityText != "" {
		t.Errorf("stderr must not imply a level: %+v", r)
	}
}

func TestProcessLevelDetectionOff(t *testing.T) {
	p := testProcessor(t, map[string]string{"otlp-level-detection": "false"})
	r := p.Process([]byte(`{"level":"error","msg":"x"}`), "stdout", dockerTime, false)
	if r.SeverityNumber != 0 || attrMap(r.Attrs)["level"] != "error" {
		t.Errorf("record = %+v", r)
	}
}

func TestProcessBodyRaw(t *testing.T) {
	p := testProcessor(t, map[string]string{"otlp-body": "raw"})
	line := `{"level":"info","msg":"hello","k":"v"}`
	r := p.Process([]byte(line), "stdout", dockerTime, false)
	if r.Body != line {
		t.Errorf("body = %v", r.Body)
	}
	if a := attrMap(r.Attrs); a["msg"] != "hello" || a["k"] != "v" {
		t.Errorf("attrs = %#v", a)
	}
}

func TestProcessBadTimeKeepsField(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`{"msg":"x","time":"not a time"}`), "stdout", dockerTime, false)
	if r.Time != dockerTime || attrMap(r.Attrs)["time"] != "not a time" {
		t.Errorf("record = %+v", r)
	}
}

func TestProcessCaseInsensitiveLevelKey(t *testing.T) {
	p := testProcessor(t, nil)
	r := p.Process([]byte(`{"Level":"debug","msg":"x"}`), "stdout", dockerTime, false)
	if r.SeverityNumber != plog.SeverityNumberDebug {
		t.Errorf("severity = %v", r.SeverityNumber)
	}
}

func TestProcessResourceKeyFirstInConfigWins(t *testing.T) {
	p := testProcessor(t, map[string]string{"otlp-resource-keys": "service.name,svc:service.name"})
	r := p.Process([]byte(`{"msg":"x","svc":"b","service.name":"a"}`), "stdout", dockerTime, false)
	if attrMap(r.Resource.Attrs)["service.name"] != "a" {
		t.Errorf("resource = %#v", r.Resource.Attrs)
	}
	if attrMap(r.Attrs)["svc"] != "b" {
		t.Errorf("losing field must stay an attribute: %#v", r.Attrs)
	}
}

func BenchmarkProcessJSON(b *testing.B) {
	cfg := DefaultConfig()
	cfg.Endpoint = "http://x"
	p := NewProcessor(&cfg, nil)
	line := []byte(`{"ts":"2026-12-17T09:59:59.123Z","level":"info","msg":"request served","method":"GET","path":"/api/v1/items","status":200,"duration_ms":12.5,"user_id":42}`)
	b.SetBytes(int64(len(line)))
	for b.Loop() {
		p.Process(line, "stdout", dockerTime, false)
	}
}

func BenchmarkProcessLogfmt(b *testing.B) {
	cfg := DefaultConfig()
	cfg.Endpoint = "http://x"
	p := NewProcessor(&cfg, nil)
	line := []byte(`ts=2026-12-17T09:59:59.123Z level=info msg="request served" method=GET path=/api/v1/items status=200 duration_ms=12.5`)
	b.SetBytes(int64(len(line)))
	for b.Loop() {
		p.Process(line, "stdout", dockerTime, false)
	}
}

func BenchmarkProcessRaw(b *testing.B) {
	cfg := DefaultConfig()
	cfg.Endpoint = "http://x"
	p := NewProcessor(&cfg, nil)
	line := []byte(`2026-12-17 09:59:59 INFO request served GET /api/v1/items 200 12.5ms`)
	b.SetBytes(int64(len(line)))
	for b.Loop() {
		p.Process(line, "stdout", dockerTime, false)
	}
}
