package core

import (
	"strconv"
	"testing"
	"time"
)

func TestTimeFromValue(t *testing.T) {
	ref := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	refNs := ref.UnixNano()
	at := func(d time.Duration) int64 { return ref.Add(d).UnixNano() }

	tests := []struct {
		name string
		v    any
		want int64
		ok   bool
	}{
		{"rfc3339", "2026-12-17T09:59:00Z", at(-time.Minute), true},
		{"rfc3339nano offset", "2026-12-17T17:00:00.5+07:00", at(500 * time.Millisecond), true},
		{"space utc", "2026-12-17 09:00:00", at(-time.Hour), true},
		{"space frac", "2026-12-17 09:00:00.250", at(-time.Hour + 250*time.Millisecond), true},
		{"python comma", "2026-12-17 09:00:00,250", at(-time.Hour + 250*time.Millisecond), true},
		{"no zone T", "2026-12-17T09:00:00", at(-time.Hour), true},
		{"epoch s", ref.Unix(), refNs, true},
		{"epoch s float", float64(ref.Unix()) + 0.5, at(500 * time.Millisecond), true},
		{"epoch ms", ref.UnixMilli(), refNs, true},
		{"epoch us", ref.UnixMicro(), refNs, true},
		{"epoch ns", refNs, refNs, true},
		{"epoch string", strconv.FormatInt(ref.Unix(), 10), refNs, true},
		{"too old", "2026-12-15T10:00:00Z", 0, false},
		{"future", ref.Add(25 * time.Hour).Unix(), 0, false},
		{"garbage", "yesterday", 0, false},
		{"bool", true, 0, false},
	}
	for _, tt := range tests {
		got, ok := timeFromValue(tt.v, refNs)
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("%s: timeFromValue(%v) = %v %v, want %v %v", tt.name, tt.v, time.Unix(0, got).UTC(), ok, time.Unix(0, tt.want).UTC(), tt.ok)
		}
	}
}
