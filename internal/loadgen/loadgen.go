// Package loadgen writes the log lines used by the E2E tests and benchmarks.
package loadgen

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"
)

// MixedRecords is how many records one mixed round gives when the driver runs with
// otlp-multiline=auto and otlp-resource-keys=service.name:
//
//	Info json (service.name=api)   Warn logfmt   Error raw   Unspecified java stack (multiline)
//	Unspecified python traceback (multiline)   Fatal go panic (multiline)
//	Debug 50000-byte JSON line (Docker cuts it in 16KB pieces)   Error pino level 50
const MixedRecords = 8

// MixedSeverity is the severity count of one mixed round, by plog.SeverityNumber name.
var MixedSeverity = map[string]int{"Info": 1, "Warn": 1, "Error": 2, "Unspecified": 2, "Fatal": 1, "Debug": 1}

// MixedMultiline and MixedWithTime are the multiline records and the records carrying their
// own timestamp in one mixed round.
const (
	MixedMultiline = 3
	MixedWithTime  = 2
	MixedLongLine  = 50000
)

// Write writes count lines (json, logfmt, raw) or count rounds (mixed), at rate lines/s or as
// fast as possible when rate is 0.
func Write(stdout, stderr io.Writer, mode string, count, rate int) error {
	out := bufio.NewWriterSize(stdout, 256<<10)
	errOut := bufio.NewWriterSize(stderr, 64<<10)

	var tick <-chan time.Time
	if rate > 0 {
		t := time.NewTicker(time.Second / time.Duration(rate))
		defer t.Stop()
		tick = t.C
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	long := strings.Repeat("x", MixedLongLine)
	for i := 0; i < count; i++ {
		if tick != nil {
			<-tick
			ts = time.Now().UTC().Format(time.RFC3339Nano)
		} else if i%1000 == 0 {
			ts = time.Now().UTC().Format(time.RFC3339Nano)
		}
		// Write errors stick to the bufio.Writer and come back from Flush.
		switch mode {
		case "json":
			_, _ = fmt.Fprintf(out, `{"ts":%q,"level":"info","msg":"request served","method":"GET","path":"/api/v1/items","status":200,"duration_ms":12.5,"i":%d}`+"\n", ts, i)
		case "logfmt":
			_, _ = fmt.Fprintf(out, "ts=%s level=info msg=\"request served\" method=GET path=/api/v1/items status=200 i=%d\n", ts, i)
		case "raw":
			_, _ = fmt.Fprintf(out, "%s INFO request served GET /api/v1/items 200 i=%d\n", ts, i)
		case "mixed":
			ts = time.Now().UTC().Format(time.RFC3339Nano)
			_, _ = fmt.Fprintf(out, `{"ts":%q,"level":"info","msg":"json line","service.name":"api","i":%d}`+"\n", ts, i)
			_, _ = fmt.Fprintf(out, "ts=%s level=warn msg=\"logfmt line\" user=bob i=%d\n", ts, i)
			_, _ = fmt.Fprintf(out, "plain ERROR line %d\n", i)
			_, _ = fmt.Fprint(errOut, "java.lang.IllegalStateException: boom\n\tat com.example.App.run(App.java:10)\n\tat com.example.App.main(App.java:5)\nCaused by: java.io.IOException: disk\n\t... 2 more\n")
			_, _ = fmt.Fprint(errOut, "Traceback (most recent call last):\n  File \"app.py\", line 3, in <module>\n    main()\nKeyError: 'x'\n")
			_, _ = fmt.Fprint(errOut, "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n\t/app/main.go:20 +0x25\n")
			_, _ = fmt.Fprintf(out, `{"level":"debug","msg":"%s"}`+"\n", long)
			_, _ = fmt.Fprintf(out, `{"level":50,"msg":"pino %d"}`+"\n", i)
		default:
			return fmt.Errorf("unknown mode %q", mode)
		}
		// A rate-limited run must reach the driver line by line, or latency measures this
		// buffer; a mixed round goes out whole so its records stay together.
		if tick != nil || mode == "mixed" {
			if err := out.Flush(); err != nil {
				return err
			}
			if err := errOut.Flush(); err != nil {
				return err
			}
		}
	}
	if err := out.Flush(); err != nil {
		return err
	}
	return errOut.Flush()
}
