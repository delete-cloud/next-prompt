package engine

import (
	"fmt"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

// modelTarget resolves legacy bare names through the explicit gateway settings.
func modelTarget(model string) (llm.Target, error) {
	name := strings.TrimSuffix(model, ":nothink")
	if name == "" {
		return llm.Target{}, fmt.Errorf("no model configured")
	}
	prefix, _, qualified := strings.Cut(name, ":")
	if _, known := llm.Providers[prefix]; qualified && known {
		return llm.Target{Model: model}, nil
	}
	base, token := store.Env("BASE_URL"), store.Env("TOKEN")
	if base == "" || token == "" {
		return llm.Target{}, fmt.Errorf("set NEXT_PROMPT_BASE_URL and NEXT_PROMPT_TOKEN for a bare model name")
	}
	return llm.Target{
		Provider: "custom", Model: model, Protocol: llm.Messages,
		BaseURL: base, APIKey: token, DualAuth: true,
	}, nil
}
