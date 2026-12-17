package core

import (
	"math"
	"strings"

	"go.opentelemetry.io/collector/pdata/plog"
)

var levelNames = map[string]plog.SeverityNumber{
	"trace": plog.SeverityNumberTrace, "trc": plog.SeverityNumberTrace,
	"debug": plog.SeverityNumberDebug, "dbg": plog.SeverityNumberDebug,
	"info": plog.SeverityNumberInfo, "inf": plog.SeverityNumberInfo,
	"information": plog.SeverityNumberInfo, "informational": plog.SeverityNumberInfo,
	"notice": plog.SeverityNumberInfo2,
	"warn":   plog.SeverityNumberWarn, "warning": plog.SeverityNumberWarn, "wrn": plog.SeverityNumberWarn,
	"error": plog.SeverityNumberError, "err": plog.SeverityNumberError, "eror": plog.SeverityNumberError,
	"fatal": plog.SeverityNumberFatal, "ftl": plog.SeverityNumberFatal, "panic": plog.SeverityNumberFatal,
	"dpanic": plog.SeverityNumberFatal, "crit": plog.SeverityNumberFatal, "critical": plog.SeverityNumberFatal,
	"alert": plog.SeverityNumberFatal, "emerg": plog.SeverityNumberFatal, "emergency": plog.SeverityNumberFatal,
}

// levelFromValue reads the value of a level field: a name, or a pino/bunyan number.
// ok is false when the value cannot be a level at all (a map, a bool...).
func levelFromValue(v any) (sev plog.SeverityNumber, text string, ok bool) {
	switch x := v.(type) {
	case string:
		return levelNames[strings.ToLower(strings.TrimSpace(x))], x, true
	case int64:
		return pinoLevel(float64(x))
	case float64:
		return pinoLevel(x)
	}
	return 0, "", false
}

// pinoLevel maps 10 trace, 20 debug, 30 info, 40 warn, 50 error, 60 fatal.
func pinoLevel(n float64) (plog.SeverityNumber, string, bool) {
	if n <= 0 || n > 100 || math.IsNaN(n) {
		return 0, "", false
	}
	switch {
	case n <= 10:
		return plog.SeverityNumberTrace, "trace", true
	case n <= 20:
		return plog.SeverityNumberDebug, "debug", true
	case n <= 30:
		return plog.SeverityNumberInfo, "info", true
	case n <= 40:
		return plog.SeverityNumberWarn, "warn", true
	case n <= 50:
		return plog.SeverityNumberError, "error", true
	default:
		return plog.SeverityNumberFatal, "fatal", true
	}
}

const levelScanBytes = 1024

// keywordRank orders the keywords found in plain text: the highest rank wins.
var keywordRank = map[string]int{
	"trace": 1, "debug": 2, "info": 3, "warn": 4, "warning": 4, "error": 5, "err": 5,
	"fatal": 6, "panic": 6, "critical": 6, "crit": 6,
}

var rankSeverity = [...]plog.SeverityNumber{
	0, plog.SeverityNumberTrace, plog.SeverityNumberDebug, plog.SeverityNumberInfo,
	plog.SeverityNumberWarn, plog.SeverityNumberError, plog.SeverityNumberFatal,
}

// scanLevel looks for level keywords as whole words, case-insensitive, in the first 1KB.
// The text keeps the case it was written in.
func scanLevel(line []byte) (plog.SeverityNumber, string) {
	if len(line) > levelScanBytes {
		line = line[:levelScanBytes]
	}
	best, bestText := 0, ""
	var lower [8]byte
	for i, n := 0, len(line); i < n; {
		for i < n && !isWordByte(line[i]) {
			i++
		}
		s := i
		for i < n && isWordByte(line[i]) {
			i++
		}
		w := line[s:i]
		if len(w) < 3 || len(w) > len(lower) {
			continue
		}
		for j, c := range w {
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			lower[j] = c
		}
		if r := keywordRank[string(lower[:len(w)])]; r > best {
			best, bestText = r, string(w)
			if best == 6 {
				break
			}
		}
	}
	return rankSeverity[best], bestText
}

func isWordByte(c byte) bool {
	return c == '_' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
