package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scratchApp(t *testing.T) app {
	t.Helper()
	dir := t.TempDir()
	a := app{home: dir, data: filepath.Join(dir, "data")}
	if err := a.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	return a
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	runErr := fn()
	_ = w.Close()
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data), runErr
}

// stubAncestry swaps package-level processAncestry; tests using it must stay sequential (no t.Parallel).
func stubAncestry(t *testing.T, chain []string) {
	t.Helper()
	orig := processAncestry
	processAncestry = func() []string {
		out := make([]string, len(chain))
		copy(out, chain)
		return out
	}
	t.Cleanup(func() { processAncestry = orig })
}

func isolateAmbientEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PASEO_HOME",
		"NEXT_PROMPT_T3_STATE",
		"LODY_DATA_DIR",
		"APPDATA",
		"NEXT_PROMPT_LODY_RUNTIMES",
		"NEXT_PROMPT_LODY_ACP_BIN",
		"NP_SHADOW_LODY_RUNTIMES",
		"NP_SHADOW_LODY_ACP_BIN",
	} {
		t.Setenv(key, "")
	}
}

func clearModelEnv(t *testing.T) {
	t.Helper()
	isolateAmbientEnv(t)
	for _, key := range []string{"NEXT_PROMPT_MODEL", "NP_SHADOW_MODEL", "NEXT_PROMPT_JUDGE", "NP_SHADOW_JUDGE",
		"NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE"} {
		t.Setenv(key, "")
	}
}

func paddingEvents(t *testing.T, size int, ts float64) []byte {
	t.Helper()
	var buf bytes.Buffer
	pad := strings.Repeat("x", 2000)
	for i := 0; buf.Len() < size; i++ {
		line, err := json.Marshal(record{"v": 1, "kind": "judge", "sid": fmt.Sprintf("other-%d", i), "ts": ts, "note": pad})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(line, '\n'))
	}
	return buf.Bytes()
}
