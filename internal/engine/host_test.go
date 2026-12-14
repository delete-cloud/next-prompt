package engine

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestAdapterCommandsSkipOrchestratedTurns(t *testing.T) {
	testutil.IsolateAmbientEnv(t)
	for _, tc := range []struct {
		name  string
		chain []string
		host  store.Record
	}{
		{"self-reported confer host", []string{"node", "paseo"}, store.Record{"host": "confer"}},
		{"process ancestry confer overrides paseo payload", []string{"next-prompt", "confer", "Lody Helper"}, store.Record{"host": "paseo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.StubAncestry(t, tc.chain)
			root := t.TempDir()
			dataDir := filepath.Join(root, "never-created")
			a := store.App{Home: root, Data: dataDir}

			startIn, _ := json.Marshal(store.Record{"source": "codex", "sid": "s1", "prompt": "hi", "host": tc.host})
			var startOut bytes.Buffer
			if err := handleAdapterStart(a, bytes.NewReader(startIn), &startOut); err != nil {
				t.Fatalf("handleAdapterStart err = %v", err)
			}
			var msg store.Record
			if err := json.Unmarshal(startOut.Bytes(), &msg); err != nil || msg["type"] != "clear" || msg["reason"] != "orchestrated" {
				t.Fatalf("unexpected start output: %q (%v)", startOut.String(), err)
			}

			endIn, _ := json.Marshal(store.Record{"source": "codex", "sid": "s1", "assistant": "done", "host": tc.host})
			var sid any
			var delivered store.Record
			err := handleAdapterEnd(a, bytes.NewReader(endIn), &sid, func(m store.Record) (bool, error) {
				delivered = m
				return false, nil
			})
			if err != nil {
				t.Fatalf("handleAdapterEnd err = %v", err)
			}
			if delivered["type"] != "clear" || delivered["reason"] != "orchestrated" || delivered["session"] != "s1" {
				t.Fatalf("unexpected end delivery: %+v", delivered)
			}
			if platform.Exists(dataDir) {
				t.Fatalf("orchestrated adapter turn created %s", dataDir)
			}
		})
	}
}
