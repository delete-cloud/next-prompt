package main

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/engine"
)

func fuzzToken(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() < 6 {
		return fallback
	}
	return b.String()
}

// Property: sanitizeBaseURL never returns the URL's password, query values or
// fragment, whatever they are, and keeps scheme, host and path.
// Guards past leaks of URL secrets in setup output.
func FuzzSanitizeBaseURLDropsSecrets(f *testing.F) {
	f.Add("user", "topsecret", "api.example.com", "v1", "querysecret", "fragsecret")
	f.Add("", "pw0000", "localhost:8080", "", "tok123", "")
	f.Add("u", "p4ssw0rd", "127.0.0.1", "a/b/c", "", "frag01")
	f.Fuzz(func(t *testing.T, user, pass, host, path, query, frag string) {
		pass = "pw" + fuzzToken(pass, "000000")
		query = "q" + fuzzToken(query, "000000")
		frag = "f" + fuzzToken(frag, "000000")
		user = fuzzToken(user, "user")
		host = fuzzToken(host, "host")
		path = fuzzToken(path, "")
		// Secrets distinct from everything that is allowed to survive.
		for _, s := range []string{pass, query, frag} {
			if strings.Contains(host+"/"+path+user, s) {
				t.Skip()
			}
		}
		raw := "https://" + user + ":" + pass + "@" + host + ".example/" + path + "?key=" + query + "#" + frag
		got := engine.SanitizeBaseURL(raw)
		for _, s := range []string{pass, query, frag} {
			if strings.Contains(got, s) {
				t.Fatalf("sanitizeBaseURL(%q) = %q leaks %q", raw, got, s)
			}
		}
		u, err := url.Parse(got)
		if err != nil || u.Scheme != "https" || u.Host != host+".example" || u.Path != "/"+path {
			t.Fatalf("sanitizeBaseURL(%q) = %q lost scheme/host/path", raw, got)
		}
	})
}

// Property: sanitizeBaseURL is total and idempotent, and its output is never
// rejected by validateBaseURL for an http(s) input it kept.
func FuzzSanitizeBaseURLIdempotent(f *testing.F) {
	f.Add("https://user:pw@api.example.com/v1?token=x#y")
	f.Add("http://[::1]:8080/a b")
	f.Add("not a url")
	f.Add("//user:pw@host/path")
	f.Fuzz(func(t *testing.T, raw string) {
		once := engine.SanitizeBaseURL(raw)
		if twice := engine.SanitizeBaseURL(once); once != "<invalid-url>" && twice != once {
			t.Fatalf("not idempotent: %q -> %q -> %q", raw, once, twice)
		}
		if u, err := url.Parse(raw); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			if err := engine.ValidateBaseURL(once); err != nil {
				t.Fatalf("sanitizeBaseURL(%q) = %q still invalid: %v", raw, once, err)
			}
		}
	})
}

var probeSummaryShape = regexp.MustCompile(`^(HTTP [1-5][0-9]{2}|request timed out|connection refused|endpoint request failed \(run ` + "`next-prompt probe`" + ` for diagnostics\))$`)

// Property: setup's probe summary only ever prints a fixed message or an HTTP
// status, so no upstream body, URL or key can reach setup output.
func FuzzSummarizeProbeFailureClosedSet(f *testing.F) {
	f.Add("llm custom HTTP 401: invalid key sk-secret")
	f.Add("Post \"https://user:pw@api.example.com/v1?token=t\": context deadline exceeded")
	f.Add("dial tcp 127.0.0.1:1: connect: connection refused")
	f.Add("llm openai HTTP 999: nope")
	f.Add("  llm x HTTP 500: \n")
	f.Fuzz(func(t *testing.T, raw string) {
		got := summarizeProbeFailure(raw)
		if !probeSummaryShape.MatchString(got) {
			t.Fatalf("summarizeProbeFailure(%q) = %q is outside the fixed set", raw, got)
		}
	})
}
