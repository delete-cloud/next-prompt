package store_test

import (
	"testing"

	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestLoadConfigSilentNeverWrites(t *testing.T) {
	a := testutil.FreshApp(t)
	if _, err := a.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	testutil.AssertAbsent(t, a, "")
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":`)
	if _, err := a.LoadConfig(); err == nil {
		t.Fatal("malformed config must report an error")
	}
	testutil.AssertAbsent(t, a, "errors.log", "jobs", "events.jsonl")
}
