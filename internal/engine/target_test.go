package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func TestLegacyModelTarget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gateway/v1/messages" ||
			r.Header.Get("Authorization") != "Bearer legacy-key" || r.Header.Get("x-api-key") != "legacy-key" {
			t.Errorf("request did not use legacy Messages path and both auth headers")
		}
		var body struct {
			Model    string
			Thinking struct{ Type string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "org/flash:latest" || body.Thinking.Type != "disabled" {
			t.Errorf("legacy request = %+v, %v", body, err)
		}
		fmt.Fprint(w, `{"model":"served-flash","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL+"/gateway/")
	t.Setenv("NEXT_PROMPT_TOKEN", "legacy-key")
	target, err := modelTarget("org/flash:latest:nothink")
	if err != nil {
		t.Fatal(err)
	}
	got, err := llm.Call(context.Background(), target, llm.Request{System: "sys", User: "ask", MaxTokens: 32})
	if err != nil || got.Model != "served-flash" || got.Text != "ok" {
		t.Fatalf("Call = %+v, %v", got, err)
	}
}

func TestPrefixedModelTarget(t *testing.T) {
	t.Setenv("NEXT_PROMPT_BASE_URL", "")
	t.Setenv("NEXT_PROMPT_TOKEN", "")
	const model = "magpie:org/model:tag:nothink"
	target, err := modelTarget(model)
	if err != nil || target != (llm.Target{Model: model}) {
		t.Fatalf("modelTarget = %+v, %v", target, err)
	}
	for _, bare := range []string{"org/model", ""} {
		if _, err := modelTarget(bare); err == nil {
			t.Errorf("modelTarget(%q) succeeded without explicit gateway settings", bare)
		}
	}
}
