package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type Record = map[string]any

type Configuration = map[string]json.RawMessage

func Number(v any, fallback float64) float64 {
	if n, ok := v.(float64); ok {
		return n
	}
	return fallback
}

func Str(v any) string {
	s, _ := v.(string)
	return s
}

func Object(v any) Record {
	r, _ := v.(map[string]any)
	return r
}

func List(v any) []any {
	values, _ := v.([]any)
	return values
}

func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func Pick(r Record, names ...string) any {
	for _, name := range names {
		v := r[name]
		switch x := v.(type) {
		case nil:
			continue
		case string:
			if x == "" {
				continue
			}
		case []any:
			if len(x) == 0 {
				continue
			}
		case map[string]any:
			if len(x) == 0 {
				continue
			}
		}
		return v
	}
	return nil
}

func StringOr(v any, fallback string) string {
	if Truthy(v) {
		return fmt.Sprint(v)
	}
	return fallback
}

func CopyRecord(r Record) Record {
	out := make(Record, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

func JSONLine(v any) ([]byte, error) {
	var raw bytes.Buffer
	encoder := json.NewEncoder(&raw)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	// Match json.dumps default separators without changing literal string content.
	var line bytes.Buffer
	var quoted, escaped bool
	for _, b := range raw.Bytes() {
		line.WriteByte(b)
		if quoted {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				quoted = false
			}
		} else if b == '"' {
			quoted = true
		} else if b == ',' || b == ':' {
			line.WriteByte(' ')
		}
	}
	return line.Bytes(), nil
}

func WriteJSON(w io.Writer, v any) error {
	line, err := JSONLine(v)
	if err != nil {
		return err
	}
	_, err = w.Write(line)
	return err
}
