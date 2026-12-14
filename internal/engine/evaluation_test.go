package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestIgnoreAndSeedMaintenance(t *testing.T) {
	a := store.App{Home: t.TempDir(), Data: t.TempDir()}
	if err := a.Append(store.Record{"kind": "prompt", "sid": "abc"}, store.Record{"kind": "stop", "sid": "abcd"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Ignore([]string{"ab", "abc", "abc", "abcd", "zzz"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	rows, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[2]["sid"] != "abc" || rows[2]["reason"] != "fixture" || rows[3]["sid"] != "abcd" {
		t.Fatalf("unexpected ignore log: %v", rows)
	}
	dir := filepath.Join(a.Home, ".claude", "projects", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ name, text string }{
		{"a.jsonl", "改下文档\n改下文档\n查看现状\n等一下\n<artifact\nCaveat: skip"},
		{"b.jsonl", "改下文档\n补一下单测"},
	} {
		file, err := os.Create(filepath.Join(dir, f.name))
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range strings.Split(f.text, "\n") {
			err := json.NewEncoder(file).Encode(store.Record{"type": "user", "message": store.Record{"content": text}})
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := Seed(a, 30); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(StyleSeed(a), "|"); got != "改下文档|查看现状|补一下单测" {
		t.Fatalf("seed = %q", got)
	}
}
