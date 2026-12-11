package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func assertJSON(t *testing.T, r *http.Request, want string) {
	t.Helper()
	var got, expected any
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		t.Errorf("decode request: %v", err)
		return
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Errorf("decode fixture: %v", err)
		return
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("body = %#v, want %#v", got, expected)
	}
}

func TestCallProtocols(t *testing.T) {
	cases := []struct {
		name          string
		target        Target
		basePath      string
		endpoint      string
		headers       [3]string // Authorization, x-api-key, x-goog-api-key
		requestJSON   string
		responseJSON  string
		normalReason  string
		truncatedJSON string
		want          Response
	}{
		{
			name:     "messages",
			target:   Target{Model: "custom:org/claude:latest:nothink", Protocol: Messages, DualAuth: true},
			basePath: "/gateway/",
			endpoint: "/gateway/v1/messages",
			headers:  [3]string{"Bearer test-key", "test-key", ""},
			requestJSON: `{"model":"org/claude:latest","stream":false,"system":"sys",
				"messages":[{"role":"user","content":"ask"}],"max_tokens":128,"thinking":{"type":"disabled"}}`,
			responseJSON: `{"model":"served-claude","stop_reason":"max_tokens",
				"content":[{"type":"text","text":"one"},{"type":"thinking","text":"hidden"},{"type":"text","text":"two"}],
				"usage":{"input_tokens":12,"output_tokens":11,"cache_read_input_tokens":20,"cache_creation_input_tokens":30}}`,
			truncatedJSON: "max_tokens", normalReason: "end_turn",
			want: Response{Text: "onetwo", Model: "served-claude", Truncated: true, StopReason: "max_tokens",
				Usage: Usage{InputTokens: 12, OutputTokens: 11, CacheReadTokens: 20, CacheCreationTokens: 30}},
		},
		{
			name:     "chat",
			target:   Target{Model: "openai:gpt-5.1:nothink"},
			basePath: "/v1/",
			endpoint: "/v1/chat/completions",
			headers:  [3]string{"Bearer test-key", "", ""},
			requestJSON: `{"model":"gpt-5.1","stream":false,"messages":[
				{"role":"system","content":"sys"},{"role":"user","content":"ask"}],
				"max_completion_tokens":128,"reasoning_effort":"none"}`,
			responseJSON: `{"model":"served-chat","choices":[{"finish_reason":"length","message":{"content":"one","reasoning_content":"hidden"}},
				{"finish_reason":"stop","message":{"content":"second choice"}}],
				"usage":{"prompt_tokens":62,"completion_tokens":11,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":30}}}`,
			truncatedJSON: "length", normalReason: "stop",
			want: Response{Text: "one", Model: "served-chat", Truncated: true, StopReason: "length",
				Usage: Usage{InputTokens: 12, OutputTokens: 11, CacheReadTokens: 20, CacheCreationTokens: 30}},
		},
		{
			name:     "responses",
			target:   Target{Model: "magpie:org/model:nothink", Protocol: Responses},
			endpoint: "/v1/responses",
			headers:  [3]string{"Bearer test-key", "", ""},
			requestJSON: `{"model":"org/model","stream":false,"instructions":"sys","input":"ask",
				"max_output_tokens":128,"reasoning":{"effort":"none"}}`,
			responseJSON: `{"model":"served-responses","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},
				"output":[{"type":"reasoning","content":[{"type":"output_text","text":"hidden"}]},
				{"type":"message","content":[{"type":"output_text","text":"one"},{"type":"refusal","refusal":"ignored"}]},
				{"type":"message","content":[{"type":"output_text","text":"two"}]}],
				"usage":{"input_tokens":32,"output_tokens":11,"input_tokens_details":{"cached_tokens":20}}}`,
			truncatedJSON: "max_output_tokens", normalReason: "content_filter",
			want: Response{Text: "onetwo", Model: "served-responses", Truncated: true, StopReason: "max_output_tokens",
				Usage: Usage{InputTokens: 12, OutputTokens: 11, CacheReadTokens: 20}},
		},
		{
			name:     "gemini",
			target:   Target{Model: "google:models/gemini-2.5-flash:nothink"},
			endpoint: "/v1beta/models/gemini-2.5-flash:generateContent",
			headers:  [3]string{"", "", "test-key"},
			requestJSON: `{"systemInstruction":{"parts":[{"text":"sys"}]},
				"contents":[{"role":"user","parts":[{"text":"ask"}]}],
				"generationConfig":{"maxOutputTokens":128,"thinkingConfig":{"thinkingBudget":0}}}`,
			responseJSON: `{"modelVersion":"served-gemini","candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[
				{"text":"one"},{"thought":true,"text":"hidden"},{"text":"two"}]}}],
				"usageMetadata":{"promptTokenCount":32,"cachedContentTokenCount":20,"candidatesTokenCount":8,"thoughtsTokenCount":3}}`,
			truncatedJSON: "MAX_TOKENS", normalReason: "STOP",
			want: Response{Text: "onetwo", Model: "served-gemini", Truncated: true, StopReason: "MAX_TOKENS",
				Usage: Usage{InputTokens: 12, OutputTokens: 11, CacheReadTokens: 20}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, truncated := range []bool{true, false} {
				t.Run(fmt.Sprintf("truncated=%t", truncated), func(t *testing.T) {
					reply, want := tc.responseJSON, tc.want
					if !truncated {
						reply = strings.Replace(reply, `"`+tc.truncatedJSON+`"`, `"`+tc.normalReason+`"`, 1)
						want.Truncated, want.StopReason = false, tc.normalReason
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Method != http.MethodPost || r.URL.Path != tc.endpoint {
							t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, tc.endpoint)
						}
						headers := [3]string{r.Header.Get("Authorization"), r.Header.Get("x-api-key"), r.Header.Get("x-goog-api-key")}
						if headers != tc.headers {
							t.Errorf("auth headers = %v, want %v", headers, tc.headers)
						}
						if version := r.Header.Get("anthropic-version"); (tc.name == "messages" && version != "2023-06-01") ||
							(tc.name != "messages" && version != "") {
							t.Errorf("unexpected anthropic-version %q", version)
						}
						assertJSON(t, r, tc.requestJSON)
						fmt.Fprint(w, reply)
					}))
					defer server.Close()
					target := tc.target
					target.BaseURL, target.APIKey = server.URL+tc.basePath, "test-key"
					got, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 128})
					if err != nil || got != want {
						t.Fatalf("Call = %+v, %v; want %+v", got, err, want)
					}
				})
			}
		})
	}
}

func TestChatOptions(t *testing.T) {
	cases := []struct{ name, model, limit, settings string }{
		{"deepseek", "deepseek:deepseek-flash:nothink", "max_tokens", `,"thinking":{"type":"disabled"}`},
		{"zai", "zai:glm-5:nothink", "max_tokens", `,"thinking":{"type":"disabled"}`},
		{"moonshot", "moonshot:kimi-k2.5:nothink", "max_tokens", `,"thinking":{"type":"disabled"}`},
		{"moonshot-always-thinking", "moonshot:kimi-k2-thinking-turbo:nothink", "max_tokens", ""},
		{"openrouter", "openrouter:openai/gpt-5.1:nothink", "max_tokens", `,"reasoning":{"enabled":false}`},
		{"ollama", "ollama:org/qwen3:8b:nothink", "max_tokens", `,"think":false`},
		{"magpie", "magpie:deepseek/deepseek-flash:nothink", "max_tokens", `,"reasoning_effort":"none"`},
		{"custom", "custom:unknown:latest:nothink", "max_tokens", ""},
		{"openai-non-reasoning", "openai:gpt-4.1:nothink", "max_tokens", ""},
		{"openai-o-series", "openai:o3:nothink", "max_completion_tokens", ""},
		{"openai-minimal", "openai:gpt-5-mini:nothink", "max_completion_tokens", `,"reasoning_effort":"minimal"`},
		{"no-suffix", "deepseek:deepseek-flash", "max_tokens", ""},
		{"only-final-suffix", "custom:org/name:nothink:tag", "max_tokens", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, model, _ := strings.Cut(strings.TrimSuffix(tc.model, ":nothink"), ":")
				wantBody := fmt.Sprintf(`{"model":%q,"stream":false,"messages":[
					{"role":"system","content":"sys"},{"role":"user","content":"ask"}],%q:64%s}`,
					model, tc.limit, tc.settings)
				assertJSON(t, r, wantBody)
				fmt.Fprint(w, `{"model":"served","choices":[{"finish_reason":"stop","message":{"content":"ok"}}],
					"usage":{"prompt_tokens":18,"completion_tokens":5,"prompt_cache_hit_tokens":13,"prompt_cache_miss_tokens":5}}`)
			}))
			defer server.Close()
			target := Target{Model: tc.model, BaseURL: server.URL, Protocol: Chat, APIKey: "test-key"}
			got, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 64})
			want := Response{Text: "ok", Model: "served", StopReason: "stop", Usage: Usage{InputTokens: 5, OutputTokens: 5, CacheReadTokens: 13}}
			if err != nil || got != want {
				t.Fatalf("Call = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestGeminiThinkingOptions(t *testing.T) {
	for _, tc := range []struct{ model, thinking string }{
		{"gemini-3-flash-preview", `,"thinkingConfig":{"thinkingLevel":"MINIMAL"}`},
		{"gemini-3.1-pro-preview", `,"thinkingConfig":{"thinkingLevel":"LOW"}`},
		{"gemini-2.5-pro", ""},
		{"gemini-unknown", ""},
	} {
		t.Run(tc.model, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if want := "/v1/models/" + tc.model + ":generateContent"; r.URL.Path != want {
					t.Errorf("path = %q, want %q", r.URL.Path, want)
				}
				assertJSON(t, r, `{"systemInstruction":{"parts":[{"text":"sys"}]},
					"contents":[{"role":"user","parts":[{"text":"ask"}]}],
					"generationConfig":{"maxOutputTokens":128`+tc.thinking+`}}`)
				fmt.Fprint(w, `{"promptFeedback":{"blockReason":"SAFETY"},"modelVersion":"served-gemini"}`)
			}))
			defer server.Close()
			target := Target{Model: "google:" + tc.model + ":nothink", BaseURL: server.URL + "/v1", APIKey: "test-key"}
			got, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 128})
			want := Response{Model: "served-gemini", StopReason: "SAFETY"}
			if err != nil || got != want {
				t.Fatalf("Call = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestResponsesNeedsIncompleteStatusToTruncate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"served","status":"completed","incomplete_details":{"reason":"max_output_tokens"}}`)
	}))
	defer server.Close()
	got, err := Call(context.Background(), Target{Model: "magpie:org/model", Protocol: Responses, BaseURL: server.URL},
		Request{System: "sys", User: "ask", MaxTokens: 128})
	if err != nil || got.Truncated || got.StopReason != "completed" {
		t.Fatalf("Call = %+v, %v; want completed without truncation", got, err)
	}
}

func TestModels(t *testing.T) {
	for _, tc := range []struct {
		protocol                  Protocol
		path, query, header, body string
	}{
		{Chat, "/gw/v1/models", "tenant=sandbox", "Authorization", `{"data":[{"id":"org/model:small","display_name":"Small Model"},{"id":""},{"id":"other"}]}`},
		{Messages, "/gw/v1/models", "limit=1000&tenant=sandbox", "x-api-key", `{"data":[{"id":"org/model:small","display_name":"Small Model"},{"id":"other"}]}`},
		{Responses, "/gw/v1/models", "tenant=sandbox", "Authorization", `{"data":[{"id":"org/model:small","display_name":"Small Model"},{"id":"other"}]}`},
		{Gemini, "/gw/v1beta/models", "pageSize=1000&tenant=sandbox", "x-goog-api-key", `{"models":[{"name":"models/org/model:small","displayName":"Small Model"},{"name":"models/other"}]}`},
	} {
		t.Run(string(tc.protocol), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path || r.URL.RawQuery != tc.query {
					t.Errorf("request = %s %s, want GET %s?%s", r.Method, r.URL, tc.path, tc.query)
				}
				key := "test-key"
				if tc.header == "Authorization" {
					key = "Bearer " + key
				}
				if got := r.Header.Get(tc.header); got != key {
					t.Errorf("%s = %q, want %q", tc.header, got, key)
				}
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			got, err := Models(context.Background(), Target{
				Provider: "custom", Protocol: tc.protocol, BaseURL: server.URL + "/gw?tenant=sandbox", APIKey: "test-key",
			})
			want := []Model{{ID: "org/model:small", DisplayName: "Small Model"}, {ID: "other"}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Models = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestMagpieOverrides(t *testing.T) {
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_API_KEY", "")
	target := Target{Provider: "magpie"}
	resolved, base, _, err := resolve(target)
	if err != nil || base.String() != "http://127.0.0.1:3425/v1" || resolved.Protocol != Chat || resolved.APIKey != "magpie" {
		t.Fatalf("resolve default = %+v, %v, %v", resolved, base, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := map[string]string{"/env/v1/models": "Bearer env-key", "/explicit/v1/models": "Bearer explicit-key"}
		if got := r.Header.Get("Authorization"); got != want[r.URL.Path] || got == "" {
			t.Errorf("authorization for %s = %q", r.URL.Path, got)
		}
		fmt.Fprint(w, `{"data":[{"id":"example-gateway/model:tag"}]}`)
	}))
	defer server.Close()
	t.Setenv("MAGPIE_BASE_URL", server.URL+"/env/v1/")
	t.Setenv("MAGPIE_API_KEY", "env-key")
	for _, target := range []Target{target, {Provider: "magpie", BaseURL: server.URL + "/explicit", APIKey: "explicit-key"}} {
		got, err := Models(context.Background(), target)
		if err != nil || !reflect.DeepEqual(got, []Model{{ID: "example-gateway/model:tag"}}) {
			t.Fatalf("Models = %v, %v", got, err)
		}
	}
}

func TestProviderDefaults(t *testing.T) {
	if len(Providers) != 10 {
		t.Fatalf("got %d providers, want 10", len(Providers))
	}
	for _, tc := range []struct {
		name, baseEnv, keyEnv, path string
		protocol                    Protocol
	}{
		{"openai", "OPENAI_BASE_URL", "OPENAI_API_KEY", "/v1", Chat},
		{"anthropic", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "/v1", Messages},
		{"google", "GEMINI_BASE_URL", "GOOGLE_API_KEY", "/v1beta", Gemini},
		{"deepseek", "DEEPSEEK_BASE_URL", "DEEPSEEK_API_KEY", "/v1", Chat},
		{"openrouter", "OPENROUTER_BASE_URL", "OPENROUTER_API_KEY", "/api/v1", Chat},
		{"moonshot", "MOONSHOT_BASE_URL", "MOONSHOT_API_KEY", "/v1", Chat},
		{"zai", "ZAI_BASE_URL", "ZHIPU_API_KEY", "/api/paas/v4", Chat},
		{"ollama", "OLLAMA_HOST", "OLLAMA_API_KEY", "/v1", Chat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.baseEnv, "")
			for _, env := range Providers[tc.name].APIKeyEnv {
				t.Setenv(env, "")
			}
			t.Setenv(tc.keyEnv, "env-key")
			target, base, _, err := resolve(Target{Provider: tc.name})
			if err != nil || base.Path != tc.path || target.Protocol != tc.protocol || target.APIKey != "env-key" {
				t.Fatalf("resolve = %+v, %v, %v", target, base, err)
			}
		})
	}
}

func TestCallerDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Flush headers, then leave the body pending until the caller cancels.
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := Models(ctx, Target{Provider: "custom", Protocol: Chat, BaseURL: server.URL})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Models error = %v, want context deadline exceeded", err)
	}
}

func TestHTTPError(t *testing.T) {
	target := Target{Provider: "custom", Protocol: Chat, APIKey: "test-secret"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "busy test-secret "+strings.Repeat("x", 512)+" tail", http.StatusTooManyRequests)
	}))
	defer server.Close()
	target.BaseURL = server.URL
	_, err := Models(context.Background(), target)
	if err == nil || !strings.Contains(err.Error(), "HTTP 429: busy [redacted]") ||
		strings.Contains(err.Error(), "tail") || strings.Contains(err.Error(), target.APIKey) || len(err.Error()) > 275 {
		t.Fatalf("unexpected HTTP error summary %v", err)
	}
}

func TestInvalidTargets(t *testing.T) {
	for _, tc := range []struct {
		target Target
		err    string
	}{
		{Target{Model: "other:org/id"}, "unknown provider"},
		{Target{Model: "custom:id", BaseURL: "http://localhost"}, "invalid protocol"},
		{Target{Model: "custom:id", Protocol: Chat, BaseURL: "not a URL"}, "invalid base URL"},
		{Target{Model: "magpie::nothink"}, "model and positive MaxTokens"},
	} {
		t.Run(tc.err, func(t *testing.T) {
			_, err := Call(context.Background(), tc.target, Request{System: "sys", User: "ask", MaxTokens: 128})
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Call error = %v, want %q", err, tc.err)
			}
		})
	}
}

func TestPromptCachingWireFormats(t *testing.T) {
	cases := []struct {
		name        string
		target      Target
		req         Request
		requestJSON string
		replyJSON   string
	}{
		{
			name:   "messages_ephemeral_cache_prefix",
			target: Target{Provider: "anthropic", Model: "claude-haiku", Protocol: Messages},
			req:    Request{System: "sys", CachePrefix: "stable", User: "tail", CacheKey: "sid-1", MaxTokens: 64},
			requestJSON: `{"model":"claude-haiku","stream":false,"system":"sys",
				"messages":[{"role":"user","content":[{"type":"text","text":"stable","cache_control":{"type":"ephemeral"}},{"type":"text","text":"tail"}]}],
				"max_tokens":64}`,
			replyJSON: `{"model":"claude-haiku","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`,
		},
		{
			name:   "messages_multi_block_cache_control_on_last_block",
			target: Target{Provider: "anthropic", Model: "claude-haiku", Protocol: Messages},
			req: Request{
				System:      "sys",
				CacheBlocks: []string{"<style>", "<turn 1>", "<turn 2>"},
				User:        "tail",
				CacheKey:    "sid-1",
				MaxTokens:   64,
			},
			requestJSON: `{"model":"claude-haiku","stream":false,"system":"sys",
				"messages":[{"role":"user","content":[
					{"type":"text","text":"<style>"},
					{"type":"text","text":"<turn 1>"},
					{"type":"text","text":"<turn 2>","cache_control":{"type":"ephemeral"}},
					{"type":"text","text":"tail"}
				]}],
				"max_tokens":64}`,
			replyJSON: `{"model":"claude-haiku","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`,
		},
		{
			name:   "custom_messages_omits_cache_control_array",
			target: Target{Provider: "custom", Model: "claude-proxy", Protocol: Messages},
			req:    Request{System: "sys", CacheBlocks: []string{"<style>", "<turn 1>"}, User: "tail", CacheKey: "sid-1", MaxTokens: 64},
			requestJSON: `{"model":"claude-proxy","stream":false,"system":"sys",
				"messages":[{"role":"user","content":"<style>\n\n<turn 1>\n\ntail"}],
				"max_tokens":64}`,
			replyJSON: `{"model":"claude-proxy","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`,
		},
		{
			name:   "magpie_chat_cache_key_and_combined_user",
			target: Target{Provider: "magpie", Model: "deepseek/deepseek-flash", Protocol: Chat},
			req:    Request{System: "sys", CacheBlocks: []string{"<style>", "<turn 1>"}, User: "tail", CacheKey: "next-prompt:s1", MaxTokens: 64},
			requestJSON: `{"model":"deepseek/deepseek-flash","stream":false,"max_tokens":64,
				"prompt_cache_key":"next-prompt:s1",
				"messages":[{"role":"system","content":"sys"},{"role":"user","content":"<style>\n\n<turn 1>\n\ntail"}]}`,
			replyJSON: `{"model":"deepseek","choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`,
		},
		{
			name:   "openai_responses_cache_key",
			target: Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			req:    Request{System: "sys", CachePrefix: "stable", User: "tail", CacheKey: "next-prompt:s2", MaxTokens: 64},
			requestJSON: `{"model":"gpt-5.1","stream":false,"instructions":"sys","input":"stable\n\ntail",
				"max_output_tokens":64,"prompt_cache_key":"next-prompt:s2"}`,
			replyJSON: `{"model":"gpt-5.1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`,
		},
		{
			name:   "deepseek_direct_omits_prompt_cache_key",
			target: Target{Provider: "deepseek", Model: "deepseek-chat", Protocol: Chat},
			req:    Request{System: "sys", CachePrefix: "stable", User: "tail", CacheKey: "next-prompt:s3", MaxTokens: 64},
			requestJSON: `{"model":"deepseek-chat","stream":false,"max_tokens":64,
				"messages":[{"role":"system","content":"sys"},{"role":"user","content":"stable\n\ntail"}]}`,
			replyJSON: `{"model":"deepseek-chat","choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertJSON(t, r, tc.requestJSON)
				_, _ = fmt.Fprint(w, tc.replyJSON)
			}))
			defer server.Close()
			target := tc.target
			target.BaseURL = server.URL
			target.APIKey = "test-key"
			if _, err := Call(context.Background(), target, tc.req); err != nil {
				t.Fatalf("Call() error = %v", err)
			}
		})
	}
}
