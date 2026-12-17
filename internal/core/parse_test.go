package core

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseDetect(t *testing.T) {
	tests := []struct {
		line    string
		want    format
		badJSON bool
	}{
		{`{"level":"info","msg":"hi"}`, formatJSON, false},
		{`  {"a":1}`, formatJSON, false},
		{`{"a":1} trailing`, formatRaw, true},
		{`{not json`, formatRaw, true},
		{`[1,2,3]`, formatRaw, false},
		{`level=info msg="hello world"`, formatLogfmt, false},
		{`level=info`, formatRaw, false},                      // one pair is not enough
		{`connecting to host=x failed`, formatRaw, false},     // prose
		{`level=info msg="unterminated`, formatRaw, false},    // bad quote
		{`a=1 b=2 c`, formatRaw, false},                       // bare key
		{`url=http://x/?a=b status=200`, formatLogfmt, false}, // '=' inside a bare value
		{`plain text line`, formatRaw, false},
		{``, formatRaw, false},
	}
	for _, tt := range tests {
		f, _, bad := parse([]byte(tt.line), "auto")
		if f != tt.want || bad != tt.badJSON {
			t.Errorf("parse(%q) = %v bad=%v, want %v bad=%v", tt.line, f, bad, tt.want, tt.badJSON)
		}
	}
}

func TestParseForcedFormat(t *testing.T) {
	if f, _, _ := parse([]byte(`a=1 b=2`), "json"); f != formatRaw {
		t.Errorf("json mode parsed logfmt")
	}
	if f, _, _ := parse([]byte(`{"a":1}`), "logfmt"); f != formatRaw {
		t.Errorf("logfmt mode parsed json")
	}
	if f, _, _ := parse([]byte(`{"a":1}`), "raw"); f != formatRaw {
		t.Errorf("raw mode parsed")
	}
}

func TestParseJSONFlattenAndTypes(t *testing.T) {
	line := `{"b":true,"a":{"x":1,"y":{"z":"deep"}},"n":1.5,"big":9007199254740993,"nil":null,"arr":[1,"two",{"k":3}]}`
	_, attrs, _ := parse([]byte(line), "auto")
	got := map[string]any{}
	for _, a := range attrs {
		got[a.Key] = a.Value
	}
	want := map[string]any{
		"a.x":   int64(1),
		"a.y.z": "deep",
		"arr":   []any{int64(1), "two", map[string]any{"k": int64(3)}},
		"b":     true,
		"big":   int64(9007199254740993),
		"n":     1.5,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseJSONDepthLimit(t *testing.T) {
	line := `{"l1":{"l2":{"l3":{"l4":{"l5":{"l6":"x"}}}}}}`
	_, attrs, _ := parse([]byte(line), "auto")
	if len(attrs) != 1 || attrs[0].Key != "l1.l2.l3.l4.l5" || attrs[0].Value != `{"l6":"x"}` {
		t.Errorf("got %#v", attrs)
	}
}

func TestParseLogfmtValues(t *testing.T) {
	_, attrs, _ := parse([]byte(`level=warn msg="a \"quoted\" word" empty= path=/a/b`), "auto")
	want := []Attr{{"level", "warn"}, {"msg", `a "quoted" word`}, {"empty", ""}, {"path", "/a/b"}}
	if !reflect.DeepEqual(attrs, want) {
		t.Errorf("got %#v", attrs)
	}
}

func TestParseLogfmtLongLine(t *testing.T) {
	line := "a=1 b=" + strings.Repeat("x", 100000)
	if f, _, _ := parse([]byte(line), "auto"); f != formatLogfmt {
		t.Errorf("long logfmt not parsed")
	}
}
