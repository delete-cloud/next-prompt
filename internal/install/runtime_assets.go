package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	assets "github.com/delete-cloud/next-prompt"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const runtimeManifestName = ".manifest.json"

// Test hook invoked right before writeRuntimeFile replaces a runtime asset.
var beforeRuntimeFileWrite func(name, target string)

type runtimeManifest struct {
	Files map[string]string `json:"files"`
}

type statusLauncherSpec struct {
	Rel, Label, Role, Host string
}

type unixLauncherSpec struct {
	name, comment, body, role, host string
}

type windowsLauncherSpec struct {
	name, command, role, host string
	compat                    bool
}

func unixRuntimeLaunchers(platform string) []unixLauncherSpec {
	return []unixLauncherSpec{
		{"lody/devin", "launcher for Lody's Devin ACP provider.", `lody="${LODY_DATA_DIR:-$HOME/.lody}"
exec "$bin" acp-shim --source devin \
  --real "$lody/agent-binaries/devin/*/` + platform + `/bin/devin:/opt/homebrew/bin/devin" -- "$@"
`, "ACP adapter", "Lody"},
		{"lody/agy", "launcher for Lody's Antigravity ACP provider.", `lody="${LODY_DATA_DIR:-$HOME/.lody}"
exec "$bin" acp-shim --source agy \
  --real "$lody/agent-binaries/antigravity/*/` + platform + `/agy:$HOME/.local/bin/agy" -- "$@"
`, "ACP adapter", "Lody"},
		{"t3/devin", "launcher for T3 Code's Devin ACP provider.", `exec "$bin" acp-shim --source devin \
  --real "$HOME/.local/bin/devin:/opt/homebrew/bin/devin" -- "$@"
`, "ACP adapter", "T3 Code"},
		{"t3/agy", "launcher for T3 Code's Antigravity ACP provider.", `exec "$bin" acp-shim --source agy \
  --real "$HOME/.local/bin/agy:/opt/homebrew/bin/agy" -- "$@"
`, "ACP adapter", "T3 Code"},
		{"np-claude", "Lody Claude Code executable override.", "exec \"$bin\" claude-shim \"$@\"\n", "Claude shim", "Lody"},
		{"np-acp", "executable for a Lody Custom ACP command.", "exec \"$bin\" np-acp \"$@\"\n", "ACP adapter", "Lody"},
	}
}

// Deprecated runtime paths remain in the manifest for existing Lody configs
// and T3 LaunchAgents. This includes the Windows .cmd aliases below.
// Planned removal in v0.3.0 / v1.0.0, after migration to canonical paths.
func unixCompatAliases() []struct{ name, comment, target string } {
	return []struct{ name, comment, target string }{
		{"launchers/claude-np", "launcher compatibility alias for launchers/np-claude.", "np-claude"},
		{"launchers/agy", "launcher compatibility alias for launchers/lody/agy.", "lody/agy"},
		{"launchers/devin", "launcher compatibility alias for launchers/lody/devin.", "lody/devin"},
		{"launchers/t3-devin", "launcher compatibility alias for launchers/t3/devin.", "t3/devin"},
		{"bin/t3-np", "compatibility alias for bin/np-t3.", "np-t3"},
	}
}

func unixCompatAliasScript(comment, target string) []byte {
	script := "#!/bin/sh\n" +
		"# next-prompt: " + comment + "\n" +
		"_self=$0\n" +
		"case \"$_self\" in\n" +
		"  */*) ;;\n" +
		"  *) _resolved=$(command -v -- \"$_self\" 2>/dev/null) && [ -n \"$_resolved\" ] && _self=$_resolved ;;\n" +
		"esac\n" +
		"_hops=0\n" +
		"while [ -L \"$_self\" ] && [ \"$_hops\" -lt 40 ]; do\n" +
		"  _hops=$((_hops + 1))\n" +
		"  _dir=$(CDPATH= cd -- \"$(dirname -- \"$_self\")\" 2>/dev/null && pwd) || break\n" +
		"  _link=$(readlink -- \"$_self\" 2>/dev/null || readlink \"$_self\" 2>/dev/null) || break\n" +
		"  case \"$_link\" in\n" +
		"    /*) _self=$_link ;;\n" +
		"    *) _self=$_dir/$_link ;;\n" +
		"  esac\n" +
		"done\n" +
		"dir=$(CDPATH= cd -- \"$(dirname -- \"$_self\")\" 2>/dev/null && pwd -P) || { echo \"next-prompt: failed to resolve launcher directory for $_self\" >&2; exit 127; }\n" +
		"if [ ! -x \"$dir/" + target + "\" ]; then echo \"next-prompt: launcher target not executable: $dir/" + target + "\" >&2; exit 127; fi\n" +
		"exec \"$dir/" + target + "\" \"$@\"\n"
	return []byte(script)
}

func windowsRuntimeLaunchersFor(platform string) []windowsLauncherSpec {
	devinCmd := `acp-shim --source devin --real "%np_lody%\agent-binaries\devin\*\` + platform + `\bin\devin.exe;%USERPROFILE%\.local\bin\devin.exe" --`
	agyCmd := `acp-shim --source agy --real "%np_lody%\agent-binaries\antigravity\*\` + platform + `\agy.exe;%USERPROFILE%\.local\bin\agy.exe" --`
	return []windowsLauncherSpec{
		// Canonical launchers.
		{name: "lody/devin.cmd", command: devinCmd, role: "ACP adapter", host: "Lody"},
		{name: "lody/agy.cmd", command: agyCmd, role: "ACP adapter", host: "Lody"},
		{name: "np-claude.cmd", command: "claude-shim", role: "Claude shim", host: "Lody"},
		{name: "np-acp.cmd", command: "np-acp", role: "ACP adapter", host: "Lody"},
		// Backwards-compatible aliases.
		{name: "devin.cmd", command: devinCmd, compat: true},
		{name: "agy.cmd", command: agyCmd, compat: true},
		{name: "claude-np.cmd", command: "claude-shim", compat: true},
	}
}

func StatusLaunchersForOS(goos string) []statusLauncherSpec {
	target := platform.LodyPlatform(goos, runtime.GOARCH)
	if goos == "windows" {
		var out []statusLauncherSpec
		for _, l := range windowsRuntimeLaunchersFor(target) {
			if l.compat {
				continue
			}
			out = append(out, statusLauncherSpec{
				Rel:   "launchers/" + l.name,
				Label: l.name,
				Role:  l.role,
				Host:  l.host,
			})
		}
		return out
	}
	var out []statusLauncherSpec
	for _, l := range unixRuntimeLaunchers(target) {
		out = append(out, statusLauncherSpec{
			Rel:   "launchers/" + l.name,
			Label: l.name,
			Role:  l.role,
			Host:  l.host,
		})
	}
	return out
}

func windowsLauncher(exe, command string) []byte {
	body := []string{
		"@echo off",
		"rem next-prompt: launcher (runtime)",
		"setlocal DisableDelayedExpansion",
		`set "np_bin=%NEXT_PROMPT_BIN%"`,
		`if not defined np_bin set "np_bin=` + strings.ReplaceAll(exe, "%", "%%") + `"`,
		`set "np_lody=%LODY_DATA_DIR%"`,
		`if not defined np_lody set "np_lody=%USERPROFILE%\.lody"`,
		`"%np_bin%" ` + command + " %*",
		"exit /b %errorlevel%",
		"",
	}
	return []byte(strings.Join(body, "\r\n"))
}

func materializeRuntime(a store.App, exe string) error {
	lock, err := a.LockRuntime()
	if err != nil {
		return err
	}
	defer lock.Close()
	return materializeRuntimeLocked(a, exe)
}

func materializeRuntimeLocked(a store.App, exe string) error {
	return materializeRuntimeFor(a, exe, runtime.GOOS)
}

type runtimeAssetState struct {
	existed bool
	sha256  string
	info    os.FileInfo
}

type runtimeAsset struct {
	name  string
	data  []byte
	mode  os.FileMode
	state runtimeAssetState
}

func readRuntimeManifest(a store.App) (*runtimeManifest, error) {
	manifest, _, err := readRuntimeManifestWithState(a)
	return manifest, err
}

func readRuntimeManifestWithState(a store.App) (*runtimeManifest, runtimeAssetState, error) {
	root := a.Path("runtime")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, runtimeAssetState{}, nil
	}
	if err != nil {
		return nil, runtimeAssetState{}, err
	}
	if !info.IsDir() {
		return nil, runtimeAssetState{}, fmt.Errorf("runtime asset directory %s is not a directory", root)
	}
	manifestPath := filepath.Join(root, runtimeManifestName)
	manifestInfo, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, runtimeAssetState{}, nil
	}
	if err != nil {
		return nil, runtimeAssetState{}, err
	}
	if !manifestInfo.Mode().IsRegular() {
		return nil, runtimeAssetState{}, fmt.Errorf("runtime manifest %s is not a regular file", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, runtimeAssetState{}, err
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, runtimeAssetState{}, fmt.Errorf("runtime manifest %s: %w", manifestPath, err)
	}
	state := runtimeAssetState{
		existed: true,
		sha256:  store.SHA256Hex(raw),
		info:    manifestInfo,
	}
	return &manifest, state, nil
}

// verifyRuntimeAncestors walks each directory component of relative under a.data, ensuring none
// is a symlink or non-directory. When create is true, missing directories are created (0700).
// It returns (false, nil) only when create is false and an ancestor does not exist.
func verifyRuntimeAncestors(a store.App, relative string, create bool, dirs map[string]struct{}) (bool, error) {
	dir := a.Data
	for _, component := range strings.Split(path.Dir(relative), "/") {
		dir = filepath.Join(dir, component)
		if create {
			if err := os.Mkdir(dir, 0700); err == nil {
				if dirs != nil {
					dirs[dir] = struct{}{}
				}
				continue
			} else if !errors.Is(err, os.ErrExist) {
				return false, err
			}
		}
		// A pre-existing symlink must not redirect asset checks, writes, or removals outside runtime.
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, fmt.Errorf("runtime asset directory %s is not a directory", dir)
		}
		if dirs != nil {
			dirs[dir] = struct{}{}
		}
	}
	return true, nil
}

func checkRuntimeAssetWritable(a store.App, name string, data []byte, existing *runtimeManifest) (runtimeAssetState, error) {
	relative := "runtime/" + name
	ancestorsExist, err := verifyRuntimeAncestors(a, relative, false, nil)
	if err != nil || !ancestorsExist {
		return runtimeAssetState{}, err
	}
	target := a.Path(filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return runtimeAssetState{}, nil
	}
	if err != nil {
		return runtimeAssetState{}, err
	}
	if !info.Mode().IsRegular() {
		return runtimeAssetState{}, fmt.Errorf("runtime asset %s is not a regular file", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return runtimeAssetState{}, err
	}
	currentHash := store.SHA256Hex(current)
	state := runtimeAssetState{
		existed: true,
		sha256:  currentHash,
		info:    info,
	}
	if bytes.Equal(current, data) {
		return state, nil
	}
	if existing != nil {
		if expectedHash, ok := existing.Files[name]; ok && currentHash == expectedHash {
			return state, nil
		}
	}
	return runtimeAssetState{}, fmt.Errorf("runtime asset %s was modified locally or is unmanaged; move or remove it before reinstalling", target)
}

func materializeRuntimeFor(a store.App, exe, goos string) error {
	if err := os.MkdirAll(a.Data, 0700); err != nil {
		return err
	}
	existing, manifestState, err := readRuntimeManifestWithState(a)
	if err != nil {
		return err
	}
	var planned []runtimeAsset
	add := func(name string, data []byte, mode os.FileMode) {
		planned = append(planned, runtimeAsset{name: name, data: data, mode: mode})
	}
	target := platform.LodyPlatform(goos, runtime.GOARCH)
	if goos == "windows" {
		for _, launcher := range windowsRuntimeLaunchersFor(target) {
			add("launchers/"+launcher.name, windowsLauncher(exe, launcher.command), 0755)
		}
	} else {
		bin := "bin=\"${NEXT_PROMPT_BIN:-}\"\n[ -n \"$bin\" ] || bin=" + ShellQuote(exe) + "\n"
		for _, launcher := range unixRuntimeLaunchers(target) {
			script := "#!/bin/sh\n# next-prompt: " + launcher.comment + "\n" + bin + launcher.body
			add("launchers/"+launcher.name, []byte(script), 0755)
		}
	}
	for _, asset := range []struct {
		files fs.FS
		dir   string
	}{
		{assets.T3AdapterFS, "t3-adapter"},
		{assets.PaseoPluginFS, "paseo-plugin"},
		{assets.HerdrModFS, "herdr-mod"},
	} {
		err := fs.WalkDir(asset.files, asset.dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := fs.ReadFile(asset.files, name)
			if err != nil {
				return err
			}
			add(name, data, 0644)
			return nil
		})
		if err != nil {
			return err
		}
	}
	if goos != "windows" {
		add("bin/np-t3", assets.T3LauncherScript, 0755)
		for _, alias := range unixCompatAliases() {
			add(alias.name, unixCompatAliasScript(alias.comment, alias.target), 0755)
		}
	}
	for i := range planned {
		state, err := checkRuntimeAssetWritable(a, planned[i].name, planned[i].data, existing)
		if err != nil {
			return err
		}
		planned[i].state = state
	}
	manifest := runtimeManifest{Files: make(map[string]string, len(planned))}
	for _, asset := range planned {
		if beforeRuntimeFileWrite != nil {
			beforeRuntimeFileWrite(asset.name, a.Path(filepath.FromSlash("runtime/"+asset.name)))
		}
		if err := writeRuntimeFile(a, asset.name, asset.data, asset.mode, asset.state); err != nil {
			return err
		}
		manifest.Files[asset.name] = store.SHA256Hex(asset.data)
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if beforeRuntimeFileWrite != nil {
		beforeRuntimeFileWrite(runtimeManifestName, a.Path(filepath.FromSlash("runtime/"+runtimeManifestName)))
	}
	return writeRuntimeFile(a, runtimeManifestName, append(encoded, '\n'), 0600, manifestState)
}

// removeRuntimeLocked removes only files recorded in runtime/.manifest.json whose current SHA-256
// still matches what install wrote, then prunes empty directories. Unknown, pre-existing, or
// user-modified files inside runtime/ are preserved untouched.
func removeRuntimeLocked(a store.App) (bool, error) {
	manifest, err := readRuntimeManifest(a)
	if err != nil {
		return false, err
	}
	if manifest == nil {
		// Never delete files in a runtime directory without an installer manifest.
		return false, nil
	}
	root := a.Path("runtime")
	manifestPath := filepath.Join(root, runtimeManifestName)
	removed := false
	dirs := map[string]struct{}{root: {}}
	for name, expectedHash := range manifest.Files {
		clean := path.Clean(name)
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			continue
		}
		relative := "runtime/" + clean
		ancestorsExist, aerr := verifyRuntimeAncestors(a, relative, false, dirs)
		if aerr != nil {
			return removed, aerr
		}
		if !ancestorsExist {
			continue
		}
		target := a.Path(filepath.FromSlash(relative))
		st, lerr := os.Lstat(target)
		if errors.Is(lerr, os.ErrNotExist) {
			continue
		}
		if lerr != nil {
			return removed, lerr
		}
		if !st.Mode().IsRegular() {
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return removed, rerr
		}
		if store.SHA256Hex(current) != expectedHash {
			// User modified this file after install; preserve it.
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed = true
	}
	if err := os.Remove(manifestPath); err == nil {
		removed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return removed, err
	}
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	// Deepest directories first so empty parents can be pruned cleanly.
	slices.SortFunc(dirList, func(x, y string) int {
		if len(x) != len(y) {
			return len(y) - len(x)
		}
		return strings.Compare(y, x)
	})
	for _, d := range dirList {
		if err := os.Remove(d); err == nil {
			removed = true
		}
	}
	return removed, nil
}

func verifyRuntimeFileState(target string, expected runtimeAssetState) (os.FileInfo, []byte, error) {
	info, err := os.Lstat(target)
	if !expected.existed {
		if err == nil {
			return nil, nil, fmt.Errorf("runtime asset %s appeared concurrently; move or remove it before reinstalling", target)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("runtime asset %s disappeared concurrently; rerun install", target)
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("runtime asset %s is not a regular file", target)
	}
	if expected.info != nil && !os.SameFile(expected.info, info) {
		return nil, nil, fmt.Errorf("runtime asset %s changed concurrently; rerun install", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return nil, nil, err
	}
	if store.SHA256Hex(current) != expected.sha256 {
		return nil, nil, fmt.Errorf("runtime asset %s changed concurrently; rerun install", target)
	}
	return info, current, nil
}

func writeRuntimeFile(a store.App, name string, data []byte, mode os.FileMode, expected runtimeAssetState) error {
	relative := "runtime/" + name
	if _, err := verifyRuntimeAncestors(a, relative, true, nil); err != nil {
		return err
	}
	target := a.Path(filepath.FromSlash(relative))
	info, current, err := verifyRuntimeFileState(target, expected)
	if err != nil {
		return err
	}
	if expected.existed {
		sameMode := info.Mode() == mode
		if runtime.GOOS == "windows" {
			// Windows exposes the writable attribute, rather than Unix permission bits.
			sameMode = info.Mode().Perm()&0200 == mode&0200
		}
		if sameMode && bytes.Equal(current, data) {
			return nil
		}
	}
	staged, err := platform.StagedFile(target, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if !expected.existed {
		// Atomic link fails if a file appeared concurrently, so an unexpected file is never replaced.
		if err := os.Link(staged, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("runtime asset %s appeared concurrently; move or remove it before reinstalling", target)
			}
			return err
		}
		return nil
	}
	if _, err := verifyRuntimeAncestors(a, relative, false, nil); err != nil {
		return err
	}
	if _, _, err := verifyRuntimeFileState(target, expected); err != nil {
		return err
	}
	return platform.ReplaceFile(staged, target)
}
