package llm

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLiveMagpie(t *testing.T) {
	if os.Getenv("NP_LIVE_MAGPIE") != "1" {
		t.Skip("set NP_LIVE_MAGPIE=1 to contact local Magpie")
	}
	// Keep the smoke test on loopback and exercise the documented default key.
	t.Setenv("MAGPIE_BASE_URL", "")
	t.Setenv("MAGPIE_API_KEY", "")
	const model = "deepseek/deepseek-flash"
	for _, tc := range []struct {
		name     string
		protocol Protocol
		suffix   string
	}{
		{"chat", "", ""},
		{"messages", Messages, ""},
		{"responses", Responses, ""},
		{"nothink", Messages, ":nothink"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			resp, err := Call(ctx, Target{Model: "magpie:" + model + tc.suffix, Protocol: tc.protocol},
				Request{System: "Reply with exactly OK and no other text.", User: "Say OK.", MaxTokens: 256})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("model=%q truncated=%t reason=%q usage=%+v text=%q",
				resp.Model, resp.Truncated, resp.StopReason, resp.Usage, resp.Text)
			if resp.Model == "" || resp.Truncated || strings.TrimSpace(resp.Text) != "OK" ||
				resp.Usage.InputTokens+resp.Usage.CacheReadTokens+resp.Usage.CacheCreationTokens <= 0 ||
				resp.Usage.OutputTokens <= 0 {
				t.Error("expected a served model, complete OK reply, and nonzero input/output usage")
			}
		})
	}
	t.Run("models", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		models, err := Models(ctx, Target{Provider: "magpie"})
		if err != nil {
			t.Fatal(err)
		}
		found := slices.ContainsFunc(models, func(m Model) bool { return m.ID == model })
		t.Logf("models=%d contains %s=%t", len(models), model, found)
		if !found {
			t.Errorf("model list does not contain %q", model)
		}
	})
}
