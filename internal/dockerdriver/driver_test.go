package dockerdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/otlptest"
	"go.opentelemetry.io/collector/pdata/plog"
)

func TestEntryRoundTrip(t *testing.T) {
	in := logEntry{Source: "stderr", TimeNano: 1234567890, Line: []byte("hello"), Partial: true,
		HasMeta: true, Last: true, ID: "abc", Ordinal: 3}
	buf := appendEntry(nil, &in)
	buf = appendEntry(buf, &logEntry{Source: "stdout", TimeNano: 1, Line: []byte("x")})

	dec := newEntryDecoder(bytes.NewReader(buf))
	var out logEntry
	if err := dec.next(&out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("got %+v want %+v", out, in)
	}
	if err := dec.next(&out); err != nil || string(out.Line) != "x" || out.Partial {
		t.Errorf("second entry: %+v %v", out, err)
	}
	if err := dec.next(&out); err != io.EOF {
		t.Errorf("want EOF, got %v", err)
	}
}

func TestPartials(t *testing.T) {
	p := newPartials(10)
	feed := func(e logEntry) (string, bool, bool) {
		l, _, tr, ok := p.add(&e)
		return string(l), tr, ok
	}
	// Modern Docker: metadata on every piece.
	if _, _, ok := feed(logEntry{Source: "stdout", Line: []byte("abc"), Partial: true, HasMeta: true, ID: "1"}); ok {
		t.Fatal("first piece emitted")
	}
	// A line on the other stream is not affected.
	if l, _, ok := feed(logEntry{Source: "stderr", Line: []byte("err")}); !ok || l != "err" {
		t.Fatalf("stderr line: %q %v", l, ok)
	}
	if l, tr, ok := feed(logEntry{Source: "stdout", Line: []byte("def"), Partial: true, HasMeta: true, ID: "1", Last: true}); !ok || l != "abcdef" || tr {
		t.Fatalf("joined: %q %v %v", l, tr, ok)
	}
	// Old Docker: no metadata, last piece not partial. Over max size: truncated.
	feed(logEntry{Source: "stdout", Line: []byte("1234567"), Partial: true})
	if l, tr, ok := feed(logEntry{Source: "stdout", Line: []byte("89abc")}); !ok || l != "123456789a" || !tr {
		t.Fatalf("truncated: %q %v %v", l, tr, ok)
	}
}

func TestResourceAttrs(t *testing.T) {
	info := Info{
		ContainerID: "abc", ContainerName: "/proj-web-1", ContainerImageName: "registry:5000/team/web:1.4",
		ContainerLabels: map[string]string{"com.docker.compose.service": "web", "com.docker.compose.project": "proj", "team": "core"},
		ContainerEnv:    []string{"APP_ENV=prod", "SECRET=x"},
		Config:          map[string]string{"labels": "com.docker.compose.project", "labels-regex": "^te", "env": "APP_ENV"},
	}
	attrs, err := resourceAttrs(&info)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, a := range attrs {
		got[a.Key] = a.Value
	}
	want := map[string]any{
		"container.id": "abc", "container.name": "proj-web-1", "container.runtime.name": "docker",
		"container.image.name": "registry:5000/team/web", "container.image.tags": []string{"1.4"},
		"container.label.com.docker.compose.project": "proj", "container.label.team": "core",
		"container.env.APP_ENV": "prod", "service.name": "web",
	}
	delete(got, "host.name")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestSplitImage(t *testing.T) {
	tests := map[string][2]string{
		"nginx":                 {"nginx", ""},
		"nginx:1.25":            {"nginx", "1.25"},
		"localhost:5000/app":    {"localhost:5000/app", ""},
		"localhost:5000/app:v1": {"localhost:5000/app", "v1"},
		"app@sha256:abcdef":     {"app", ""},
	}
	for in, want := range tests {
		name, tags := splitImage(in)
		tag := ""
		if len(tags) > 0 {
			tag = tags[0]
		}
		if name != want[0] || tag != want[1] {
			t.Errorf("splitImage(%q) = %q %v", in, name, tags)
		}
	}
}

// fakeDocker plays Docker's side: it serves nothing, but calls the plugin API over the unix
// socket and writes log entries to a FIFO, as dockerd does.
type fakeDocker struct {
	t      testing.TB
	client *http.Client
	dir    string
}

func startPlugin(t testing.TB) (*fakeDocker, *Driver) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "otlp.sock")
	d := NewDriver()
	ln, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d.Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	return &fakeDocker{t: t, client: client, dir: dir}, d
}

func (f *fakeDocker) call(path string, req any) string {
	f.t.Helper()
	body, _ := json.Marshal(req)
	resp, err := f.client.Post("http://plugin"+path, "application/json", bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct{ Err string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.Err
}

// start creates the FIFO, opens Docker's end and calls StartLogging.
func (f *fakeDocker) start(name string, opts map[string]string) (fifoPath string, w *os.File, errMsg string) {
	f.t.Helper()
	fifoPath = filepath.Join(f.dir, name+".fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		f.t.Fatal(err)
	}
	opened := make(chan *os.File, 1)
	go func() {
		w, err := os.OpenFile(fifoPath, os.O_WRONLY, 0) // blocks until the plugin opens its end
		if err != nil {
			opened <- nil
			return
		}
		opened <- w
	}()
	errMsg = f.call("/LogDriver.StartLogging", startRequest{File: fifoPath, Info: Info{
		Config: opts, ContainerID: name + "-id", ContainerName: "/" + name, ContainerImageName: "app:1",
		ContainerLabels: map[string]string{"com.docker.compose.service": name},
	}})
	if errMsg != "" {
		// unblock the writer goroutine
		if r, err := os.OpenFile(fifoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			defer func() { _ = r.Close() }()
		}
		if w := <-opened; w != nil {
			_ = w.Close()
		}
		return fifoPath, nil, errMsg
	}
	return fifoPath, <-opened, ""
}

func (f *fakeDocker) stop(fifoPath string, w *os.File) {
	f.call("/LogDriver.StopLogging", stopRequest{File: fifoPath})
	_ = w.Close()
}

func TestPluginEndToEnd(t *testing.T) {
	sink := &otlptest.Sink{Keep: true}
	srv := httptest.NewServer(sink)
	defer srv.Close()
	docker, d := startPlugin(t)

	if got := docker.call("/LogDriver.Capabilities", struct{}{}); got != "" {
		t.Fatalf("capabilities: %q", got)
	}

	fifoPath, w, errMsg := docker.start("web", map[string]string{
		"otlp-endpoint": srv.URL, "otlp-batch-timeout": "20ms", "mode": "non-blocking",
	})
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	now := time.Now().UnixNano()
	long := strings.Repeat("y", 40000)
	var buf []byte
	buf = appendEntry(buf, &logEntry{Source: "stdout", TimeNano: now, Line: []byte(`{"level":"info","msg":"hello"}`)})
	// A long JSON line cut in 16KB pieces, as Docker does.
	full := []byte(`{"level":"error","msg":"` + long + `"}`)
	for i, off := 0, 0; off < len(full); i++ {
		end := min(off+16384, len(full))
		buf = appendEntry(buf, &logEntry{Source: "stderr", TimeNano: now, Line: full[off:end], Partial: true,
			HasMeta: true, ID: "p1", Ordinal: int32(i + 1), Last: end == len(full)})
		off = end
	}
	buf = appendEntry(buf, &logEntry{Source: "stdout", TimeNano: now, Line: []byte(`last WARN line`)})
	if _, err := w.Write(buf); err != nil {
		t.Fatal(err)
	}
	docker.stop(fifoPath, w)
	d.Shutdown()

	var bodies []string
	var sev []plog.SeverityNumber
	for _, ld := range sink.Logs() {
		lrs := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords()
		for i := 0; i < lrs.Len(); i++ {
			bodies = append(bodies, lrs.At(i).Body().AsString())
			sev = append(sev, lrs.At(i).SeverityNumber())
		}
		svc, _ := ld.ResourceLogs().At(0).Resource().Attributes().Get("service.name")
		if svc.AsString() != "web" {
			t.Errorf("service.name = %q", svc.AsString())
		}
	}
	if len(bodies) != 3 || bodies[0] != "hello" || bodies[1] != long || bodies[2] != "last WARN line" {
		t.Fatalf("bodies: %d %q...", len(bodies), fmt.Sprint(bodies)[:min(80, len(fmt.Sprint(bodies)))])
	}
	if sev[1] != plog.SeverityNumberError || sev[2] != plog.SeverityNumberWarn {
		t.Errorf("severities: %v", sev)
	}
}

func TestPluginRejectsBadOptions(t *testing.T) {
	docker, _ := startPlugin(t)
	_, _, errMsg := docker.start("bad", map[string]string{"otlp-endpoint": "http://x", "otlp-typo": "1"})
	if !strings.Contains(errMsg, "unknown option") {
		t.Fatalf("got %q", errMsg)
	}
	_, _, errMsg = docker.start("noendpoint", map[string]string{})
	if !strings.Contains(errMsg, "otlp-endpoint is required") {
		t.Fatalf("got %q", errMsg)
	}
}

// The endpoint is down: logging must start, and the container's writes must not block.
func TestPluginEndpointDown(t *testing.T) {
	docker, d := startPlugin(t)
	fifoPath, w, errMsg := docker.start("down", map[string]string{
		"otlp-endpoint": "http://127.0.0.1:1", "otlp-batch-timeout": "10ms",
		"otlp-queue-size": "64KiB", "otlp-shutdown-timeout": "100ms",
	})
	if errMsg != "" {
		t.Fatal(errMsg)
	}
	line := []byte(strings.Repeat("z", 1000))
	var buf []byte
	for i := 0; i < 2000; i++ { // ~2MB, far more than the pipe and the queue hold
		buf = appendEntry(buf, &logEntry{Source: "stdout", TimeNano: time.Now().UnixNano(), Line: line})
	}
	done := make(chan error, 1)
	go func() { _, err := w.Write(buf); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("container write blocked while the endpoint is down")
	}
	docker.stop(fifoPath, w)
	d.Shutdown()
}
