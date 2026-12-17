package core

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"go.opentelemetry.io/collector/pdata/plog"
)

// Attr is one attribute. Value is a string, int64, float64, bool, []any or map[string]any.
type Attr struct {
	Key   string
	Value any
}

// Resource is an immutable, interned set of resource attributes. Records with the same
// resource share one pointer, which is how a batch is grouped into ResourceLogs.
type Resource struct {
	Attrs []Attr
}

// Record is one log record waiting to be exported.
type Record struct {
	Resource       *Resource
	Time           int64
	ObservedTime   int64
	SeverityNumber plog.SeverityNumber
	SeverityText   string
	Body           any
	Attrs          []Attr
	Size           int // estimated bytes, used for queue and batch limits
}

func (r *Record) estimateSize() {
	n := 64 + len(r.SeverityText) + valueSize(r.Body)
	for _, a := range r.Attrs {
		n += 8 + len(a.Key) + valueSize(a.Value)
	}
	r.Size = n
}

func valueSize(v any) int {
	switch x := v.(type) {
	case string:
		return len(x)
	case []any:
		n := 0
		for _, e := range x {
			n += 8 + valueSize(e)
		}
		return n
	case map[string]any:
		n := 0
		for k, e := range x {
			n += 8 + len(k) + valueSize(e)
		}
		return n
	default:
		return 8
	}
}

// resources interns the resources of one pipeline: the base resource of the container, plus
// one variant per distinct set of resource fields found in log lines.
type resources struct {
	base *Resource

	mu    sync.Mutex
	cache map[string]*Resource
}

const maxResourceVariants = 1024

func newResources(base []Attr) *resources {
	attrs := append([]Attr(nil), base...)
	sort.Slice(attrs, func(i, j int) bool { return attrs[i].Key < attrs[j].Key })
	return &resources{base: &Resource{Attrs: attrs}, cache: map[string]*Resource{}}
}

// with returns the base resource overridden by extra, interned.
func (r *resources) with(extra []Attr) *Resource {
	if len(extra) == 0 {
		return r.base
	}
	var b strings.Builder
	for _, a := range extra {
		fmt.Fprintf(&b, "%s=%v\x00", a.Key, a.Value)
	}
	key := b.String()

	r.mu.Lock()
	defer r.mu.Unlock()
	if res, ok := r.cache[key]; ok {
		return res
	}
	merged := make([]Attr, 0, len(r.base.Attrs)+len(extra))
	over := make(map[string]bool, len(extra))
	for _, a := range extra {
		over[a.Key] = true
	}
	for _, a := range r.base.Attrs {
		if !over[a.Key] {
			merged = append(merged, a)
		}
	}
	merged = append(merged, extra...)
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Key < merged[j].Key })
	res := &Resource{Attrs: merged}
	if len(r.cache) >= maxResourceVariants { // a field with unbounded values: do not grow forever
		clear(r.cache)
	}
	r.cache[key] = res
	return res
}
