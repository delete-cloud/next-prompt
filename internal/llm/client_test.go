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
		fmt.Fprint(w, `{"model":"served","status":"completed","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()
	got, err := Call(context.Background(), Target{Model: "magpie:org/model", Protocol: Responses, BaseURL: server.URL},
		Request{System: "sys", User: "ask", MaxTokens: 128})
	if err != nil || got.Truncated || got.StopReason != "completed" || got.Text != "ok" {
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

func TestHTTP200ErrorPayloadAndEmptyEnvelope(t *testing.T) {
	cases := []struct {
		name     string
		target   Target
		body     string
		wantSub  string
		wantPass bool
		wantText string
	}{
		{
			name:    "chat_error_object",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat, APIKey: "top-secret"},
			body:    `{"error":{"message":"model unavailable top-secret","code":"503"}}`,
			wantSub: "model unavailable [redacted]",
		},
		{
			name:    "chat_error_string",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat, APIKey: "top-secret"},
			body:    `{"error":"rate limited"}`,
			wantSub: "rate limited",
		},
		{
			name:    "chat_empty_choices",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[]}`,
			wantSub: "choices",
		},
		{
			name:    "chat_empty_choice_object",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[{}]}`,
			wantSub: "empty chat choice",
		},
		{
			name:    "chat_empty_message_without_finish_reason",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[{"message":{}}]}`,
			wantSub: "empty chat choice",
		},
		{
			name:     "chat_empty_error_object_not_an_error",
			target:   Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:     `{"model":"m","error":{},"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`,
			wantPass: true,
			wantText: "ok",
		},
		{
			name:     "chat_valid_NONE",
			target:   Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:     `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"NONE"}}]}`,
			wantPass: true,
			wantText: "NONE",
		},
		{
			name:    "messages_error_type",
			target:  Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:    `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			wantSub: "Overloaded",
		},
		{
			name:    "messages_empty_object",
			target:  Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:    `{}`,
			wantSub: "empty messages",
		},
		{
			name:    "responses_failed_status",
			target:  Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:    `{"status":"failed","error":{"message":"backend timeout"}}`,
			wantSub: "backend timeout",
		},
		{
			name:    "responses_empty_object",
			target:  Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:    `{}`,
			wantSub: "empty responses",
		},
		{
			name:    "gemini_error_object",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{"error":{"code":503,"message":"service unavailable"}}`,
			wantSub: "service unavailable",
		},
		{
			name:    "gemini_empty_object",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{}`,
			wantSub: "candidates",
		},
		{
			name:    "gemini_empty_first_candidate_with_populated_second",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{"candidates":[{},{"content":{"parts":[{"text":"ok"}]}}]}`,
			wantSub: "empty gemini candidate",
		},
		{
			name:    "gemini_empty_first_candidate_part_without_finish_reason",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{"candidates":[{"content":{"parts":[{}]}}]}`,
			wantSub: "empty gemini candidate",
		},
		{
			name:     "gemini_valid_candidate_with_finish_reason",
			target:   Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:     `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"NONE"}]}}]}`,
			wantPass: true,
			wantText: "NONE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			target := tc.target
			target.BaseURL = srv.URL
			got, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 64})
			if tc.wantPass {
				if err != nil || got.Text != tc.wantText {
					t.Fatalf("Call = (%+v, %v), want text %q", got, err, tc.wantText)
				}
				return
			}
			if err == nil {
				t.Fatalf("Call succeeded with %+v on HTTP 200 error/empty body %s", got, tc.body)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if tc.target.APIKey != "" && strings.Contains(err.Error(), tc.target.APIKey) {
				t.Fatalf("error leaked API key: %q", err.Error())
			}
		})
	}

	t.Run("models_http_200_error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"error":{"message":"invalid gateway key"}}`)
		}))
		defer srv.Close()
		_, err := Models(context.Background(), Target{Provider: "custom", Protocol: Chat, BaseURL: srv.URL, APIKey: "test-secret"})
		if err == nil || !strings.Contains(err.Error(), "invalid gateway key") {
			t.Fatalf("Models error = %v, want invalid gateway key", err)
		}
	})

	t.Run("models_http_200_empty_object_rejected_but_empty_array_allowed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.RawQuery, "empty=arr") {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			fmt.Fprint(w, `{}`)
		}))
		defer srv.Close()
		if _, err := Models(context.Background(), Target{Provider: "custom", Protocol: Chat, BaseURL: srv.URL}); err == nil {
			t.Fatal("Models succeeded on empty {} body")
		}
		got, err := Models(context.Background(), Target{Provider: "custom", Protocol: Chat, BaseURL: srv.URL + "?empty=arr"})
		if err != nil || len(got) != 0 {
			t.Fatalf("Models on {\"data\":[]} = (%v, %v), want empty slice without error", got, err)
		}
	})
}

func TestCallReusesTCPConnectionWithConnectTimeout(t *testing.T) {
	var addrs []string
	// Pad response beyond json.Decoder's initial read buffer and include a trailing newline
	// to ensure keep-alive reuse holds for realistic HTTP/1.1 JSON responses too.
	padding := strings.Repeat(" ", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addrs = append(addrs, r.RemoteAddr)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model":"served","choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}%s`+"\n", padding)
	}))
	defer srv.Close()

	target := Target{
		Provider:       "custom",
		Model:          "m",
		Protocol:       Chat,
		BaseURL:        srv.URL,
		APIKey:         "test-key",
		ConnectTimeout: 5 * time.Second,
	}
	req := Request{System: "sys", User: "ask", MaxTokens: 32}

	for i := 0; i < 3; i++ {
		got, err := Call(context.Background(), target, req)
		if err != nil || got.Text != "ok" {
			t.Fatalf("Call #%d = (%+v, %v), want text ok", i+1, got, err)
		}
	}
	if len(addrs) != 3 {
		t.Fatalf("saw %d requests, want 3", len(addrs))
	}
	if addrs[0] == "" || addrs[0] != addrs[1] || addrs[1] != addrs[2] {
		t.Fatalf("expected consecutive Call() requests with same ConnectTimeout to reuse TCP connection, got RemoteAddrs %v", addrs)
	}

	c1, c2 := clientFor(5*time.Second), clientFor(5*time.Second)
	if c1 != c2 || c1.Transport != c2.Transport {
		t.Fatalf("expected identical pooled *http.Client/*http.Transport for same ConnectTimeout")
	}
	tr, ok := c1.Transport.(*http.Transport)
	if !ok || tr.MaxIdleConnsPerHost != 8 || tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected pooled transport config: %+v", c1.Transport)
	}

	// Redirect blocking must remain intact on pooled timeout clients.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/redirected", http.StatusFound)
	}))
	defer redirSrv.Close()
	redirTarget := target
	redirTarget.BaseURL = redirSrv.URL
	_, err := Call(context.Background(), redirTarget, req)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect with ConnectTimeout = %v, want HTTP 302 error (no redirect following)", err)
	}
}

func TestNormalizeConnectTimeoutFloorAndPoolBound(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		{-5 * time.Millisecond, 0},
		{0, 0},
		{1 * time.Nanosecond, 100 * time.Millisecond},
		{500 * time.Microsecond, 100 * time.Millisecond},
		{1 * time.Millisecond, 100 * time.Millisecond},
		{9 * time.Millisecond, 100 * time.Millisecond},
		{50 * time.Millisecond, 100 * time.Millisecond},
		{99 * time.Millisecond, 100 * time.Millisecond},
		{100 * time.Millisecond, 100 * time.Millisecond},
		{800 * time.Millisecond, 800 * time.Millisecond},
		{1550 * time.Millisecond, 1500 * time.Millisecond},
		{5 * time.Second, 5 * time.Second},
	}
	for _, tc := range cases {
		if got := normalizeConnectTimeout(tc.in); got != tc.want {
			t.Errorf("normalizeConnectTimeout(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}

	clientMu.RLock()
	before := len(timeoutClients)
	_, hadFloor := timeoutClients[100*time.Millisecond]
	clientMu.RUnlock()

	floorClient := clientFor(100 * time.Millisecond)
	for i := 1; i < 100; i++ {
		for _, d := range []time.Duration{time.Duration(i) * time.Microsecond, time.Duration(i) * time.Millisecond} {
			if got := clientFor(d); got != floorClient {
				t.Fatalf("clientFor(%v) returned a distinct *http.Client; want shared 100ms floor client", d)
			}
		}
	}

	clientMu.RLock()
	after := len(timeoutClients)
	clientMu.RUnlock()
	wantMax := before
	if !hadFloor {
		wantMax++
	}
	if after > wantMax {
		t.Fatalf("timeoutClients grew from %d to %d entries for sub-100ms durations, want at most %d", before, after, wantMax)
	}
}

func TestOriginBindingForSavedAndAmbientCredentials(t *testing.T) {
	t.Run("saved_key_without_base_url_refuses_foreign_env_base_url", func(t *testing.T) {
		var hit bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit = true
			fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
		}))
		defer srv.Close()

		t.Setenv("OPENAI_BASE_URL", srv.URL)
		t.Setenv("OPENAI_API_KEY", "")

		target := Target{Provider: "openai", Model: "gpt-4.1-mini", APIKey: "sk-saved-openai-secret"}
		_, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 32})
		if err == nil || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
			t.Fatalf("Call() err = %v, want origin mismatch error mentioning OPENAI_BASE_URL", err)
		}
		if strings.Contains(err.Error(), target.APIKey) {
			t.Fatalf("error leaked saved API key: %v", err)
		}
		if hit {
			t.Fatal("foreign OPENAI_BASE_URL server should never be contacted with saved key")
		}

		// Models() uses the same resolve path and must also refuse.
		if _, err := Models(context.Background(), target); err == nil || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
			t.Fatalf("Models() err = %v, want origin mismatch error", err)
		}
		if hit {
			t.Fatal("Models() contacted foreign OPENAI_BASE_URL with saved key")
		}
	})

	t.Run("saved_key_without_base_url_allows_default_and_same_origin_env", func(t *testing.T) {
		t.Setenv("OPENAI_BASE_URL", "")
		resolved, base, _, err := resolve(Target{Provider: "openai", APIKey: "sk-saved-default"})
		if err != nil || resolved.APIKey != "sk-saved-default" || base.String() != "https://api.openai.com/v1" {
			t.Fatalf("resolve default = (%+v, %v, %v)", resolved, base, err)
		}

		t.Setenv("OPENAI_BASE_URL", "HTTPS://API.OPENAI.COM:443/v1/")
		resolved, base, _, err = resolve(Target{Provider: "openai", APIKey: "sk-saved-default"})
		if err != nil || resolved.APIKey != "sk-saved-default" || base.String() != "https://API.OPENAI.COM:443/v1" {
			t.Fatalf("resolve same-origin env = (%+v, %v, %v)", resolved, base, err)
		}
	})

	t.Run("configured_foreign_base_url_without_saved_key_does_not_forward_ambient_env_key", func(t *testing.T) {
		var gotAuth, gotAPIKey, gotGoogKey string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotAPIKey = r.Header.Get("x-api-key")
			gotGoogKey = r.Header.Get("x-goog-api-key")
			fmt.Fprint(w, `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"ok"}}]}`)
		}))
		defer srv.Close()

		t.Setenv("OPENAI_API_KEY", "sk-ambient-openai-secret")
		t.Setenv("DEEPSEEK_API_KEY", "sk-ambient-deepseek-secret")
		t.Setenv("MAGPIE_API_KEY", "sk-ambient-magpie-secret")

		for _, tc := range []struct {
			provider string
			wantAuth string
		}{
			{"openai", ""},
			{"deepseek", ""},
			{"magpie", "Bearer magpie"}, // DefaultAPIKey is non-secret placeholder, NOT MAGPIE_API_KEY.
		} {
			gotAuth, gotAPIKey, gotGoogKey = "", "", ""
			_, err := Call(context.Background(), Target{Provider: tc.provider, Model: "m", BaseURL: srv.URL},
				Request{System: "sys", User: "ask", MaxTokens: 32})
			if err != nil {
				t.Fatalf("%s Call() err = %v", tc.provider, err)
			}
			if gotAuth != tc.wantAuth || gotAPIKey != "" || gotGoogKey != "" {
				t.Fatalf("%s forwarded ambient env key to foreign base_url: auth=%q x-api-key=%q x-goog-api-key=%q, want auth=%q",
					tc.provider, gotAuth, gotAPIKey, gotGoogKey, tc.wantAuth)
			}
		}

		// Same-origin configured base_url without saved key still uses ambient env key.
		resolved, _, _, err := resolve(Target{Provider: "openai", BaseURL: "https://api.openai.com/v1"})
		if err != nil || resolved.APIKey != "sk-ambient-openai-secret" {
			t.Fatalf("same-origin configured base_url resolve = (%+v, %v), want ambient key", resolved, err)
		}
	})

	t.Run("custom_provider_keeps_explicit_key_and_url", func(t *testing.T) {
		resolved, base, _, err := resolve(Target{Provider: "custom", Protocol: Chat, BaseURL: "https://gw.example.com", APIKey: "custom-key"})
		if err != nil || resolved.APIKey != "custom-key" || base.String() != "https://gw.example.com/v1" {
			t.Fatalf("custom resolve = (%+v, %v, %v)", resolved, base, err)
		}
	})
}

func TestHTTP200NormalCompletionEmptyOutputIsProtocolError(t *testing.T) {
	cases := []struct {
		name     string
		target   Target
		body     string
		wantPass bool
		wantSub  string
		wantText string
	}{
		{
			name:    "chat_stop_empty_content",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":""}}]}`,
			wantSub: "empty chat completion text",
		},
		{
			name:    "chat_stop_whitespace_only",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"   \n\t  "}}]}`,
			wantSub: "empty chat completion text",
		},
		{
			name:    "chat_stop_missing_message",
			target:  Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:    `{"model":"m","choices":[{"finish_reason":"stop"}]}`,
			wantSub: "empty chat completion text",
		},
		{
			name:     "chat_length_truncation_empty_still_passes",
			target:   Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:     `{"model":"m","choices":[{"finish_reason":"length","message":{"content":""}}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:     "chat_content_filter_empty_still_passes",
			target:   Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:     `{"model":"m","choices":[{"finish_reason":"content_filter","message":{"content":""}}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:     "chat_refusal_empty_content_still_passes",
			target:   Target{Provider: "custom", Model: "m", Protocol: Chat},
			body:     `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"","refusal":"cannot comply"}}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:    "responses_completed_zero_output",
			target:  Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:    `{"model":"gpt-5.1","status":"completed","output":[]}`,
			wantSub: "empty responses",
		},
		{
			name:    "responses_completed_whitespace_output",
			target:  Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:    `{"model":"gpt-5.1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":" \n "}]}]}`,
			wantSub: "empty responses",
		},
		{
			name:    "responses_completed_reasoning_only",
			target:  Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:    `{"model":"gpt-5.1","status":"completed","output":[{"type":"reasoning","content":[{"type":"output_text","text":"hidden"}]}]}`,
			wantSub: "empty responses",
		},
		{
			name:     "responses_incomplete_max_output_tokens_passes",
			target:   Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:     `{"model":"gpt-5.1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:     "responses_completed_refusal_passes",
			target:   Target{Provider: "openai", Model: "gpt-5.1", Protocol: Responses},
			body:     `{"model":"gpt-5.1","status":"completed","output":[{"type":"message","content":[{"type":"refusal","text":""}]}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:    "messages_end_turn_empty_content",
			target:  Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:    `{"model":"claude","stop_reason":"end_turn","content":[]}`,
			wantSub: "empty messages response text",
		},
		{
			name:    "messages_end_turn_thinking_only",
			target:  Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:    `{"model":"claude","stop_reason":"end_turn","content":[{"type":"thinking","text":"hmm"}]}`,
			wantSub: "empty messages response text",
		},
		{
			name:     "messages_max_tokens_empty_passes",
			target:   Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:     `{"model":"claude","stop_reason":"max_tokens","content":[{"type":"thinking","text":"hmm"}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:     "messages_refusal_empty_passes",
			target:   Target{Provider: "anthropic", Model: "claude", Protocol: Messages},
			body:     `{"model":"claude","stop_reason":"refusal","content":[]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:    "gemini_stop_empty_parts",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{"candidates":[{"finishReason":"STOP","content":{"parts":[]}}]}`,
			wantSub: "empty gemini candidate text",
		},
		{
			name:    "gemini_stop_thought_only",
			target:  Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:    `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"thought":true,"text":"hidden"}]}}]}`,
			wantSub: "empty gemini candidate text",
		},
		{
			name:     "gemini_max_tokens_empty_passes",
			target:   Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:     `{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[]}}]}`,
			wantPass: true,
			wantText: "",
		},
		{
			name:     "gemini_safety_empty_passes",
			target:   Target{Provider: "google", Model: "gemini-2.5-flash", Protocol: Gemini},
			body:     `{"candidates":[{"finishReason":"SAFETY","content":{"parts":[]}}]}`,
			wantPass: true,
			wantText: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			target := tc.target
			target.BaseURL = srv.URL
			got, err := Call(context.Background(), target, Request{System: "sys", User: "ask", MaxTokens: 64})
			if tc.wantPass {
				if err != nil || got.Text != tc.wantText {
					t.Fatalf("Call() = (%+v, %v), want pass with text %q", got, err, tc.wantText)
				}
				return
			}
			if err == nil {
				t.Fatalf("Call() succeeded with %+v on empty normal-completion payload %s", got, tc.body)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}
