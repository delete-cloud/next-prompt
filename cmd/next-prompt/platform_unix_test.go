//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	assets "github.com/delete-cloud/next-prompt"
)

func TestPythonEventLock(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the cross-language flock check")
	}
	a := scratchApp(t)
	if err := a.append(record{"kind": "start", "sid": "initial"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "-c", `
import fcntl, json, sys
with open(sys.argv[1], "a", encoding="utf-8") as events:
    fcntl.flock(events, fcntl.LOCK_EX)
    print("locked", flush=True)
    sys.stdin.read(1)
    events.write(json.dumps({"kind": "prompt", "sid": "python", "prompt": "中文"}, ensure_ascii=False) + "\n")
`, a.path("events.jsonl"))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	if ready, err := bufio.NewReader(output).ReadString('\n'); ready != "locked\n" || err != nil {
		t.Fatalf("Python lock handshake failed: %v", err)
	}
	type readResult struct {
		events []record
		err    error
	}
	reading := make(chan readResult, 1)
	writing := make(chan error, 1)
	go func() {
		events, err := a.events(0)
		reading <- readResult{events, err}
	}()
	go func() { writing <- a.append(record{"kind": "start", "sid": "go"}) }()
	select {
	case <-reading:
		t.Fatal("Go read completed before Python released the exclusive flock")
	case <-writing:
		t.Fatal("Go append completed before Python released the exclusive flock")
	case <-time.After(100 * time.Millisecond):
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case read := <-reading:
		if read.err != nil || len(read.events) < 2 || read.events[1]["sid"] != "python" || read.events[1]["prompt"] != "中文" {
			t.Fatalf("locked snapshot = %#v, %v", read.events, read.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-writing:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	events, err := a.events(0)
	if err != nil || len(events) != 3 || events[2]["sid"] != "go" {
		t.Fatalf("events after both writes = %#v, %v", events, err)
	}
}

func TestStdioProxyExitsBoundedlyOnHostDisconnect(t *testing.T) {
	// Spawn a child that emits two lines (so the second hits EPIPE after the host closes
	// stdout) and then sleeps while ignoring stdin EOF.
	script := filepath.Join(t.TempDir(), "stub-agent.sh")
	body := "#!/bin/sh\necho first\nsleep 0.05\necho second\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	var calls int
	start := time.Now()
	code := runStdioProxy("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func(line []byte) error {
		calls++
		if calls >= 2 {
			return syscall.EPIPE
		}
		return nil
	}, func() {}, func() {})
	elapsed := time.Since(start)
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("proxy hung on host disconnect: took %s (code=%d)", elapsed, code)
	}
	if code == 0 {
		t.Fatalf("expected non-zero exit code on broken host pipe, got 0")
	}
}

// A child that ignores SIGTERM is killed after the grace periods, so teardown stays bounded.
func TestStdioProxyKillsChildIgnoringSIGTERM(t *testing.T) {
	script := filepath.Join(t.TempDir(), "stubborn-agent.sh")
	body := "#!/bin/sh\ntrap '' TERM\necho first\nexec sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	code := runStdioProxy("test-proxy", []string{"/bin/sh", script}, func([]byte) {}, func([]byte) error {
		return syscall.EPIPE
	}, func() {}, func() {})
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("teardown took %s", elapsed)
	}
	if code != 128+int(syscall.SIGPIPE) {
		t.Fatalf("exit code = %d, want %d", code, 128+int(syscall.SIGPIPE))
	}
}

func TestResolveInstallExecutable(t *testing.T) {
	root := t.TempDir()
	cellar := filepath.Join(root, "opt/homebrew/Cellar/next-prompt/1.0/bin/next-prompt")
	brew := filepath.Join(root, "opt/homebrew/bin/next-prompt")
	local := filepath.Join(root, "home/.local/bin/next-prompt")
	putInstallFixture(t, cellar, "binary", 0755)
	for _, link := range []string{brew, local} {
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(cellar, link); err != nil {
			t.Fatal(err)
		}
	}
	override := filepath.Join(root, "override bin", "next-prompt")
	missing := filepath.Join(root, "missing")
	nonExecutable := filepath.Join(root, "non-executable")
	putInstallFixture(t, override, "different binary", 0755)
	putInstallFixture(t, nonExecutable, "non-executable", 0644)
	for _, tc := range []struct {
		name, binEnv, arg0, exe, look, want string
		errorText                           string
	}{
		{name: "Homebrew absolute argv", arg0: brew, exe: cellar, want: brew},
		{name: "Homebrew on PATH", arg0: "next-prompt", exe: cellar, look: brew, want: brew},
		{name: "local bin on PATH", arg0: "next-prompt", exe: cellar, look: local, want: local},
		{name: "unrelated argv", arg0: override, exe: brew, want: brew},
		{name: "missing argv", arg0: "not-found", exe: local, want: local},
		{name: "explicit override", binEnv: filepath.Dir(override) + "/./next-prompt", arg0: brew, exe: cellar, want: override},
		{name: "symlink override", binEnv: brew, exe: override, want: brew},
		{name: "missing override", binEnv: missing, arg0: brew, exe: cellar, errorText: missing},
		{name: "directory override", binEnv: root, arg0: brew, exe: cellar, errorText: "executable regular file"},
		{name: "non-executable override", binEnv: nonExecutable, arg0: brew, exe: cellar, errorText: "executable regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveInstallExecutable(tc.binEnv, tc.arg0, tc.exe, func(name string) (string, error) {
				if tc.binEnv != "" || strings.ContainsRune(tc.arg0, filepath.Separator) || name != tc.arg0 {
					t.Fatalf("unexpected PATH lookup for %q", name)
				}
				if tc.look == "" {
					return "", exec.ErrNotFound
				}
				return tc.look, nil
			})
			if tc.errorText != "" {
				if got != "" || err == nil || !strings.Contains(err.Error(), "NEXT_PROMPT_BIN") ||
					!strings.Contains(err.Error(), tc.errorText) {
					t.Fatalf("got path %q and error %v, want NEXT_PROMPT_BIN error containing %q", got, err, tc.errorText)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("resolved %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestMaterializeRuntime(t *testing.T) {
	a := runtimeCLIApp(t)
	exe := filepath.Join(a.home, "bin dir with 'quote' and $sign", "next-prompt")
	putInstallFixture(t, exe, "#!/bin/sh\nprintf '%s\\n' \"$@\"\n", 0755)
	putInstallFixture(t, a.path("bin/np-t3"), "checkout file", 0755)
	putInstallFixture(t, a.path("bin/t3-np"), "legacy checkout file", 0755)
	lody := filepath.Join(a.home, "lody state")
	t.Setenv("LODY_DATA_DIR", lody)
	if err := a.materializeRuntime(exe); err != nil {
		t.Fatal(err)
	}
	plat := lodyPlatform(runtime.GOOS, runtime.GOARCH)
	canonicalLaunchers := map[string][]string{
		"lody/agy":   {"acp-shim", "--source", "agy", "--real", lody + "/agent-binaries/antigravity/*/" + plat + "/agy:" + a.home + "/.local/bin/agy", "--"},
		"lody/devin": {"acp-shim", "--source", "devin", "--real", lody + "/agent-binaries/devin/*/" + plat + "/bin/devin:/opt/homebrew/bin/devin", "--"},
		"t3/devin":   {"acp-shim", "--source", "devin", "--real", a.home + "/.local/bin/devin:/opt/homebrew/bin/devin", "--"},
		"t3/agy":     {"acp-shim", "--source", "agy", "--real", a.home + "/.local/bin/agy:/opt/homebrew/bin/agy", "--"},
		"np-claude":  {"claude-shim"},
		"np-acp":     {"np-acp"},
	}
	compatLauncherAliases := map[string]string{
		"agy":       "lody/agy",
		"devin":     "lody/devin",
		"claude-np": "np-claude",
		"t3-devin":  "t3/devin",
	}
	embedded := map[string]fs.FS{
		"t3-adapter/hook.mjs":                assets.T3AdapterFS,
		"t3-adapter/patch.mjs":               assets.T3AdapterFS,
		"paseo-plugin/paseo-plugin.json":     assets.PaseoPluginFS,
		"paseo-plugin/OVERVIEW.md":           assets.PaseoPluginFS,
		"paseo-plugin/index.client.tsx":      assets.PaseoPluginFS,
		"paseo-plugin/index.server.ts":       assets.PaseoPluginFS,
		"paseo-plugin/server/turn.ts":        assets.PaseoPluginFS,
		"paseo-plugin/shared/suggestions.ts": assets.PaseoPluginFS,
	}
	runtimeDir := a.path("runtime")
	files := make(map[string]os.FileInfo)
	if err := filepath.WalkDir(runtimeDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(runtimeDir, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[name] = info
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Canonical launchers + compat launcher aliases + embedded assets + bin/np-t3 + bin/t3-np + .manifest.json
	if len(files) != len(canonicalLaunchers)+len(compatLauncherAliases)+len(embedded)+3 {
		t.Fatalf("unexpected runtime file set (%d): %v", len(files), files)
	}
	check := func(name string, mode os.FileMode) []byte {
		t.Helper()
		info := files[name]
		if info == nil || info.Mode() != mode {
			t.Fatalf("%s: expected regular file with mode %o, got %v", name, mode, info)
		}
		data := mustReadRuntimeFile(t, filepath.Join(runtimeDir, name))
		for _, forbidden := range []string{"NEXT_PROMPT_REPO", "$HOME/.local/share/next-prompt/bin/next-prompt"} {
			if bytes.Contains(data, []byte(forbidden)) {
				t.Fatalf("%s contains %q", name, forbidden)
			}
		}
		return data
	}
	check(runtimeManifestName, 0600)
	for name, source := range embedded {
		want, err := fs.ReadFile(source, name)
		if err != nil {
			t.Fatal(err)
		}
		if got := check(name, 0644); !bytes.Equal(got, want) {
			t.Fatalf("%s differs from its embedded file", name)
		}
	}
	if got := check("bin/np-t3", 0755); !bytes.Equal(got, assets.T3LauncherScript) {
		t.Fatal("np-t3 differs from its embedded file")
	}
	if alias := check("bin/t3-np", 0755); !bytes.Contains(alias, []byte(`exec "$dir/np-t3" "$@"`)) {
		t.Fatalf("bin/t3-np does not delegate to np-t3:\n%s", alias)
	}
	for name, args := range canonicalLaunchers {
		rel := "launchers/" + name
		script := check(rel, 0755)
		if !bytes.Contains(script, []byte("bin="+shellQuote(exe)+"\n")) {
			t.Errorf("%s does not safely quote the fallback executable", rel)
		}
		out, err := exec.Command(filepath.Join(runtimeDir, rel), "argument with spaces", "$HOME").CombinedOutput()
		want := strings.Join(append(args, "argument with spaces", "$HOME"), "\n") + "\n"
		if err != nil || string(out) != want {
			t.Errorf("%s output %q, %v, want %q", rel, out, err, want)
		}
	}
	for aliasName, targetName := range compatLauncherAliases {
		rel := "launchers/" + aliasName
		script := check(rel, 0755)
		if !bytes.Contains(script, []byte(`exec "$dir/`+targetName+`" "$@"`)) {
			t.Errorf("%s does not delegate to %s:\n%s", rel, targetName, script)
		}
		if ok, err := isACPLauncher(filepath.Join(runtimeDir, rel)); err != nil || !ok {
			t.Errorf("%s not recognized by isACPLauncher: ok=%v err=%v", rel, ok, err)
		}
		args := canonicalLaunchers[targetName]
		want := strings.Join(append(append([]string(nil), args...), "argument with spaces", "$HOME"), "\n") + "\n"
		out, err := exec.Command(filepath.Join(runtimeDir, rel), "argument with spaces", "$HOME").CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("compat alias %s output %q, %v, want %q", rel, out, err, want)
		}
		// Also verify symlinked invocation of the compat alias works.
		symlinkPath := filepath.Join(t.TempDir(), aliasName)
		if err := os.Symlink(filepath.Join(runtimeDir, rel), symlinkPath); err != nil {
			t.Fatal(err)
		}
		outSym, err := exec.Command(symlinkPath, "argument with spaces", "$HOME").CombinedOutput()
		if err != nil || string(outSym) != want {
			t.Errorf("symlinked compat alias %s output %q, %v, want %q", rel, outSym, err, want)
		}
	}
	override := filepath.Join(a.home, "space in override", "next-prompt")
	putInstallFixture(t, override, "#!/bin/sh\nprintf 'override %s\\n' \"$1\"\n", 0755)
	t.Setenv("NEXT_PROMPT_BIN", override)
	for _, rel := range []string{"launchers/np-acp", "launchers/np-claude", "launchers/claude-np"} {
		out, err := exec.Command(filepath.Join(runtimeDir, rel)).CombinedOutput()
		want := "override np-acp\n"
		if rel != "launchers/np-acp" {
			want = "override claude-shim\n"
		}
		if err != nil || string(out) != want {
			t.Fatalf("%s override output %q, %v, want %q", rel, out, err, want)
		}
	}
	if err := a.materializeRuntime(exe); err != nil {
		t.Fatal(err)
	}
	for name, before := range files {
		after, err := os.Stat(filepath.Join(runtimeDir, name))
		if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Errorf("repeated materialization touched %s: %v", name, err)
		}
	}
	if got := string(mustReadRuntimeFile(t, a.path("bin/np-t3"))); got != "checkout file" {
		t.Fatalf("materialization wrote to the checkout bin/np-t3: %q", got)
	}
	if got := string(mustReadRuntimeFile(t, a.path("bin/t3-np"))); got != "legacy checkout file" {
		t.Fatalf("materialization wrote to the checkout bin/t3-np: %q", got)
	}

	hook := filepath.Join(runtimeDir, "t3-adapter/hook.mjs")
	if err := os.Chmod(hook, 0600); err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(runtimeDir, "t3-adapter/patch.mjs")
	stalePatch := []byte("obsolete patch")
	if err := os.WriteFile(patch, stalePatch, 0644); err != nil {
		t.Fatal(err)
	}
	// Record the stale hash in the previous manifest so materialization treats it as a managed older asset.
	manifestPath := filepath.Join(runtimeDir, runtimeManifestName)
	var manifest runtimeManifest
	if err := json.Unmarshal(mustReadRuntimeFile(t, manifestPath), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Files["t3-adapter/patch.mjs"] = sha256Hex(stalePatch)
	updatedManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, append(updatedManifest, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.materializeRuntime(exe); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(hook); err != nil || info.Mode() != 0644 {
		t.Fatalf("materialization did not repair file mode: %v, %v", info, err)
	}
	want, err := fs.ReadFile(assets.T3AdapterFS, "t3-adapter/patch.mjs")
	if err != nil || !bytes.Equal(mustReadRuntimeFile(t, patch), want) {
		t.Fatalf("materialization did not refresh stale bytes: %v", err)
	}
}

func TestResolveInstallExecutableNormalizesRelativeLookPath(t *testing.T) {
	root := t.TempDir()
	realBin := filepath.Join(root, "cellar", "next-prompt")
	putInstallFixture(t, realBin, "bin", 0755)
	linkDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(linkDir, "next-prompt")
	if err := os.Symlink(realBin, linkPath); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	got, err := resolveInstallExecutable("", "next-prompt", realBin, func(string) (string, error) {
		return filepath.Join(".", "bin", "next-prompt"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	expectedAbs, err := filepath.Abs(filepath.Join(".", "bin", "next-prompt"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || got != expectedAbs {
		t.Fatalf("got %q, want absolute symlink path %q", got, expectedAbs)
	}
}
func TestACPManagedVersionRunnerAndOriginal(t *testing.T) {
	root := t.TempDir()
	put := func(name, contents string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	old := put("v9/agent.mjs", "older", 0700)
	put("v10/agent.mjs", "# next-prompt: launcher for Lody's agent", 0700)
	original := put("v10/agent.next-prompt-orig.mjs", "original", 0600)
	put("v30/agent.mjs", "# next-prompt: launcher with missing original", 0700)
	put("v40/agent.next-prompt.tmp.mjs", "incomplete", 0700)
	spec := filepath.Join(root, "v*/agent*.mjs")
	if got := resolveManagedACP(spec, false, nil); got != original {
		t.Fatalf("runner resolved %q, want %q", got, original)
	}
	if got := resolveManagedACP(spec, true, nil); got != old {
		t.Fatalf("executable resolved %q, want %q", got, old)
	}
	if got := resolveManagedACP(old+string(os.PathListSeparator)+spec, false, nil); got != old {
		t.Fatalf("earlier spec entry was ignored: %q", got)
	}
}

func TestACPCustomLookupIgnoresOwnAliasesAndReturns126(t *testing.T) {
	root := t.TempDir()
	self := filepath.Join(root, "self")
	if err := os.WriteFile(self, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"first", "second", "third"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "first", "agent")
	if err := os.Link(self, alias); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(root, "second", "agent")
	if err := os.WriteFile(launcher, []byte("# next-prompt: launcher"), 0700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "third", "agent")
	if err := os.WriteFile(real, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(root, "first")+string(os.PathListSeparator)+
		filepath.Join(root, "second")+string(os.PathListSeparator)+filepath.Join(root, "third"))
	if path, status := findCustomACP("agent", info); path != real || status != 126 {
		t.Fatalf("non-executable lookup = %q, %d", path, status)
	}
	if err := os.Chmod(real, 0700); err != nil {
		t.Fatal(err)
	}
	if path, status := findCustomACP("agent", info); path != real || status != 0 {
		t.Fatalf("filtered lookup = %q, %d", path, status)
	}
	if _, status := findCustomACP(alias, info); status != 127 {
		t.Fatalf("explicit alias got status %d", status)
	}
}
func TestLodyRegistryCandidateTable(t *testing.T) {
	expected := strings.Fields("amp-acp autohand cortex-code corust-agent crow-cli gitlab-duo harn kimchi kiro muse-code opencode-v2 poolside vtcode")
	if len(lodyRegistryCommand) != len(expected) {
		t.Fatalf("invalid command table size: %d", len(lodyRegistryCommand))
	}
	for _, id := range expected {
		if lodyRegistryCommand[id] == "" || includes(lodyExcluded, id) {
			t.Errorf("invalid binary registry ID %q", id)
		}
	}
	for _, tc := range []struct {
		id, selected string
		decoys       []string
	}{
		{"poolside", "pool-darwin-arm64", []string{"pool-helper", "bin/pool", "libpool.dylib", "pool-darwin-arm64.next-prompt-orig", "pool-darwin-arm64.next-prompt.tmp"}},
		{"gitlab-duo", "duo-darwin-arm64", []string{"duo-helper", "gitlab-duo-helper", "bin/duo", "libduo.dylib", "duo-darwin-arm64.next-prompt-orig", "duo-darwin-arm64.next-prompt.tmp"}},
		{"cortex-code", "coco-1.0.73+180-darwin-arm64/cortex", []string{"cortex", "coco-1.0.73+180-darwin-arm64/cortex-helper", "coco-1.0.73+180-darwin-arm64/bin/cortex"}},
		{"kiro", "kirocli/bin/kiro-cli", []string{"kiro", "kirocli/bin/kiro-cli-chat"}},
		{"kimchi", "bin/kimchi", []string{"kimchi", "bin/kimchi-helper"}},
		{"vtcode", "", []string{"vtcode.real", "another"}},
		{"future-agent", "future-agent", []string{"helper"}},
		{"ambiguous", "", []string{"alpha", "beta"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			dir := t.TempDir()
			var selected string
			if tc.selected != "" {
				selected = filepath.Join(dir, tc.selected)
				putInstallFixture(t, selected, "real", 0700)
			}
			for _, name := range tc.decoys {
				putInstallFixture(t, filepath.Join(dir, name), "decoy", 0700)
			}
			if got := lodyRegistryEntry(tc.id, dir); got != selected {
				t.Fatalf("entry=%q want=%q", got, selected)
			}
			if tc.id == "poolside" {
				link := filepath.Join(dir, "pool-linux-x64")
				if err := os.Symlink(selected, link); err != nil {
					t.Fatal(err)
				}
				if got := lodyRegistryEntry(tc.id, dir); got != selected {
					t.Fatalf("symlink was treated as a second candidate: %q", got)
				}
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				putInstallFixture(t, link, "second", 0700)
				if got := lodyRegistryEntry(tc.id, dir); got != "" {
					t.Fatalf("ambiguity was ignored: %q", got)
				}
			}
		})
	}
}

func TestLodyLinkRechecksAndRewriteKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent")
	original := originalACPPath(path)
	putInstallFixture(t, path, "real agent", 0751)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, original); err != nil {
		t.Fatal(err)
	}
	putInstallFixture(t, path, "#!/bin/sh\n# "+lodyLauncherMark+" agent, legacy fixture.\n", 0755)
	link := filepath.Join(dir, "staged")
	if linked, err := stageLodyOriginal(path, link, info); linked || err != nil || exists(link) {
		t.Fatalf("linked a concurrently installed launcher: %v, %v", linked, err)
	}
	entry := lodyEntry{source: "agent", version: "1", path: path, always: true}
	if done, err := wrapLody("/fixture/next-prompt", entry); err != nil || done != "launcher updated" {
		t.Fatalf("upgrade = %q, %v", done, err)
	}
	backup, err := os.Stat(original)
	if err != nil || !os.SameFile(backup, info) {
		t.Fatal("upgrading replaced the original file")
	}
	if done, err := restoreLody(path); err != nil || done != "original restored" {
		t.Fatalf("restore = %q, %v", done, err)
	}
	restored, err := os.Stat(path)
	if err != nil || !os.SameFile(restored, info) || restored.Mode().Perm() != 0751 || exists(original) {
		t.Fatal("uninstall failed to restore original identity")
	}
}

func TestLinuxPasteNoStderrLeakAndRecordsAccepted(t *testing.T) {
	const helperEnv = "NEXT_PROMPT_TEST_LINUX_PASTE_HELPER"
	if os.Getenv(helperEnv) == "1" {
		a := app{home: os.Getenv("HOME"), data: os.Getenv("NEXT_PROMPT_HOME")}
		status, err := a.paste(3600, "")
		if err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
		}
		os.Exit(status)
	}
	if runtime.GOOS != "linux" {
		t.Skip("Linux clipboard paste test only runs on Linux")
	}

	a := scratchApp(t)
	now := timestamp(time.Now())
	if err := a.append(
		record{"v": 1, "kind": "stop", "source": "claude", "sid": "s1", "stop_id": "st-linux", "ts": now - 1, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "source": "claude", "sid": "s1", "stop_id": "st-linux", "ts": now, "text": "run tests"},
	); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	captured := filepath.Join(t.TempDir(), "clipboard.txt")
	// Fake xclip writes stdin to file and forks a sleeping daemon holding fd 2 open;
	// if paste passed os.Stderr, CombinedOutput in the parent would block until timeout.
	xclip := filepath.Join(binDir, "xclip")
	wrapper := "#!/bin/sh\ncat > " + shellQuote(captured) + "\n(sleep 30) </dev/null >/dev/null &\nexit 0\n"
	if err := os.WriteFile(xclip, []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestLinuxPasteNoStderrLeakAndRecordsAccepted$")
	cmd.Env = append(os.Environ(),
		helperEnv+"=1",
		"HOME="+a.home,
		"NEXT_PROMPT_HOME="+a.data,
		"WAYLAND_DISPLAY=",
		"PATH="+binDir+":"+os.Getenv("PATH"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("linux paste helper failed (or hung on stderr FD leak): %v, output=%q", err, string(out))
	}
	gotClip, err := os.ReadFile(captured)
	if err != nil || string(gotClip) != "run tests" {
		t.Fatalf("captured clipboard = (%q, %v), want %q", string(gotClip), err, "run tests")
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	foundAccepted := false
	for _, e := range events {
		if e["kind"] == "accepted" && e["stop_id"] == "st-linux" && e["via"] == "paste" {
			foundAccepted = true
		}
	}
	if !foundAccepted {
		t.Fatalf("expected accepted event with via=paste for st-linux, got %+v", events)
	}

	// Failure path: stderr diagnostic from xclip must be surfaced in error and no accepted recorded.
	aFail := scratchApp(t)
	if err := aFail.append(
		record{"v": 1, "kind": "stop", "source": "claude", "sid": "s2", "stop_id": "st-fail", "ts": now - 1, "assistant": "done"},
		record{"v": 1, "kind": "prediction", "source": "claude", "sid": "s2", "stop_id": "st-fail", "ts": now, "text": "retry"},
	); err != nil {
		t.Fatal(err)
	}
	failDir := t.TempDir()
	failXclip := filepath.Join(failDir, "xclip")
	if err := os.WriteFile(failXclip, []byte("#!/bin/sh\necho 'Can not open display' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("PATH", failDir)
	status, pasteErr := aFail.paste(3600, "")
	if status != 1 || pasteErr == nil || !strings.Contains(pasteErr.Error(), "Can not open display") {
		t.Fatalf("failing paste = (%d, %v), want error containing stderr diagnostic", status, pasteErr)
	}
}

func TestNpT3ScriptFixes(t *testing.T) {
	scriptSrc := filepath.Join("..", "..", "bin", "np-t3")
	if _, err := os.Stat(scriptSrc); err != nil {
		t.Fatalf("expected repo bin/np-t3 to exist: %v", err)
	}

	// Build a fake checkout layout + fake T3 Code .app bundle in a temp dir.
	root := t.TempDir()
	fakeRepo := filepath.Join(root, "repo with space")
	fakeBin := filepath.Join(fakeRepo, "bin", "np-t3")
	fakeHook := filepath.Join(fakeRepo, "t3-adapter", "hook.mjs")
	scriptBytes, err := os.ReadFile(scriptSrc)
	if err != nil {
		t.Fatal(err)
	}
	putInstallFixture(t, fakeBin, string(scriptBytes), 0755)
	putInstallFixture(t, fakeHook, "// fake hook\n", 0644)

	fakeApp := filepath.Join(root, "FakeT3.app")
	fakeExe := filepath.Join(fakeApp, "Contents", "MacOS", "FakeT3")
	putInstallFixture(t, filepath.Join(fakeApp, "Contents", "Info.plist"),
		`<?xml version="1.0" encoding="UTF-8"?>`+"\n"+
			`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">`+"\n"+
			`<plist version="1.0"><dict><key>CFBundleVersion</key><string>1.0.0</string></dict></plist>`+"\n",
		0644)
	putInstallFixture(t, fakeExe, `#!/bin/sh
# $1=--import $2=file://.../hook.mjs $3=$ENTRY $4=subcmd ...
hook_arg=$2
shift 3
subcmd=${1:-}
case "$subcmd" in
  hook-check)
    printf 'HOOK=%s\n' "$hook_arg"
    exit 0
    ;;
  pair)
    case "${FAKE_T3_PAIR_MODE:-ok}" in
      ok)
        echo "node_main: noisy warning" >&2
        echo "codesign_util: ignored"
        echo "App link: t3://pair?token=abc"
        exit 0
        ;;
      noise-only)
        echo "node_main: noisy warning" >&2
        echo "codesign_util: ignored"
        exit 0
        ;;
      fail)
        echo "node_main: noisy warning" >&2
        echo "server unreachable" >&2
        exit 7
        ;;
    esac
    ;;
  serve)
    if [ -n "${FAKE_T3_PATH_OUT:-}" ]; then
      printf '%s' "$PATH" > "$FAKE_T3_PATH_OUT"
    fi
    if [ -n "${FAKE_T3_PID_OUT:-}" ]; then
      printf '%s\n' "$$" > "$FAKE_T3_PID_OUT"
    fi
    if [ "${FAKE_T3_SERVE_MODE:-crash}" = "crash" ]; then
      sleep 0.05
      exit 42
    fi
    exec sleep 30
    ;;
esac
`, 0755)

	emptyData := filepath.Join(root, "empty-data")
	baseEnv := []string{
		"HOME=" + filepath.Join(root, "home"),
		"NEXT_PROMPT_HOME=" + emptyData,
		"NP_T3_APP=" + fakeApp,
		"NP_T3_HOME=" + filepath.Join(root, "t3-home"),
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
	}
	if err := os.MkdirAll(filepath.Join(root, "home"), 0700); err != nil {
		t.Fatal(err)
	}

	t.Run("symlinked_invocation_finds_sibling_hook", func(t *testing.T) {
		linkDir := filepath.Join(root, "local-bin")
		if err := os.MkdirAll(linkDir, 0700); err != nil {
			t.Fatal(err)
		}
		// Multi-hop symlink: link2 -> relative link1 -> real fakeBin.
		link1 := filepath.Join(linkDir, "np-t3-hop")
		link2 := filepath.Join(linkDir, "np-t3")
		if err := os.Symlink(fakeBin, link1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("np-t3-hop", link2); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(link2, "hook-check")
		cmd.Env = baseEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("symlinked np-t3 failed: %v\n%s", err, out)
		}
		realHook, err := filepath.EvalSymlinks(fakeHook)
		if err != nil {
			t.Fatal(err)
		}
		wantURL := "HOOK=file://" + strings.ReplaceAll(realHook, " ", "%20") + "\n"
		if string(out) != wantURL {
			t.Fatalf("symlinked np-t3 resolved hook %q, want %q", string(out), wantURL)
		}
	})

	t.Run("materialized_t3_np_compat_alias_delegates_to_np_t3", func(t *testing.T) {
		a := runtimeCLIApp(t)
		if err := a.materializeRuntime("/fixture/next-prompt"); err != nil {
			t.Fatal(err)
		}
		aliasLink := filepath.Join(t.TempDir(), "t3-np")
		if err := os.Symlink(a.path("runtime/bin/t3-np"), aliasLink); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(aliasLink, "hook-check")
		cmd.Env = []string{
			"HOME=" + a.home,
			"NEXT_PROMPT_HOME=" + emptyData, // Force sibling hook resolution via resolved symlink.
			"NP_T3_APP=" + fakeApp,
			"NP_T3_HOME=" + filepath.Join(root, "t3-home-alias"),
			"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("symlinked runtime/bin/t3-np failed: %v\n%s", err, out)
		}
		realHook, err := filepath.EvalSymlinks(a.path("runtime/t3-adapter/hook.mjs"))
		if err != nil {
			t.Fatal(err)
		}
		wantURL := "HOOK=file://" + strings.ReplaceAll(realHook, " ", "%20") + "\n"
		if string(out) != wantURL {
			t.Fatalf("symlinked runtime/bin/t3-np resolved hook %q, want %q", string(out), wantURL)
		}
	})

	t.Run("pair_preserves_exit_code_and_filters_noise", func(t *testing.T) {
		if _, err := os.Stat("/usr/bin/grep"); err != nil {
			t.Skip("/usr/bin/grep unavailable")
		}
		for _, tc := range []struct {
			mode     string
			wantCode int
			wantOut  string
			forbid   string
		}{
			{"ok", 0, "App link: t3://pair?token=abc", "node_main"},
			{"noise-only", 0, "", "node_main"},
			{"fail", 7, "server unreachable", "node_main"},
		} {
			t.Run(tc.mode, func(t *testing.T) {
				cmd := exec.Command(fakeBin, "pair")
				cmd.Env = append(append([]string(nil), baseEnv...), "FAKE_T3_PAIR_MODE="+tc.mode)
				out, err := cmd.CombinedOutput()
				gotCode := 0
				if err != nil {
					if ee, ok := err.(*exec.ExitError); ok {
						gotCode = ee.ExitCode()
					} else {
						t.Fatalf("unexpected exec error: %v", err)
					}
				}
				if gotCode != tc.wantCode {
					t.Fatalf("pair(%s) exit code = %d, want %d (output=%q)", tc.mode, gotCode, tc.wantCode, out)
				}
				if tc.wantOut != "" && !strings.Contains(string(out), tc.wantOut) {
					t.Fatalf("pair(%s) output %q missing %q", tc.mode, out, tc.wantOut)
				}
				if tc.mode == "noise-only" && strings.TrimSpace(string(out)) != "" {
					t.Fatalf("pair(noise-only) output = %q, want empty", out)
				}
				if strings.Contains(string(out), tc.forbid) {
					t.Fatalf("pair(%s) leaked filtered noise %q in %q", tc.mode, tc.forbid, out)
				}
			})
		}
	})

	t.Run("service_strips_zshrc_banners_exits_fast_on_crash_and_reaps_sleeper", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("np-t3 service uses macOS /bin/zsh and /usr/bin/defaults")
		}
		zdot := filepath.Join(root, "zdot")
		wantPath := "/custom/np-test/bin:/usr/bin:/bin"
		putInstallFixture(t, filepath.Join(zdot, ".zshrc"),
			"printf 'Welcome banner!\\033[32m\\nLoaded nvm v22\\npartial line without newline'\n"+
				"export PATH="+shellQuote(wantPath)+"\n",
			0644)

		// 1) Immediate crash with NP_T3_POLL=30: must strip banners from PATH and exit fast with code 42.
		pathOut := filepath.Join(root, "received-path.txt")
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, fakeBin, "service")
		cmd.Env = append(append([]string(nil), baseEnv...),
			"ZDOTDIR="+zdot,
			"NP_T3_POLL=30",
			"FAKE_T3_SERVE_MODE=crash",
			"FAKE_T3_PATH_OUT="+pathOut,
		)
		start := time.Now()
		out, err := cmd.CombinedOutput()
		elapsed := time.Since(start)
		gotCode := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				gotCode = ee.ExitCode()
			} else {
				t.Fatalf("service exec error: %v (%s)", err, out)
			}
		}
		if gotCode != 42 {
			t.Fatalf("service crash exit code = %d, want 42 (elapsed=%s, out=%q)", gotCode, elapsed, out)
		}
		if elapsed > 4*time.Second {
			t.Fatalf("service stalled %s after immediate child crash with NP_T3_POLL=30", elapsed)
		}
		gotPath, err := os.ReadFile(pathOut)
		if err != nil {
			t.Fatalf("read received PATH: %v", err)
		}
		if string(gotPath) != wantPath || strings.ContainsAny(string(gotPath), "\r\n") || strings.Contains(string(gotPath), "Welcome") {
			t.Fatalf("service PATH corrupted by .zshrc stdout: got %q, want %q", string(gotPath), wantPath)
		}

		// 2) SIGTERM during sleep: exits promptly with 0 and kills both child and background sleeper.
		pidOut := filepath.Join(root, "child-pid.txt")
		ctx2, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel2()
		cmd2 := exec.CommandContext(ctx2, fakeBin, "service")
		cmd2.Env = append(append([]string(nil), baseEnv...),
			"ZDOTDIR="+zdot,
			"NP_T3_POLL=30",
			"FAKE_T3_SERVE_MODE=sleep",
			"FAKE_T3_PID_OUT="+pidOut,
		)
		if err := cmd2.Start(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !exists(pidOut) && time.Now().Before(deadline) {
			time.Sleep(30 * time.Millisecond)
		}
		if !exists(pidOut) {
			_ = cmd2.Process.Kill()
			_ = cmd2.Wait()
			t.Fatal("fake t3 serve did not start in time")
		}
		// Give np-t3 a moment to enter its background sleep, then capture its child PIDs (child + sleeper).
		time.Sleep(200 * time.Millisecond)
		var childPIDs []int
		if pgrep, err := exec.LookPath("pgrep"); err == nil {
			if out, err := exec.Command(pgrep, "-P", strconv.Itoa(cmd2.Process.Pid)).Output(); err == nil {
				for _, field := range strings.Fields(string(out)) {
					if pid, convErr := strconv.Atoi(field); convErr == nil {
						childPIDs = append(childPIDs, pid)
					}
				}
			}
		}
		termStart := time.Now()
		if err := cmd2.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := cmd2.Wait(); err != nil {
			t.Fatalf("np-t3 service on SIGTERM failed: %v", err)
		}
		if elapsed := time.Since(termStart); elapsed > 2*time.Second {
			t.Fatalf("np-t3 service took %s to exit after SIGTERM", elapsed)
		}
		// Verify neither fake t3 serve nor the background sleep process was left orphaned.
		for _, pid := range childPIDs {
			deadline := time.Now().Add(500 * time.Millisecond)
			for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if syscall.Kill(pid, 0) == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("orphan child process pid=%d survived SIGTERM to np-t3", pid)
			}
		}
	})
}
