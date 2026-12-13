package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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
)

const runtimeManifestName = ".manifest.json"

type runtimeManifest struct {
	Files map[string]string `json:"files"`
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func unixRuntimeLaunchers(platform string) []struct{ name, comment, body string } {
	return []struct{ name, comment, body string }{
		{"agy", "launcher for Lody's Antigravity ACP provider.", `lody="${LODY_DATA_DIR:-$HOME/.lody}"
exec "$bin" acp-shim --source agy \
  --real "$lody/agent-binaries/antigravity/*/` + platform + `/agy:$HOME/.local/bin/agy" -- "$@"
`},
		{"devin", "launcher for Lody's Devin ACP provider.", `lody="${LODY_DATA_DIR:-$HOME/.lody}"
exec "$bin" acp-shim --source devin \
  --real "$lody/agent-binaries/devin/*/` + platform + `/bin/devin:/opt/homebrew/bin/devin" -- "$@"
`},
		{"claude-np", "Lody Claude Code executable override.", "exec \"$bin\" claude-shim \"$@\"\n"},
		{"np-acp", "executable for a Lody Custom ACP command.", "exec \"$bin\" np-acp \"$@\"\n"},
		{"t3-devin", "launcher for T3 Code's Devin ACP provider.", `exec "$bin" acp-shim --source devin \
  --real "$HOME/.local/bin/devin:/opt/homebrew/bin/devin" -- "$@"
`},
		{"t3/agy", "launcher for T3 Code's Antigravity ACP provider.", `exec "$bin" acp-shim --source agy \
  --real "$HOME/.local/bin/agy:/opt/homebrew/bin/agy" -- "$@"
`},
	}
}

func windowsRuntimeLaunchersFor(platform string) []struct{ name, command string } {
	return []struct{ name, command string }{
		{"agy.cmd", `acp-shim --source agy --real "%np_lody%\agent-binaries\antigravity\*\` + platform + `\agy.exe;%USERPROFILE%\.local\bin\agy.exe" --`},
		{"devin.cmd", `acp-shim --source devin --real "%np_lody%\agent-binaries\devin\*\` + platform + `\bin\devin.exe;%USERPROFILE%\.local\bin\devin.exe" --`},
		{"claude-np.cmd", "claude-shim"},
		{"np-acp.cmd", "np-acp"},
	}
}

func windowsLauncher(exe, command string) []byte {
	body := []string{
		"@echo off",
		"rem next-prompt: runtime launcher",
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

func (a app) lockRuntime() (*os.File, error) {
	if err := a.ensureDirs(); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(a.path(".next-prompt-runtime.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := flock(lock, lockExclusive); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

func (a app) materializeRuntime(exe string) error {
	lock, err := a.lockRuntime()
	if err != nil {
		return err
	}
	defer lock.Close()
	return a.materializeRuntimeLocked(exe)
}

func (a app) materializeRuntimeLocked(exe string) error {
	return a.materializeRuntimeFor(exe, runtime.GOOS)
}

type runtimeAsset struct {
	name string
	data []byte
	mode os.FileMode
}

func (a app) readRuntimeManifest() (*runtimeManifest, error) {
	root := a.path("runtime")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("runtime asset directory %s is not a directory", root)
	}
	manifestPath := filepath.Join(root, runtimeManifestName)
	manifestInfo, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !manifestInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("runtime manifest %s is not a regular file", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("runtime manifest %s: %w", manifestPath, err)
	}
	return &manifest, nil
}

func (a app) checkRuntimeAssetWritable(name string, data []byte, existing *runtimeManifest) error {
	relative := "runtime/" + name
	dir := a.data
	for _, component := range strings.Split(path.Dir(relative), "/") {
		dir = filepath.Join(dir, component)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("runtime asset directory %s is not a directory", dir)
		}
	}
	target := a.path(filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("runtime asset %s is not a regular file", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	if bytes.Equal(current, data) {
		return nil
	}
	if existing != nil {
		if expectedHash, ok := existing.Files[name]; ok && sha256Hex(current) == expectedHash {
			return nil
		}
	}
	return fmt.Errorf("runtime asset %s was modified locally or is unmanaged; move or remove it before reinstalling", target)
}

func (a app) materializeRuntimeFor(exe, goos string) error {
	if err := os.MkdirAll(a.data, 0700); err != nil {
		return err
	}
	existing, err := a.readRuntimeManifest()
	if err != nil {
		return err
	}
	var planned []runtimeAsset
	add := func(name string, data []byte, mode os.FileMode) {
		planned = append(planned, runtimeAsset{name: name, data: data, mode: mode})
	}
	platform := lodyPlatform(goos, runtime.GOARCH)
	if goos == "windows" {
		for _, launcher := range windowsRuntimeLaunchersFor(platform) {
			add("launchers/"+launcher.name, windowsLauncher(exe, launcher.command), 0755)
		}
	} else {
		bin := "bin=\"${NEXT_PROMPT_BIN:-}\"\n[ -n \"$bin\" ] || bin=" + shellQuote(exe) + "\n"
		for _, launcher := range unixRuntimeLaunchers(platform) {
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
		add("bin/t3-np", assets.T3LauncherScript, 0755)
	}
	for _, asset := range planned {
		if err := a.checkRuntimeAssetWritable(asset.name, asset.data, existing); err != nil {
			return err
		}
	}
	manifest := runtimeManifest{Files: make(map[string]string, len(planned))}
	for _, asset := range planned {
		if err := a.writeRuntimeFile(asset.name, asset.data, asset.mode); err != nil {
			return err
		}
		manifest.Files[asset.name] = sha256Hex(asset.data)
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return a.writeRuntimeFile(runtimeManifestName, append(encoded, '\n'), 0600)
}

// removeRuntimeLocked removes only files recorded in runtime/.manifest.json whose current SHA-256
// still matches what install wrote, then prunes empty directories. Unknown, pre-existing, or
// user-modified files inside runtime/ are preserved untouched.
func (a app) removeRuntimeLocked() (bool, error) {
	root := a.path("runtime")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("runtime path %s is not a directory", root)
	}
	manifestPath := filepath.Join(root, runtimeManifestName)
	manifestInfo, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		// Never delete files in a runtime directory without an installer manifest.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !manifestInfo.Mode().IsRegular() {
		return false, fmt.Errorf("runtime manifest %s is not a regular file", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return false, err
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return false, fmt.Errorf("runtime manifest %s: %w", manifestPath, err)
	}
	removed := false
	dirs := map[string]struct{}{root: {}}
	for name, expectedHash := range manifest.Files {
		clean := path.Clean(name)
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			continue
		}
		relative := "runtime/" + clean
		// Verify no ancestor inside runtime is a symlink before touching the target.
		dir := a.data
		escaped := false
		for _, component := range strings.Split(path.Dir(relative), "/") {
			dir = filepath.Join(dir, component)
			dirs[dir] = struct{}{}
			st, lerr := os.Lstat(dir)
			if errors.Is(lerr, os.ErrNotExist) {
				escaped = true
				break
			}
			if lerr != nil {
				return removed, lerr
			}
			if !st.IsDir() {
				return removed, fmt.Errorf("runtime asset directory %s is not a directory", dir)
			}
		}
		if escaped {
			continue
		}
		target := a.path(filepath.FromSlash(relative))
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
		if sha256Hex(current) != expectedHash {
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

func (a app) writeRuntimeFile(name string, data []byte, mode os.FileMode) error {
	relative := "runtime/" + name
	dir := a.data
	for _, component := range strings.Split(path.Dir(relative), "/") {
		dir = filepath.Join(dir, component)
		if err := os.Mkdir(dir, 0700); err == nil {
			continue
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
		// A pre-existing symlink must not redirect asset writes outside runtime.
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("runtime asset directory %s is not a directory", dir)
		}
	}
	target := a.path(filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("runtime asset %s is not a regular file", target)
		}
		sameMode := info.Mode() == mode
		if runtime.GOOS == "windows" {
			// Windows exposes the writable attribute, rather than Unix permission bits.
			sameMode = info.Mode().Perm()&0200 == mode&0200
		}
		if sameMode {
			current, err := os.ReadFile(target)
			if err != nil {
				return err
			}
			if bytes.Equal(current, data) {
				return nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicFile(target, data, mode)
}
