package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func ValidateConfiguredModel(id string, cfg store.Configuration) error {
	target, err := ConfiguredTarget(id, cfg)
	if err != nil {
		return err
	}
	if strings.TrimSuffix(target.Model, ":nothink") == "" {
		return fmt.Errorf("missing model name in %q", id)
	}
	if target.Protocol != "" && !ValidProtocol(target.Protocol) {
		return fmt.Errorf("invalid protocol %q", target.Protocol)
	}
	if baseURL := EffectiveTargetBaseURL(target.Provider, target.BaseURL); baseURL != "" {
		if err := ValidateBaseURL(baseURL); err != nil {
			return err
		}
	}
	return nil
}

func ValidProtocol(proto llm.Protocol) bool {
	switch proto {
	case llm.Chat, llm.Messages, llm.Responses, llm.Gemini:
		return true
	default:
		return false
	}
}

func ValidateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid base URL (expected http:// or https:// without embedded credentials, query string, or fragment)")
	}
	return nil
}

func SanitizeBaseURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func normalizedOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else if scheme == "http" {
			port = "80"
		}
	}
	return scheme + "://" + host + ":" + port
}

func SameOrigin(a, b string) bool {
	oa, ob := normalizedOrigin(a), normalizedOrigin(b)
	return oa != "" && oa == ob
}

func EffectiveTargetBaseURL(provider, configuredBaseURL string) string {
	raw := configuredBaseURL
	if raw == "" {
		def := llm.Providers[provider]
		if def.BaseURLEnv != "" {
			raw = os.Getenv(def.BaseURLEnv)
		}
		if raw == "" {
			raw = def.BaseURL
		}
	}
	if provider == "ollama" && raw != "" && !strings.Contains(raw, "://") {
		return "http://" + raw
	}
	return raw
}

func DetectEnvAPIKey(provider string) (envName, value string) {
	def, ok := llm.Providers[provider]
	if !ok {
		return "", ""
	}
	for _, name := range def.APIKeyEnv {
		if v := os.Getenv(name); v != "" {
			return name, v
		}
	}
	return "", ""
}

func ProbeMagpieQuick(cfg store.Configuration) (string, []llm.Model) {
	target, err := ProviderTarget("magpie", cfg)
	if err != nil {
		return "", nil
	}
	defURL := llm.Providers["magpie"].BaseURL
	baseURL := EffectiveTargetBaseURL("magpie", target.BaseURL)
	if err := ValidateBaseURL(baseURL); err != nil {
		return SanitizeBaseURL(baseURL), nil
	}
	// Never auto-probe a foreign origin when URL came from env or when MAGPIE_API_KEY would be forwarded.
	if !SameOrigin(baseURL, defURL) {
		if target.BaseURL == "" {
			return SanitizeBaseURL(baseURL), nil
		}
		if target.APIKey == "" {
			if envName, _ := DetectEnvAPIKey("magpie"); envName != "" {
				return SanitizeBaseURL(baseURL), nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	target.ConnectTimeout = 800 * time.Millisecond
	items, err := llm.Models(ctx, target)
	if err != nil {
		return SanitizeBaseURL(baseURL), nil
	}
	return SanitizeBaseURL(baseURL), items
}
