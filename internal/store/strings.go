package store

import (
	"fmt"
	"strings"
	"unicode"
)

func IsSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

func Trim(s string) string { return strings.TrimFunc(s, IsSpace) }

func RunePrefix(s string, count int) string {
	for pos := range s {
		if count == 0 {
			return s[:pos]
		}
		count--
	}
	return s
}

func HasPrefix(s string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func DedupeStrings(items []string) []string {
	if len(items) <= 1 {
		return items
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func PythonRepr(s string) string {
	quote := '\''
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var result strings.Builder
	result.WriteRune(quote)
	for _, r := range s {
		switch r {
		case quote, '\\':
			result.WriteRune('\\')
			result.WriteRune(r)
		case '\n':
			result.WriteString("\\n")
		case '\r':
			result.WriteString("\\r")
		case '\t':
			result.WriteString("\\t")
		default:
			switch {
			case unicode.IsPrint(r):
				result.WriteRune(r)
			case r <= 0xff:
				fmt.Fprintf(&result, "\\x%02x", r)
			case r <= 0xffff:
				fmt.Fprintf(&result, "\\u%04x", r)
			default:
				fmt.Fprintf(&result, "\\U%08x", r)
			}
		}
	}
	result.WriteRune(quote)
	return result.String()
}

func CommaList(value string) []string {
	var ids []string
	for _, item := range strings.Split(value, ",") {
		if item = Trim(item); item != "" {
			ids = append(ids, item)
		}
	}
	return ids
}

func Optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}
