package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

// leakWindow is the shortest run of API-key characters that counts as a leak.
const leakWindow = 8

// keyLeak reports a run of at least leakWindow characters of key that appears
// in msg but not in legit text, such as the body with every key redacted (a
// periodic key can leave key characters next to the redaction that belong to
// the surrounding text).
func keyLeak(key, msg string, legit ...string) string {
	for i := 0; i+leakWindow <= len(key); i++ {
		w := key[i : i+leakWindow]
		if !strings.Contains(msg, w) {
			continue
		}
		known := false
		for _, s := range legit {
			if strings.Contains(s, w) {
				known = true
				break
			}
		}
		if !known {
			return w
		}
	}
	return ""
}

func alnumKey(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Property: whatever an upstream error body contains, and wherever the API
// key sits in it, the returned error never carries leakWindow+ characters of
// the key, and a UTF-8 body gives a UTF-8 message. Extends the HTTP error
// sanitizer.
func FuzzHTTPErrorNeverLeaksAPIKey(f *testing.F) {
	key40 := "sk" + strings.Repeat("Ab3", 12) + "Zz"
	f.Add(`{"error":"bad key `, key40, `"}`)
	f.Add("", key40, "")
	f.Add(strings.Repeat("x", 300), key40, "")
	// Key straddling the bounded read (summary limit 240, read 241 bytes).
	f.Add(strings.Repeat("x", 230), key40, "")
	f.Add(strings.Repeat("x", 200), key40, "tail")
	f.Add(strings.Repeat("é", 110), key40, "")
	// A redacted key shrinks the message, pulling a later key toward the cut.
	f.Add("", key40, strings.Repeat("y", 210)+key40)

	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(body))
	}))
	f.Cleanup(server.Close)

	f.Fuzz(func(t *testing.T, prefix, rawKey, suffix string) {
		key := alnumKey(rawKey)
		if len(key) < 16 || len(key) > 200 || len(prefix) > 4096 || len(suffix) > 4096 {
			t.Skip()
		}
		body = prefix + key + suffix
		target := Target{Model: "custom:m", BaseURL: server.URL, Protocol: Chat, APIKey: key}
		_, err := Call(context.Background(), target, Request{System: "s", User: "u", MaxTokens: 8})
		if err == nil {
			t.Fatal("expected HTTP 401 error")
		}
		if w := keyLeak(key, err.Error(), strings.ReplaceAll(body, key, "\x00")); w != "" {
			t.Fatalf("error leaks API key fragment %q (prefix len %d, key len %d): %q",
				w, len(prefix), len(key), err.Error())
		}
		if utf8.ValidString(body) && !utf8.ValidString(err.Error()) {
			t.Fatalf("error splits a UTF-8 character: %q", err.Error())
		}
	})
}
