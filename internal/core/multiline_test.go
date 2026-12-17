package core

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type collected struct {
	mu      sync.Mutex
	records []string
	reasons []string
}

func (c *collected) emit(line []byte, _ string, _ int64, _ bool) {
	c.records = append(c.records, string(line))
}

func (c *collected) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.records...)
}

func newTestAggregator(rule mlRule, c *collected) *aggregator {
	return &aggregator{
		rule: rule, timeout: time.Hour, maxLines: 500, maxSize: 1 << 20, stream: "stderr",
		emit:    func(l []byte, s string, t int64, tr bool) { c.mu.Lock(); c.emit(l, s, t, tr); c.mu.Unlock() },
		flushed: func(r string) { c.reasons = append(c.reasons, r) },
	}
}

func feed(a *aggregator, text string) {
	for _, l := range strings.Split(text, "\n") {
		a.add([]byte(l), 1, false)
	}
	a.close()
}

func TestMultilineJava(t *testing.T) {
	c := &collected{}
	feed(newTestAggregator(javaRule{}, c), `INFO starting
java.lang.IllegalStateException: boom
	at com.example.App.run(App.java:10)
	at com.example.App.main(App.java:5)
Caused by: java.io.IOException: disk
	at com.example.Disk.read(Disk.java:3)
	... 2 more
INFO next`)
	got := c.get()
	if len(got) != 3 || !strings.HasPrefix(got[1], "java.lang.IllegalStateException") || !strings.HasSuffix(got[1], "... 2 more") {
		t.Fatalf("got %q", got)
	}
}

func TestMultilinePython(t *testing.T) {
	c := &collected{}
	feed(newTestAggregator(&pythonRule{}, c), `INFO before
Traceback (most recent call last):
  File "app.py", line 3, in <module>
    main()
KeyError: 'x'

During handling of the above exception, another exception occurred:

Traceback (most recent call last):
  File "app.py", line 5, in <module>
ValueError: boom
INFO after
Traceback (most recent call last):
  File "b.py", line 1, in <module>
ZeroDivisionError: division by zero`)
	got := c.get()
	if len(got) != 4 {
		t.Fatalf("got %d records: %q", len(got), got)
	}
	if !strings.HasSuffix(got[1], "ValueError: boom") || !strings.Contains(got[1], "KeyError") {
		t.Errorf("chained traceback split: %q", got[1])
	}
	if got[2] != "INFO after" || !strings.HasPrefix(got[3], "Traceback") {
		t.Errorf("got %q", got)
	}
}

func TestMultilineGo(t *testing.T) {
	c := &collected{}
	feed(newTestAggregator(&goRule{}, c), `starting server
panic: runtime error: index out of range [3] with length 1

goroutine 1 [running]:
main.handler(...)
	/app/main.go:12 +0x1d
main.main()
	/app/main.go:20 +0x25
exit status 2
next line`)
	got := c.get()
	if len(got) != 3 || !strings.HasPrefix(got[1], "panic:") || !strings.HasSuffix(got[1], "exit status 2") {
		t.Fatalf("got %q", got)
	}
}

func TestMultilineAuto(t *testing.T) {
	c := &collected{}
	feed(newTestAggregator(anyRule{javaRule{}, &pythonRule{}, &goRule{}}, c), `a
Traceback (most recent call last):
  File "x.py", line 1
E: x
b
panic: boom

goroutine 1 [running]:
c`)
	got := c.get()
	want := []string{"a", "Traceback (most recent call last):\n  File \"x.py\", line 1\nE: x", "b", "panic: boom\n\ngoroutine 1 [running]:", "c"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
}

func TestMultilineRegexAndJSONBypass(t *testing.T) {
	c := &collected{}
	a := newTestAggregator(&regexRule{regexp.MustCompile(`^\d{4}-`)}, c)
	feed(a, `2026-01-01 first
  continued
{"msg":"json alone"}
not a start, but after json
2026-01-02 second`)
	got := c.get()
	want := []string{"2026-01-01 first\n  continued", `{"msg":"json alone"}`, "not a start, but after json", "2026-01-02 second"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
}

func TestMultilineMaxLines(t *testing.T) {
	c := &collected{}
	a := newTestAggregator(&regexRule{regexp.MustCompile(`^START`)}, c)
	a.maxLines = 3
	feed(a, "START\n1\n2\n3\n4")
	got := c.get()
	if len(got) != 2 || got[0] != "START\n1\n2" || got[1] != "3\n4" {
		t.Fatalf("got %q", got)
	}
}

func TestMultilineMaxSize(t *testing.T) {
	c := &collected{}
	var truncated bool
	a := newTestAggregator(&regexRule{regexp.MustCompile(`^START`)}, c)
	a.maxSize = 10
	a.emit = func(l []byte, _ string, _ int64, tr bool) { c.records = append(c.records, string(l)); truncated = tr }
	feed(a, "START\nabcdefgh")
	if got := c.get(); len(got) != 1 || got[0] != "START\nabcd" || !truncated {
		t.Fatalf("got %q truncated=%v", got, truncated)
	}
}

func TestMultilineTimeout(t *testing.T) {
	c := &collected{}
	a := newTestAggregator(&regexRule{regexp.MustCompile(`^START`)}, c)
	a.timeout = 50 * time.Millisecond
	a.add([]byte("START"), 1, false)
	a.add([]byte("  more"), 1, false)
	deadline := time.Now().Add(2 * time.Second)
	for len(c.get()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := c.get(); len(got) != 1 || got[0] != "START\n  more" {
		t.Fatalf("got %q", got)
	}
	a.close()
}
