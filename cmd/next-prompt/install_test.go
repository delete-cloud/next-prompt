package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func putInstallFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatal(err)
	}
}

func TestHostHookRewriteAndBackup(t *testing.T) {
	a := scratchApp(t)
	for _, host := range a.hostHooks() {
		t.Run(host.source, func(t *testing.T) {
			const other = "echo '<内容>'"
			original := "{\n\t\"keep\" : 9007199254740993,\n\t\"hooks\" : {\"Stop\":[{\"matcher\":\"*\",\"hooks\":[{\"command\":\"" + other + "\"},{\"command\":\"python next_prompt.py hook\"}]}]},\n\t\"next-prompt\" : {\"old\":true},\n\t\"np-shadow\" : {\"old\":true}\n}\n"
			path := host.path
			putInstallFixture(t, path, original, 0640)
			installBackup := t.TempDir()
			exe := filepath.Join(a.home, "bin directory", "next-prompt")
			if _, err := a.editHostHook(host, exe, installBackup, false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cmdBuf bytes.Buffer
			enc := json.NewEncoder(&cmdBuf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(formatHookCommand(exe, host.source, runtime.GOOS)); err != nil {
				t.Fatal(err)
			}
			command := bytes.TrimSuffix(cmdBuf.Bytes(), []byte("\n"))
			if !bytes.Contains(got, []byte("\n\t\"keep\" : 9007199254740993")) || !bytes.Contains(got, []byte(other)) ||
				!bytes.Contains(got, command) {
				t.Fatalf("lost indentation, raw data, or hook command: %s", got)
			}
			if host.source != "agy" && strings.Contains(string(got), "python next_prompt.py hook") {
				t.Fatal("legacy hook was not removed")
			}
			files, err := os.ReadDir(installBackup)
			if err != nil || len(files) != 1 {
				t.Fatalf("backup entries: %v, %v", files, err)
			}
			before, err := os.ReadFile(filepath.Join(installBackup, files[0].Name()))
			if err != nil || string(before) != original {
				t.Fatal("backup did not preserve original bytes")
			}
			if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0640 {
				t.Fatalf("file mode changed: %v, %v", info, err)
			}
			idempotent := t.TempDir()
			info, _ := os.Stat(path)
			if _, err := a.editHostHook(host, exe, idempotent, false); err != nil {
				t.Fatal(err)
			}
			again, err := os.Stat(path)
			if err != nil || !os.SameFile(info, again) {
				t.Fatal("repeated install rewrote the file")
			}
			if _, err := a.editHostHook(host, exe, t.TempDir(), true); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil || bytes.Contains(after, command) || !strings.Contains(string(after), other) {
				t.Fatalf("uninstall altered other hooks: %s, %v", after, err)
			}
		})
	}
}

func TestLodyRoots(t *testing.T) {
	a := scratchApp(t)
	for _, name := range []string{"LODY_DATA_DIR", "NEXT_PROMPT_LODY_RUNTIMES", "NEXT_PROMPT_LODY_ACP_BIN", "NP_SHADOW_LODY_RUNTIMES", "NP_SHADOW_LODY_ACP_BIN"} {
		t.Setenv(name, "")
	}
	check := func(root, rt, reg string) {
		t.Helper()
		runtime, registry := a.lodyRoots()
		if runtime != filepath.Join(root, rt) || registry != filepath.Join(root, reg) {
			t.Fatalf("runtime=%q registry=%q", runtime, registry)
		}
	}
	check(a.home, ".lody/agent-binaries", ".lody/acp-bin")
	data := filepath.Join(a.home, "lody-data")
	t.Setenv("LODY_DATA_DIR", data)
	check(data, "agent-binaries", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_RUNTIMES", filepath.Join(a.home, "rt"))
	check(a.home, "rt", "acp-bin")
	t.Setenv("NEXT_PROMPT_LODY_ACP_BIN", filepath.Join(a.home, "reg"))
	check(a.home, "rt", "reg")
}

func TestClaudeReleaseOrder(t *testing.T) {
	for _, pair := range [][2]string{
		{"2.1.99", "2.1.331"},
		{"2.1.331-rc.2", "2.1.331-rc.10"},
		{"2.1.331-rc.9", "2.1.331"},
		{"2.1.331-1", "2.1.331-alpha"},
	} {
		a, b := claudeReleasePattern.FindStringSubmatch(pair[0]), claudeReleasePattern.FindStringSubmatch(pair[1])
		if a == nil || b == nil || compareClaudeRelease(a, b) >= 0 {
			t.Errorf("misordered releases: %v", pair)
		}
	}
}

func TestReportPairsNativeBeforeOrAfterPrimary(t *testing.T) {
	fixture := []record{
		{"kind": "stop", "sid": "s", "stop_id": "stop", "ts": 10.0},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "原生", "model_id": nativeClaudeModel},
		{"kind": "prompt", "sid": "s", "prompt": "原生"},
		{"kind": "prediction", "stop_id": "stop", "text": "另外一个"},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "另一条"},
	}
	serialized, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []record
	if err := json.Unmarshal(serialized, &parsed); err != nil {
		t.Fatal(err)
	}
	pairs, dangling := reportPairs(parsed, 1)
	if len(pairs) != 1 || dangling != 0 || !reflect.DeepEqual(pairs[0].alternatives, []record{parsed[1], parsed[4]}) ||
		str(pairs[0].primary["text"]) != "另外一个" || reportMatch("ＡＰＩ！", "api") != "exact" ||
		reportMatch("继续跑测试", "继续跑一个测试") != "near" {
		t.Fatalf("historical pair: %v dangling=%d", pairs, dangling)
	}
}

func TestUTF8BOMStrippedFromJSONInputs(t *testing.T) {
	bom := "\xef\xbb\xbf"
	rec, err := readObject(strings.NewReader(bom+`{"hook_event_name":"UserPromptSubmit","prompt":"hi"}`), true)
	if err != nil || str(rec["prompt"]) != "hi" {
		t.Fatalf("readObject with BOM: rec=%v err=%v", rec, err)
	}
	empty, err := readObject(strings.NewReader(bom+" \r\n"), true)
	if err != nil || len(empty) != 0 {
		t.Fatalf("readObject BOM-only: rec=%v err=%v", empty, err)
	}
	cfg, err := decodeInstallConfig("settings.json", []byte(bom+`{"hooks":{}}`))
	if err != nil || object(cfg["hooks"]) == nil {
		t.Fatalf("decodeInstallConfig with BOM: cfg=%v err=%v", cfg, err)
	}
	home := t.TempDir()
	a := app{home: home, data: home}
	if err := os.WriteFile(a.path("config.json"), []byte(bom+`{"disabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.loadConfig()
	if err != nil || string(loaded["disabled"]) != "true" {
		t.Fatalf("loadConfig with BOM: cfg=%v err=%v", loaded, err)
	}
}
