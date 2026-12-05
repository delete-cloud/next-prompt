package main

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
)

func (a app) last(maxAge float64, source string, asJSON bool) (int, error) {
	pred, stop, err := a.latestSuggestion(maxAge, source)
	if pred == nil || err != nil {
		return 1, err
	}
	if asJSON {
		err := writeJSON(os.Stdout, record{"text": pred["text"], "source": pred["source"], "sid": pred["sid"],
			"cwd": stop["cwd"], "age_s": int(timestamp(time.Now()) - number(pred["ts"], 0))})
		return 0, err
	}
	fmt.Println(str(pred["text"]))
	return 0, nil
}

func pythonRepr(s string) string {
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
