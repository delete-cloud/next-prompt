package shim

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	acpMaxInspectBytes = 2_000_000
	acpMaxIDBytes      = 4096
	acpMaxIDRawBytes   = 32768
)

func decodeACP(line []byte) store.Record {
	if len(line) > acpMaxInspectBytes {
		return nil
	}
	reader := json.NewDecoder(bytes.NewReader(line))
	reader.UseNumber()
	var message store.Record
	if reader.Decode(&message) != nil || len(bytes.TrimSpace(line[reader.InputOffset():])) != 0 {
		return nil
	}
	return message
}

func hashScalarID(prefix string, payload []byte) string {
	sum := sha256.Sum256(payload)
	return "h:" + prefix + ":" + hex.EncodeToString(sum[:])
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var out uint16
	for _, c := range b {
		out <<= 4
		switch {
		case c >= '0' && c <= '9':
			out |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			out |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			out |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return out, true
}

// hashJSONStringToken hashes the decoded UTF-8 value of a valid JSON string token without
// allocating the full string, matching hashScalarID("s", []byte(decoded)) identically.
func hashJSONStringToken(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	h := sha256.New()
	var buf [4]byte
	i := 1
	end := len(raw) - 1
	for i < end {
		if raw[i] != '\\' {
			start := i
			for i < end && raw[i] != '\\' {
				i++
			}
			_, _ = h.Write(raw[start:i])
			continue
		}
		i++
		if i >= end {
			return "", false
		}
		switch raw[i] {
		case '"', '\\', '/':
			buf[0] = raw[i]
			_, _ = h.Write(buf[:1])
			i++
		case 'b':
			buf[0] = '\b'
			_, _ = h.Write(buf[:1])
			i++
		case 'f':
			buf[0] = '\f'
			_, _ = h.Write(buf[:1])
			i++
		case 'n':
			buf[0] = '\n'
			_, _ = h.Write(buf[:1])
			i++
		case 'r':
			buf[0] = '\r'
			_, _ = h.Write(buf[:1])
			i++
		case 't':
			buf[0] = '\t'
			_, _ = h.Write(buf[:1])
			i++
		case 'u':
			if i+5 > end {
				return "", false
			}
			r1, ok := parseHex4(raw[i+1 : i+5])
			if !ok {
				return "", false
			}
			i += 5
			r := rune(r1)
			if utf16.IsSurrogate(r) {
				if i+6 <= end && raw[i] == '\\' && raw[i+1] == 'u' {
					if r2, ok := parseHex4(raw[i+2 : i+6]); ok {
						dec := utf16.DecodeRune(r, rune(r2))
						if dec != unicode.ReplacementChar {
							r = dec
							i += 6
						} else {
							r = unicode.ReplacementChar
						}
					} else {
						r = unicode.ReplacementChar
					}
				} else {
					r = unicode.ReplacementChar
				}
			}
			n := utf8.EncodeRune(buf[:], r)
			_, _ = h.Write(buf[:n])
		default:
			return "", false
		}
	}
	return "h:s:" + hex.EncodeToString(h.Sum(nil)), true
}

func marshalACPID(value any) string {
	switch v := value.(type) {
	case nil, bool, float64, int, int64:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	case string:
		if raw, err := json.Marshal(v); err == nil && len(raw) <= acpMaxIDBytes {
			return string(raw)
		}
		return hashScalarID("s", []byte(v))
	case json.Number:
		s := v.String()
		if len(s) <= acpMaxIDBytes {
			if raw, err := json.Marshal(v); err == nil && len(raw) <= acpMaxIDBytes {
				return string(raw)
			}
		}
		return hashScalarID("n", []byte(s))
	default:
		return ""
	}
}

func acpID(message store.Record) string {
	val, exists := message["id"]
	if !exists {
		return ""
	}
	return marshalACPID(val)
}

// acpIDKey canonicalizes a raw JSON "id" token using the exact same representation as acpID,
// falling back to zero-allocation streaming SHA-256 for scalar IDs above acpMaxIDBytes so
// normal and oversized frames correlate identically without allocating multi-MB IDs.
func acpIDKey(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if len(trimmed) <= acpMaxIDRawBytes {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var value any
		if dec.Decode(&value) != nil || len(bytes.TrimSpace(trimmed[dec.InputOffset():])) != 0 {
			return ""
		}
		return marshalACPID(value)
	}
	if trimmed[0] == '"' {
		key, ok := hashJSONStringToken(trimmed)
		if !ok {
			return ""
		}
		return key
	}
	if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
		return hashScalarID("n", trimmed)
	}
	return ""
}

type oversizedMeta struct {
	jsonValid        bool
	valid            bool
	hasID            bool
	idKey            string
	hasResultOrError bool
	hasResultObj     bool
	initHasNative    bool
	method           string
	msgType          string
	sessionID        string
	uuid             string
	userMessageUUIDs []string
	paramSessionID   string
	requestSubtype   string
}

type jsonByteScanner struct {
	data []byte
	pos  int
}

func (sc *jsonByteScanner) skipWS() {
	for sc.pos < len(sc.data) {
		switch sc.data[sc.pos] {
		case ' ', '\t', '\r', '\n':
			sc.pos++
		default:
			return
		}
	}
}

// readShortString advances past a JSON string literal without allocating when the raw token
// exceeds maxBytes (so multi-megabyte base64 blobs are skipped in O(n) with zero heap churn).
func (sc *jsonByteScanner) readShortString(maxBytes int) (string, bool) {
	sc.skipWS()
	if sc.pos >= len(sc.data) || sc.data[sc.pos] != '"' {
		return "", false
	}
	start := sc.pos
	sc.pos++
	for sc.pos < len(sc.data) {
		b := sc.data[sc.pos]
		sc.pos++
		if b == '\\' {
			if sc.pos >= len(sc.data) {
				return "", false
			}
			sc.pos++
			continue
		}
		if b == '"' {
			if maxBytes > 0 && sc.pos-start <= maxBytes {
				var out string
				if json.Unmarshal(sc.data[start:sc.pos], &out) != nil {
					return "", false
				}
				return out, true
			}
			return "", true
		}
	}
	return "", false
}

// skipValue skips any JSON value iteratively so deeply nested valid JSON (>512 levels, up to
// encoding/json.Valid's nesting limit) never fails metadata inspection or risks stack overflow.
func (sc *jsonByteScanner) skipValue() bool {
	var stack []byte
	for {
		sc.skipWS()
		if sc.pos >= len(sc.data) {
			return false
		}
		switch sc.data[sc.pos] {
		case '{':
			sc.pos++
			sc.skipWS()
			if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
				sc.pos++
			} else {
				stack = append(stack, '{')
				if _, ok := sc.readShortString(0); !ok {
					return false
				}
				sc.skipWS()
				if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
					return false
				}
				sc.pos++
				continue
			}
		case '[':
			sc.pos++
			sc.skipWS()
			if sc.pos < len(sc.data) && sc.data[sc.pos] == ']' {
				sc.pos++
			} else {
				stack = append(stack, '[')
				continue
			}
		case '"':
			if _, ok := sc.readShortString(0); !ok {
				return false
			}
		case 't':
			if !bytes.HasPrefix(sc.data[sc.pos:], []byte("true")) {
				return false
			}
			sc.pos += 4
		case 'f':
			if !bytes.HasPrefix(sc.data[sc.pos:], []byte("false")) {
				return false
			}
			sc.pos += 5
		case 'n':
			if !bytes.HasPrefix(sc.data[sc.pos:], []byte("null")) {
				return false
			}
			sc.pos += 4
		default:
			start := sc.pos
			for sc.pos < len(sc.data) {
				b := sc.data[sc.pos]
				if (b >= '0' && b <= '9') || b == '-' || b == '+' || b == '.' || b == 'e' || b == 'E' {
					sc.pos++
					continue
				}
				break
			}
			if sc.pos == start {
				return false
			}
		}
		for len(stack) > 0 {
			sc.skipWS()
			if sc.pos >= len(sc.data) {
				return false
			}
			top := stack[len(stack)-1]
			if top == '{' {
				if sc.data[sc.pos] == '}' {
					sc.pos++
					stack = stack[:len(stack)-1]
					continue
				}
				if sc.data[sc.pos] != ',' {
					return false
				}
				sc.pos++
				if _, ok := sc.readShortString(0); !ok {
					return false
				}
				sc.skipWS()
				if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
					return false
				}
				sc.pos++
				break
			}
			if sc.data[sc.pos] == ']' {
				sc.pos++
				stack = stack[:len(stack)-1]
				continue
			}
			if sc.data[sc.pos] != ',' {
				return false
			}
			sc.pos++
			break
		}
		if len(stack) == 0 {
			return true
		}
	}
}

func (sc *jsonByteScanner) scanSubObject(wantKey string, maxBytes int) (string, bool) {
	sc.skipWS()
	if sc.pos >= len(sc.data) {
		return "", false
	}
	if sc.data[sc.pos] != '{' {
		return "", sc.skipValue()
	}
	sc.pos++
	sc.skipWS()
	if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
		sc.pos++
		return "", true
	}
	var found string
	for {
		key, ok := sc.readShortString(256)
		if !ok {
			return "", false
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
			return "", false
		}
		sc.pos++
		if key == wantKey {
			sc.skipWS()
			if sc.pos < len(sc.data) && sc.data[sc.pos] == '"' {
				val, ok := sc.readShortString(maxBytes)
				if !ok {
					return "", false
				}
				found = val
			} else if !sc.skipValue() {
				return "", false
			}
		} else if !sc.skipValue() {
			return "", false
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) {
			return "", false
		}
		if sc.data[sc.pos] == ',' {
			sc.pos++
			continue
		}
		if sc.data[sc.pos] == '}' {
			sc.pos++
			return found, true
		}
		return "", false
	}
}

func (sc *jsonByteScanner) scanShortStringArray(maxItems, maxBytes int) ([]string, bool) {
	sc.skipWS()
	if sc.pos >= len(sc.data) {
		return nil, false
	}
	if sc.data[sc.pos] != '[' {
		return nil, sc.skipValue()
	}
	sc.pos++
	sc.skipWS()
	if sc.pos < len(sc.data) && sc.data[sc.pos] == ']' {
		sc.pos++
		return nil, true
	}
	var items []string
	for {
		sc.skipWS()
		if sc.pos < len(sc.data) && sc.data[sc.pos] == '"' && len(items) < maxItems {
			val, ok := sc.readShortString(maxBytes)
			if !ok {
				return nil, false
			}
			if val != "" {
				items = append(items, val)
			}
		} else if !sc.skipValue() {
			return nil, false
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) {
			return nil, false
		}
		if sc.data[sc.pos] == ',' {
			sc.pos++
			continue
		}
		if sc.data[sc.pos] == ']' {
			sc.pos++
			return items, true
		}
		return nil, false
	}
}

func (sc *jsonByteScanner) scanValueTruthy(depth int) (bool, bool) {
	if depth > 512 {
		return false, false
	}
	sc.skipWS()
	if sc.pos >= len(sc.data) {
		return false, false
	}
	switch sc.data[sc.pos] {
	case 'n', 'f':
		return false, sc.skipValue()
	case 't':
		return true, sc.skipValue()
	case '"':
		empty := sc.pos+1 < len(sc.data) && sc.data[sc.pos+1] == '"'
		return !empty, sc.skipValue()
	case '{':
		start := sc.pos
		sc.pos++
		sc.skipWS()
		if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
			sc.pos++
			return false, true
		}
		sc.pos = start
		return true, sc.skipValue()
	case '[':
		start := sc.pos
		sc.pos++
		sc.skipWS()
		if sc.pos < len(sc.data) && sc.data[sc.pos] == ']' {
			sc.pos++
			return false, true
		}
		sc.pos = start
		return true, sc.skipValue()
	default:
		start := sc.pos
		if !sc.skipValue() {
			return false, false
		}
		v, err := strconv.ParseFloat(string(sc.data[start:sc.pos]), 64)
		return err == nil && v != 0, true
	}
}

// scanPathTruthy walks a nested JSON object path without allocating large sibling payloads,
// reporting whether the root value was a JSON object and whether the final target was truthy.
func (sc *jsonByteScanner) scanPathTruthy(depth int, path ...string) (bool, bool, bool) {
	if depth > 512 {
		return false, false, false
	}
	sc.skipWS()
	if sc.pos >= len(sc.data) {
		return false, false, false
	}
	if sc.data[sc.pos] != '{' {
		return false, false, sc.skipValue()
	}
	sc.pos++
	sc.skipWS()
	if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
		sc.pos++
		return true, false, true
	}
	foundTruthy := false
	for {
		key, ok := sc.readShortString(256)
		if !ok {
			return false, false, false
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
			return false, false, false
		}
		sc.pos++
		if key == path[0] {
			if len(path) == 1 {
				v, ok := sc.scanValueTruthy(depth + 1)
				if !ok {
					return false, false, false
				}
				foundTruthy = v
			} else {
				_, v, ok := sc.scanPathTruthy(depth+1, path[1:]...)
				if !ok {
					return false, false, false
				}
				foundTruthy = v
			}
		} else if !sc.skipValue() {
			return false, false, false
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) {
			return false, false, false
		}
		if sc.data[sc.pos] == ',' {
			sc.pos++
			continue
		}
		if sc.data[sc.pos] == '}' {
			sc.pos++
			return true, foundTruthy, true
		}
		return false, false, false
	}
}

// inspectOversizedJSON extracts routing/invalidation metadata from an oversized JSON frame
// without allocating the frame's large payload fields.
func inspectOversizedJSON(line []byte) oversizedMeta {
	if !json.Valid(line) {
		return oversizedMeta{}
	}
	sc := jsonByteScanner{data: line}
	sc.skipWS()
	if sc.pos >= len(sc.data) || sc.data[sc.pos] != '{' {
		return oversizedMeta{jsonValid: true}
	}
	sc.pos++
	sc.skipWS()
	meta := oversizedMeta{jsonValid: true}
	if sc.pos < len(sc.data) && sc.data[sc.pos] == '}' {
		sc.pos++
		sc.skipWS()
		if sc.pos != len(sc.data) {
			return oversizedMeta{jsonValid: true}
		}
		meta.valid = true
		return meta
	}
	for {
		key, ok := sc.readShortString(256)
		if !ok {
			return oversizedMeta{jsonValid: true}
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) || sc.data[sc.pos] != ':' {
			return oversizedMeta{jsonValid: true}
		}
		sc.pos++
		switch key {
		case "id":
			sc.skipWS()
			start := sc.pos
			if !sc.skipValue() {
				return oversizedMeta{jsonValid: true}
			}
			meta.hasID = true
			meta.idKey = acpIDKey(sc.data[start:sc.pos])
		case "method", "type", "session_id", "uuid", "user_message_uuid":
			sc.skipWS()
			if sc.pos < len(sc.data) && sc.data[sc.pos] == '"' {
				val, ok := sc.readShortString(1536)
				if !ok {
					return oversizedMeta{jsonValid: true}
				}
				switch key {
				case "method":
					meta.method = val
				case "type":
					meta.msgType = val
				case "session_id":
					meta.sessionID = val
				case "uuid":
					meta.uuid = val
				case "user_message_uuid":
					if val != "" {
						meta.userMessageUUIDs = append(meta.userMessageUUIDs, val)
					}
				}
			} else if !sc.skipValue() {
				return oversizedMeta{jsonValid: true}
			}
		case "user_message_uuids":
			vals, ok := sc.scanShortStringArray(64, 1536)
			if !ok {
				return oversizedMeta{jsonValid: true}
			}
			meta.userMessageUUIDs = append(meta.userMessageUUIDs, vals...)
		case "result":
			meta.hasResultOrError = true
			isObj, hasNative, ok := sc.scanPathTruthy(1, "agentCapabilities", "_meta", "lody", "promptSuggestions")
			if !ok {
				return oversizedMeta{jsonValid: true}
			}
			meta.hasResultObj = isObj
			meta.initHasNative = hasNative
		case "error":
			meta.hasResultOrError = true
			if !sc.skipValue() {
				return oversizedMeta{jsonValid: true}
			}
		case "params":
			val, ok := sc.scanSubObject("sessionId", 1536)
			if !ok {
				return oversizedMeta{jsonValid: true}
			}
			meta.paramSessionID = val
		case "request":
			val, ok := sc.scanSubObject("subtype", 768)
			if !ok {
				return oversizedMeta{jsonValid: true}
			}
			meta.requestSubtype = val
		default:
			if !sc.skipValue() {
				return oversizedMeta{jsonValid: true}
			}
		}
		sc.skipWS()
		if sc.pos >= len(sc.data) {
			return oversizedMeta{jsonValid: true}
		}
		if sc.data[sc.pos] == ',' {
			sc.pos++
			continue
		}
		if sc.data[sc.pos] == '}' {
			sc.pos++
			sc.skipWS()
			if sc.pos != len(sc.data) {
				return oversizedMeta{jsonValid: true}
			}
			meta.valid = true
			return meta
		}
		return oversizedMeta{jsonValid: true}
	}
}
