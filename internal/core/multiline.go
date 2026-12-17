package core

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sync"
	"time"
)

// mlRule decides whether a line continues the record being gathered. It sees every non-JSON
// line in order, so it can keep state (inside a traceback, inside a panic...).
type mlRule interface {
	cont(line []byte) bool
	reset()
}

func newRule(cfg *Config) mlRule {
	if cfg.MultilineStart != nil {
		return &regexRule{cfg.MultilineStart}
	}
	switch cfg.Multiline {
	case "java":
		return javaRule{}
	case "python":
		return &pythonRule{}
	case "go":
		return &goRule{}
	case "auto":
		return anyRule{javaRule{}, &pythonRule{}, &goRule{}}
	}
	return nil
}

// regexRule: a line that matches the regex starts a record; any other line continues it.
type regexRule struct{ re *regexp.Regexp }

func (r *regexRule) cont(line []byte) bool { return !r.re.Match(line) }
func (r *regexRule) reset()                {}

var javaCont = regexp.MustCompile(`^\s+at\s|^\s*\.\.\.\s*\d+\s+(more|common frames omitted)|^\s*Caused by:|^\s*Suppressed:`)

// javaRule: frames, "... N more", "Caused by:" and "Suppressed:" continue the record.
type javaRule struct{}

func (javaRule) cont(line []byte) bool { return javaCont.Match(line) }
func (javaRule) reset()                {}

var (
	pyTraceback = []byte("Traceback (most recent call last):")
	pyChain1    = []byte("During handling of the above exception")
	pyChain2    = []byte("The above exception was the direct cause")
)

// pythonRule follows a traceback: the header opens it, indented lines and the exception line
// continue it, and chained exceptions ("During handling of...") stay in the same record.
type pythonRule struct{ state int }

const (
	pyNone = iota
	pyFrames
	pyAfterException
	pyChained
)

func (r *pythonRule) cont(line []byte) bool {
	isTB := bytes.HasPrefix(line, pyTraceback)
	blank := len(bytes.TrimSpace(line)) == 0
	switch r.state {
	case pyFrames:
		if !blank && line[0] != ' ' && line[0] != '\t' {
			r.state = pyAfterException // the exception line ends the frames
		}
		return true
	case pyAfterException:
		switch {
		case blank:
			return true
		case bytes.HasPrefix(line, pyChain1), bytes.HasPrefix(line, pyChain2):
			r.state = pyChained
			return true
		}
	case pyChained:
		switch {
		case blank:
			return true
		case isTB:
			r.state = pyFrames
			return true
		}
	}
	r.state = pyNone
	if isTB {
		r.state = pyFrames
	}
	return false
}

func (r *pythonRule) reset() { r.state = pyNone }

var (
	goStart = regexp.MustCompile(`^(panic: |fatal error: )`)
	goCont  = regexp.MustCompile(`^(\s|$|goroutine \d+ \[|created by |\[signal |exit status \d+$|\.\.\.additional frames elided\.\.\.|[\w./*()\[\]{}-]+\(.*\)$)`)
)

// goRule follows a panic or fatal error: goroutine headers, frames and indented file lines
// continue it.
type goRule struct{ in bool }

func (r *goRule) cont(line []byte) bool {
	if goStart.Match(line) {
		if r.in { // "panic: ... [recovered]" chains stay together
			return true
		}
		r.in = true
		return false
	}
	if r.in && goCont.Match(line) {
		return true
	}
	r.in = false
	return false
}

func (r *goRule) reset() { r.in = false }

// anyRule continues a record when any of its rules does. Every rule sees every line.
type anyRule []mlRule

func (a anyRule) cont(line []byte) bool {
	c := false
	for _, r := range a {
		if r.cont(line) {
			c = true
		}
	}
	return c
}

func (a anyRule) reset() {
	for _, r := range a {
		r.reset()
	}
}

// aggregator gathers the lines of one stream into multiline records.
type aggregator struct {
	rule     mlRule
	timeout  time.Duration
	maxLines int
	maxSize  int
	stream   string
	emit     func(line []byte, stream string, t int64, truncated bool) // called with mu held
	flushed  func(reason string)

	mu        sync.Mutex
	buf       []byte
	lines     int
	first     int64
	truncated bool
	last      time.Time
	timer     *time.Timer
	closed    bool
}

func looksJSON(line []byte) bool {
	t := bytes.TrimSpace(line)
	return len(t) > 1 && t[0] == '{' && t[len(t)-1] == '}' && json.Valid(t)
}

func (a *aggregator) add(line []byte, t int64, truncated bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	if looksJSON(line) { // JSON lines are complete records: never merge them
		a.flushLocked("json")
		a.rule.reset()
		a.emit(line, a.stream, t, truncated)
		return
	}
	cont := a.rule.cont(line)
	if a.lines > 0 && !cont {
		a.flushLocked("next")
	}
	if a.lines == 0 {
		a.buf = append(a.buf[:0], line...)
		a.lines, a.first, a.truncated = 1, t, truncated
		a.last = time.Now()
		if a.timer == nil {
			a.timer = time.AfterFunc(a.timeout, a.onTimer)
		} else {
			a.timer.Reset(a.timeout)
		}
	} else {
		a.last = time.Now()
		a.truncated = a.truncated || truncated
		if room := a.maxSize - len(a.buf) - 1; room < len(line) {
			if room > 0 {
				a.buf = append(append(a.buf, '\n'), line[:room]...)
			}
			a.truncated = true
			a.flushLocked("max_size")
			return
		}
		a.buf = append(append(a.buf, '\n'), line...)
		a.lines++
	}
	if a.lines >= a.maxLines {
		a.flushLocked("max_lines")
	}
}

func (a *aggregator) onTimer() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lines == 0 || a.closed {
		return
	}
	if idle := time.Since(a.last); idle < a.timeout {
		a.timer.Reset(a.timeout - idle)
		return
	}
	a.flushLocked("timeout")
}

func (a *aggregator) flushLocked(reason string) {
	if a.lines == 0 {
		return
	}
	a.emit(a.buf, a.stream, a.first, a.truncated)
	a.lines, a.truncated = 0, false
	if cap(a.buf) > 64<<10 { // do not keep a huge buffer around after a burst
		a.buf = nil
	} else {
		a.buf = a.buf[:0]
	}
	if a.flushed != nil {
		a.flushed(reason)
	}
}

func (a *aggregator) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushLocked("close")
	a.closed = true
	if a.timer != nil {
		a.timer.Stop()
	}
}
