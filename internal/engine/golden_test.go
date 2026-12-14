package engine

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestHistoricalGolden(t *testing.T) {
	path := os.Getenv("NP_GOLDEN_FILE")
	if path == "" {
		t.Skip("set NP_GOLDEN_FILE to the private export from tests/golden/export.py")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Events  []store.Record
		Seed    []string
		Filters []struct {
			Text, Assistant, Reason string
			Raw                     *string
			Cleaned                 string
		}
		Prompts  []struct{ Raw, Cleaned, Class string }
		Contexts []struct {
			Index   int
			Context string
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Filters) == 0 || len(cases.Prompts) == 0 || len(cases.Contexts) != 50 {
		t.Fatal("incomplete historical golden export")
	}

	var filterDiff, cleanDiff, promptDiff, classDiff, contextDiff, rawCount int
	for i, c := range cases.Filters {
		if got := FilterReason(c.Text, c.Assistant); got != c.Reason {
			filterDiff++
			t.Errorf("filter #%d = %q, want %q", i, got, c.Reason)
		}
		if c.Raw != nil {
			rawCount++
			if cleanModelText(*c.Raw) != c.Cleaned {
				cleanDiff++
				t.Errorf("clean_model_text #%d differs", i)
			}
		}
	}
	for i, c := range cases.Prompts {
		if CleanPrompt(c.Raw) != c.Cleaned {
			promptDiff++
			t.Errorf("clean_prompt #%d differs", i)
		}
		if PromptClass(c.Raw) != c.Class {
			classDiff++
			t.Errorf("prompt_class #%d differs", i)
		}
	}
	for i, c := range cases.Contexts {
		if c.Index < 0 || c.Index >= len(cases.Events) {
			t.Fatalf("context #%d has invalid stop index", i)
		}
		got := buildContext(cases.Events[c.Index], nil, cases.Events[:c.Index+1], nil, cases.Seed, "")
		if got != c.Context {
			contextDiff++
			t.Errorf("build_context #%d differs", i)
		}
	}
	t.Logf("filter_reason=%d/%d clean_model_text=%d/%d clean_prompt=%d/%d prompt_class=%d/%d build_context=%d/%d (differences/cases)",
		filterDiff, len(cases.Filters), cleanDiff, rawCount, promptDiff, len(cases.Prompts),
		classDiff, len(cases.Prompts), contextDiff, len(cases.Contexts))
}
