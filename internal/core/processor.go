package core

import (
	"sort"
	"strings"

	"go.opentelemetry.io/collector/pdata/plog"
)

// Processor turns one complete log line into a Record. It is safe for concurrent use.
type Processor struct {
	cfg       *Config
	resources *resources

	messageKeys  map[string]int
	levelKeys    map[string]int // lower-cased
	timeKeys     map[string]int
	resourceKeys map[string]resourceSlot

	// OnParseError is called for a line that looked like JSON but did not parse.
	OnParseError func()
}

type resourceSlot struct {
	attr string
	rank int
}

// NewProcessor builds a processor for cfg. base holds the resource attributes of the source.
func NewProcessor(cfg *Config, base []Attr) *Processor {
	p := &Processor{
		cfg:          cfg,
		resources:    newResources(base),
		messageKeys:  rankMap(cfg.MessageKeys, false),
		levelKeys:    rankMap(cfg.LevelKeys, true),
		timeKeys:     rankMap(cfg.TimeKeys, false),
		resourceKeys: map[string]resourceSlot{},
	}
	for i, k := range cfg.ResourceKeys {
		if _, dup := p.resourceKeys[k.Field]; !dup {
			p.resourceKeys[k.Field] = resourceSlot{attr: k.Attr, rank: i}
		}
	}
	return p
}

func rankMap(keys []string, lower bool) map[string]int {
	m := make(map[string]int, len(keys))
	for i, k := range keys {
		if lower {
			k = strings.ToLower(k)
		}
		if _, dup := m[k]; !dup {
			m[k] = i
		}
	}
	return m
}

// Process builds the record of a line. stream is "stdout" or "stderr"; t is when the runtime
// saw the line, in Unix nanoseconds. The line is copied: the caller may reuse it.
func (p *Processor) Process(line []byte, stream string, t int64, truncated bool) Record {
	rec := Record{Resource: p.resources.base, Time: t, ObservedTime: t}

	f, attrs, badJSON := parse(line, p.cfg.Format)
	if badJSON && p.OnParseError != nil {
		p.OnParseError()
	}

	msgIdx, levelIdx, timeIdx := -1, -1, -1
	var resIdx []int
	if f != formatRaw {
		msgRank, levelRank, timeRank := len(p.messageKeys), len(p.levelKeys), len(p.timeKeys)
		for i, a := range attrs {
			if p.cfg.BodyMode == "message" {
				if r, ok := p.messageKeys[a.Key]; ok && r < msgRank {
					msgIdx, msgRank = i, r
					continue
				}
			}
			if p.cfg.LevelDetection {
				if r, ok := p.levelKeys[strings.ToLower(a.Key)]; ok && r < levelRank {
					levelIdx, levelRank = i, r
					continue
				}
			}
			if r, ok := p.timeKeys[a.Key]; ok && r < timeRank {
				timeIdx, timeRank = i, r
				continue
			}
			if _, ok := p.resourceKeys[a.Key]; ok {
				resIdx = append(resIdx, i)
			}
		}
	}

	drop := make(map[int]bool, 4+len(resIdx))

	// Body
	if msgIdx >= 0 {
		rec.Body = attrs[msgIdx].Value
		drop[msgIdx] = true
	} else {
		rec.Body = string(line)
	}

	// Severity
	if levelIdx >= 0 {
		if sev, text, ok := levelFromValue(attrs[levelIdx].Value); ok {
			rec.SeverityNumber, rec.SeverityText = sev, text
			drop[levelIdx] = true
		}
	}
	if p.cfg.LevelDetection && rec.SeverityText == "" && rec.SeverityNumber == plog.SeverityNumberUnspecified {
		rec.SeverityNumber, rec.SeverityText = scanLevel(line)
	}

	// Timestamp
	if timeIdx >= 0 {
		if ns, ok := timeFromValue(attrs[timeIdx].Value, t); ok {
			rec.Time = ns
			drop[timeIdx] = true
		}
	}

	// Resource
	if len(resIdx) > 0 {
		extra := make([]Attr, 0, len(resIdx))
		seen := map[string]int{}
		for _, i := range resIdx {
			slot := p.resourceKeys[attrs[i].Key]
			if prev, ok := seen[slot.attr]; ok { // two fields map to one attribute: first in config wins
				if p.resourceKeys[attrs[prev].Key].rank < slot.rank {
					continue
				}
				extra = removeAttr(extra, slot.attr)
				delete(drop, prev) // the losing field stays a log attribute
			}
			seen[slot.attr] = i
			extra = append(extra, Attr{slot.attr, attrs[i].Value})
			drop[i] = true
		}
		sort.Slice(extra, func(i, j int) bool { return extra[i].Key < extra[j].Key })
		rec.Resource = p.resources.with(extra)
	}

	// Attributes
	out := make([]Attr, 0, len(attrs)-len(drop)+2)
	for i, a := range attrs {
		if !drop[i] {
			out = append(out, a)
		}
	}
	out = append(out, Attr{"log.iostream", stream})
	if truncated {
		out = append(out, Attr{"log.truncated", true})
	}
	rec.Attrs = out
	rec.estimateSize()
	return rec
}

func removeAttr(attrs []Attr, key string) []Attr {
	for i, a := range attrs {
		if a.Key == key {
			return append(attrs[:i], attrs[i+1:]...)
		}
	}
	return attrs
}
