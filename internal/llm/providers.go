// Package llm provides non-streaming calls to text generation APIs.
package llm

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

type Protocol string

const (
	Messages  Protocol = "messages"
	Chat      Protocol = "chat"
	Responses Protocol = "responses"
	Gemini    Protocol = "gemini"
)

type Provider struct {
	Protocol      Protocol
	BaseURL       string
	BaseURLEnv    string
	APIKeyEnv     []string
	DefaultAPIKey string
}

// Providers lists the built-in defaults. Treat the table as read-only.
var Providers = map[string]Provider{
	"openai":     {Protocol: Chat, BaseURL: "https://api.openai.com", BaseURLEnv: "OPENAI_BASE_URL", APIKeyEnv: []string{"OPENAI_API_KEY"}},
	"anthropic":  {Protocol: Messages, BaseURL: "https://api.anthropic.com", BaseURLEnv: "ANTHROPIC_BASE_URL", APIKeyEnv: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}},
	"google":     {Protocol: Gemini, BaseURL: "https://generativelanguage.googleapis.com", BaseURLEnv: "GEMINI_BASE_URL", APIKeyEnv: []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}},
	"deepseek":   {Protocol: Chat, BaseURL: "https://api.deepseek.com", BaseURLEnv: "DEEPSEEK_BASE_URL", APIKeyEnv: []string{"DEEPSEEK_API_KEY"}},
	"openrouter": {Protocol: Chat, BaseURL: "https://openrouter.ai/api/v1", BaseURLEnv: "OPENROUTER_BASE_URL", APIKeyEnv: []string{"OPENROUTER_API_KEY"}},
	"moonshot":   {Protocol: Chat, BaseURL: "https://api.moonshot.ai", BaseURLEnv: "MOONSHOT_BASE_URL", APIKeyEnv: []string{"MOONSHOT_API_KEY"}},
	"zai":        {Protocol: Chat, BaseURL: "https://api.z.ai/api/paas/v4", BaseURLEnv: "ZAI_BASE_URL", APIKeyEnv: []string{"ZAI_API_KEY", "ZHIPU_API_KEY"}},
	"magpie":     {Protocol: Chat, BaseURL: "http://127.0.0.1:3425", BaseURLEnv: "MAGPIE_BASE_URL", APIKeyEnv: []string{"MAGPIE_API_KEY"}, DefaultAPIKey: "magpie"},
	"ollama":     {Protocol: Chat, BaseURL: "http://127.0.0.1:11434", BaseURLEnv: "OLLAMA_HOST", APIKeyEnv: []string{"OLLAMA_API_KEY"}},
	"custom":     {},
}

// Target accepts a provider:model[:nothink] reference in Model. With Provider
// set explicitly, Model is the provider's own ID with the same optional suffix.
// Explicit endpoint and credential values take precedence over the environment.
type Target struct {
	Provider string
	Model    string
	Protocol Protocol
	BaseURL  string
	APIKey   string
	DualAuth bool
	// ConnectTimeout optionally bounds dialing a new connection.
	ConnectTimeout time.Duration
}

// Resolve normalizes target's provider, protocol, base URL, and credentials,
// enforcing origin binding between saved/ambient credentials and endpoint origins.
func Resolve(t Target) (Target, *url.URL, bool, error) {
	return resolve(t)
}

func normalizedURLOrigin(u *url.URL) string {
	if u == nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + ":" + port
}

func sameOriginURL(u *url.URL, ref string) bool {
	if u == nil || ref == "" {
		return false
	}
	refURL, err := url.Parse(ref)
	if err != nil || refURL.Host == "" {
		return false
	}
	oa, ob := normalizedURLOrigin(u), normalizedURLOrigin(refURL)
	return oa != "" && oa == ob
}

func resolve(t Target) (Target, *url.URL, bool, error) {
	model, noThink := strings.CutSuffix(t.Model, ":nothink")
	t.Model = model
	if t.Provider == "" {
		t.Provider, t.Model, _ = strings.Cut(model, ":")
	}
	provider, ok := Providers[t.Provider]
	if !ok {
		return t, nil, false, fmt.Errorf("llm: unknown provider %q", t.Provider)
	}
	if t.Protocol == "" {
		t.Protocol = provider.Protocol
	}
	switch t.Protocol {
	case Messages, Chat, Responses, Gemini:
	default:
		return t, nil, false, fmt.Errorf("llm: invalid protocol %q for %s", t.Protocol, t.Provider)
	}
	explicitBase := t.BaseURL != ""
	explicitKey := t.APIKey != ""
	if !explicitBase {
		if provider.BaseURLEnv != "" {
			t.BaseURL = os.Getenv(provider.BaseURLEnv)
		}
		if t.BaseURL == "" {
			t.BaseURL = provider.BaseURL
		}
	}
	if t.Provider == "ollama" && t.BaseURL != "" && !strings.Contains(t.BaseURL, "://") {
		t.BaseURL = "http://" + t.BaseURL
	}
	base, err := url.Parse(t.BaseURL)
	if err != nil || base.Host == "" || base.User != nil || (base.Scheme != "http" && base.Scheme != "https") {
		return t, nil, false, fmt.Errorf("llm: invalid base URL for %s", t.Provider)
	}
	if t.Provider != "custom" && provider.BaseURL != "" {
		sameAsDefault := sameOriginURL(base, provider.BaseURL)
		if explicitKey && !explicitBase && !sameAsDefault {
			return t, nil, false, fmt.Errorf(
				"llm %s: refusing to send saved API key to overridden %s origin (%s); configure base_url explicitly or unset %s",
				t.Provider, provider.BaseURLEnv, normalizedURLOrigin(base), provider.BaseURLEnv,
			)
		}
		if !explicitKey {
			t.APIKey = provider.DefaultAPIKey
			// Never forward a built-in provider's ambient env key to a configured non-default base_url.
			if sameAsDefault || !explicitBase {
				for _, name := range provider.APIKeyEnv {
					if key := os.Getenv(name); key != "" {
						t.APIKey = key
						break
					}
				}
			}
		}
	}
	base.Path = "/" + strings.Trim(base.Path, "/")
	// Gemini and Z.AI also have native versioned base paths.
	switch {
	case strings.HasSuffix(base.Path, "/v1"), t.Protocol == Gemini && strings.HasSuffix(base.Path, "/v1beta"),
		t.Provider == "zai" && strings.HasSuffix(base.Path, "/v4"):
	case t.Protocol == Gemini:
		base = base.JoinPath("v1beta")
	default:
		base = base.JoinPath("v1")
	}
	return t, base, noThink, nil
}
