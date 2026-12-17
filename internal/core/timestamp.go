package core

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// maxClockSkew bounds how far a timestamp found in a line may be from the runtime's clock.
const maxClockSkew = 24 * time.Hour

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05,999999999",
}

// timeFromValue reads a timestamp field. It returns false when the value does not parse or is
// more than a day away from ref, the time the runtime saw the line.
func timeFromValue(v any, ref int64) (int64, bool) {
	var ns int64
	var ok bool
	switch x := v.(type) {
	case string:
		ns, ok = parseTimeString(x)
	case int64:
		ns, ok = epochInt(x)
	case float64:
		ns, ok = epochFloat(x)
	}
	if !ok {
		return 0, false
	}
	if d := time.Duration(ns - ref); d > maxClockSkew || d < -maxClockSkew {
		return 0, false
	}
	return ns, true
}

func parseTimeString(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 10 && s[4] == '-' {
		for _, layout := range timeLayouts {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UnixNano(), true
			}
		}
		return 0, false
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return epochInt(i)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return epochFloat(f)
	}
	return 0, false
}

// epochInt guesses the unit from the magnitude: seconds, milliseconds, microseconds or nanoseconds.
func epochInt(n int64) (int64, bool) {
	switch {
	case n <= 0:
		return 0, false
	case n < 1e11:
		return n * 1e9, true
	case n < 1e14:
		return n * 1e6, true
	case n < 1e17:
		return n * 1e3, true
	default:
		return n, true
	}
}

func epochFloat(f float64) (int64, bool) {
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	switch {
	case f < 1e11:
		return int64(f * 1e9), true
	case f < 1e14:
		return int64(f * 1e6), true
	case f < 1e17:
		return int64(f * 1e3), true
	case f < 9.2e18:
		return int64(f), true
	}
	return 0, false
}
