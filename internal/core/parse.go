package core

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strconv"
)

const maxFlattenDepth = 5

type format int

const (
	formatRaw format = iota
	formatJSON
	formatLogfmt
)

// parse detects the format of a line and returns its fields, flattened. errJSON reports a line
// that looked like JSON but did not parse.
func parse(line []byte, mode string) (f format, attrs []Attr, errJSON bool) {
	switch mode {
	case "raw":
		return formatRaw, nil, false
	case "json":
		if a, ok := parseJSON(line); ok {
			return formatJSON, a, false
		}
		return formatRaw, nil, true
	case "logfmt":
		if a, ok := parseLogfmt(line); ok {
			return formatLogfmt, a, false
		}
		return formatRaw, nil, false
	}
	t := bytes.TrimLeft(line, " \t")
	if len(t) > 0 && t[0] == '{' {
		if a, ok := parseJSON(t); ok {
			return formatJSON, a, false
		}
		return formatRaw, nil, true
	}
	if bytes.IndexByte(line, '=') >= 0 {
		if a, ok := parseLogfmt(line); ok {
			return formatLogfmt, a, false
		}
	}
	return formatRaw, nil, false
}

// parseJSON parses a JSON object. Numbers keep their kind: integers become int64.
func parseJSON(line []byte) ([]Attr, bool) {
	t := bytes.TrimLeft(line, " \t")
	if len(t) == 0 || t[0] != '{' {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(t))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF { // trailing data
		return nil, false
	}
	return flatten("", m, 1, make([]Attr, 0, len(m))), true
}

func flatten(prefix string, m map[string]any, depth int, out []Attr) []Attr {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		switch x := v.(type) {
		case nil:
			continue // null carries nothing worth an attribute
		case map[string]any:
			if depth >= maxFlattenDepth {
				b, _ := json.Marshal(x)
				out = append(out, Attr{key, string(b)})
			} else {
				out = flatten(key, x, depth+1, out)
			}
		default:
			out = append(out, Attr{key, normalize(v)})
		}
	}
	return out
}

// normalize turns json.Number into int64 or float64, recursively.
func normalize(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case []any:
		for i := range x {
			x[i] = normalize(x[i])
		}
		return x
	case map[string]any:
		for k := range x {
			x[k] = normalize(x[k])
		}
		return x
	}
	return v
}

// parseLogfmt parses a line only if every token is key=value and there are at least two pairs,
// so prose such as "connecting to host=x failed" stays raw.
func parseLogfmt(line []byte) ([]Attr, bool) {
	var out []Attr
	i, n := 0, len(line)
	for {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		ks := i
		for i < n && line[i] > ' ' && line[i] != '=' && line[i] != '"' {
			i++
		}
		if i == ks || i >= n || line[i] != '=' {
			return nil, false
		}
		key := string(line[ks:i])
		i++ // '='
		var val string
		if i < n && line[i] == '"' {
			j, esc := i+1, false
			for ; j < n; j++ {
				if esc {
					esc = false
				} else if line[j] == '\\' {
					esc = true
				} else if line[j] == '"' {
					break
				}
			}
			if j >= n {
				return nil, false
			}
			s, err := strconv.Unquote(string(line[i : j+1]))
			if err != nil {
				return nil, false
			}
			val = s
			i = j + 1
			if i < n && line[i] != ' ' && line[i] != '\t' {
				return nil, false
			}
		} else {
			vs := i
			for i < n && line[i] > ' ' && line[i] != '"' {
				i++
			}
			if i < n && line[i] == '"' {
				return nil, false
			}
			val = string(line[vs:i])
		}
		out = append(out, Attr{key, val})
	}
	if len(out) < 2 {
		return nil, false
	}
	return out, true
}
