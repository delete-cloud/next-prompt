// Package testutil shares isolated fixtures across the domain and CLI tests.
package testutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

func PutInstallFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- fixtures

func WritePolicyConfig(t *testing.T, a store.App, raw string) {
	t.Helper()
	if err := os.MkdirAll(a.Data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Path("config.json"), []byte(raw+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// policyModel is a stub model endpoint. With block set, each request waits for Release (or for the
// client to go away) and signals entered first.
type policyModel struct {
	Calls   atomic.Int32
	entered chan struct{}
	Release chan struct{}
}

func NewPolicyModel(t *testing.T, suggestion string, block bool) *policyModel {
	t.Helper()
	m := &policyModel{entered: make(chan struct{}, 8), Release: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		m.Calls.Add(1)
		if block {
			m.entered <- struct{}{}
			select {
			case <-m.Release:
			case <-req.Context().Done():
				return
			}
		}
		fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, "<next>"+suggestion+"</next>")
	}))
	t.Cleanup(func() {
		select {
		case <-m.Release:
		default:
			close(m.Release)
		}
		server.Close()
	})
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	t.Setenv("NEXT_PROMPT_TOKEN", "fixture")
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	return m
}

func (m *policyModel) WaitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-m.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model was never called")
	}
}

func QuietHostEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"NEXT_PROMPT_SHIM", "NP_SHADOW_SHIM", "NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE",
		"LODY_TITLE_AGENT", "GROK_SESSION_ID", "GROK_HOOK_EVENT"} {
		t.Setenv(name, "")
	}
	StubAncestry(t, nil)
}

func AssertAbsent(t *testing.T, a store.App, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Stat(a.Path(name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s must not exist (err=%v)", name, err)
		}
	}
}

func EventKinds(t *testing.T, a store.App) []string {
	t.Helper()
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range events {
		kinds = append(kinds, store.Str(e["kind"]))
	}
	return kinds
}

func FreshApp(t *testing.T) store.App {
	t.Helper()
	dir := t.TempDir()
	return store.App{Home: filepath.Join(dir, "home"), Data: filepath.Join(dir, "data")}
}

func RuntimeCLIApp(t *testing.T) store.App {
	t.Helper()
	a := ScratchApp(t)
	t.Setenv("HOME", a.Home)
	t.Setenv("USERPROFILE", a.Home)
	t.Setenv("APPDATA", filepath.Join(a.Home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(a.Home, "AppData", "Local"))
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("NEXT_PROMPT_BIN", "")
	t.Setenv("PASEO_HOME", "")
	t.Setenv("HERDR_APP_HOME", "")
	t.Setenv("ALMA_PLUGINS_DIR", "")
	t.Setenv("NEXT_PROMPT_T3_STATE", "")
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, ".lody"))
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(a.Home, ".lody", "agent-binaries"))
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(a.Home, ".lody", "acp-bin"))
	return a
}

func MustReadRuntimeFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func ScratchApp(t *testing.T) store.App {
	t.Helper()
	dir := t.TempDir()
	a := store.App{Home: dir, Data: filepath.Join(dir, "data")}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return a
}

func CaptureStdout(t *testing.T, fn func() error) (string, error) {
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

// StubAncestry swaps package-level processAncestry; tests using it must stay sequential (no t.Parallel).
func StubAncestry(t *testing.T, chain []string) {
	t.Helper()
	orig := store.ProcessAncestry
	store.ProcessAncestry = func() []string {
		out := make([]string, len(chain))
		copy(out, chain)
		return out
	}
	t.Cleanup(func() { store.ProcessAncestry = orig })
}

func IsolateAmbientEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PASEO_HOME",
		"HERDR_APP_HOME",
		"ALMA_PLUGINS_DIR",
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

func ClearModelEnv(t *testing.T) {
	t.Helper()
	IsolateAmbientEnv(t)
	for _, key := range []string{"NEXT_PROMPT_MODEL", "NP_SHADOW_MODEL", "NEXT_PROMPT_JUDGE", "NP_SHADOW_JUDGE",
		"NEXT_PROMPT_DISABLE", "NP_SHADOW_DISABLE"} {
		t.Setenv(key, "")
	}
}

func PaddingEvents(t *testing.T, size int, ts float64) []byte {
	t.Helper()
	var buf bytes.Buffer
	pad := strings.Repeat("x", 2000)
	for i := 0; buf.Len() < size; i++ {
		line, err := json.Marshal(store.Record{"v": 1, "kind": "judge", "sid": fmt.Sprintf("other-%d", i), "ts": ts, "note": pad})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(line, '\n'))
	}
	return buf.Bytes()
}
