package platform_test

import (
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestStagedFileAndMutateConfigUsePrivateTempFile(t *testing.T) {
	count, restore := platform.CountPrivateTempFiles()
	t.Cleanup(restore)
	a := testutil.ScratchApp(t)
	privatePath := a.Path("secret.json")
	if err := platform.AtomicFile(privatePath, []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if *count != 1 {
		t.Fatalf("atomicFile(0600) private temp calls = %d, want 1", *count)
	}

	if err := a.UpdateConfig("model", "magpie:test"); err != nil {
		t.Fatal(err)
	}
	if *count != 2 {
		t.Fatalf("mutateConfig private temp calls = %d, want 2", *count)
	}
	cfg, err := a.LoadConfig()
	if err != nil || string(cfg["model"]) != `"magpie:test"` {
		t.Fatalf("loadConfig after mutateConfig = (%v, %v), want model=magpie:test", cfg, err)
	}

	publicPath := a.Path("public.txt")
	if err := platform.AtomicFile(publicPath, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if *count != 2 {
		t.Fatalf("atomicFile(0644) unexpectedly used private temp helper (calls=%d, want 2)", *count)
	}
}
