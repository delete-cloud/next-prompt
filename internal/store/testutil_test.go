package store

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func scratchApp(t *testing.T) App {
	t.Helper()
	dir := t.TempDir()
	a := App{Home: dir, Data: filepath.Join(dir, "data")}
	if err := a.EnsureDirs(); err != nil {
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

// Tests swapping ProcessAncestry must stay sequential.
func stubAncestry(t *testing.T, chain []string) {
	t.Helper()
	orig := ProcessAncestry
	ProcessAncestry = func() []string {
		out := make([]string, len(chain))
		copy(out, chain)
		return out
	}
	t.Cleanup(func() { ProcessAncestry = orig })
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
