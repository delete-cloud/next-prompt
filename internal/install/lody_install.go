package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const lodyLauncherMark = "next-prompt: launcher for Lody's"

type LodyEntry struct {
	Source, Version, Path string
	Always                bool
}

var lodyManaged = []struct {
	runtime, source string
	always          bool
}{
	{"devin", "devin", false}, {"antigravity", "agy", false}, {"kimi-code", "kimi", false}, {"pi", "pi", true},
}

var lodyExcluded = strings.Fields("antigravity-acp claude-acp claude-code claude-p codex-acp devin dimcode grok-build kimi kimi-code pi-acp")

var lodyRegistryCommand = map[string]string{
	"amp-acp": "amp-acp", "autohand": "autohand", "cortex-code": "coco-*/cortex", "corust-agent": "corust-agent-acp",
	"crow-cli": "crow-cli", "gitlab-duo": "duo-*-*", "harn": "harn", "kimchi": "bin/kimchi", "kiro": "kirocli/bin/kiro-cli",
	"muse-code": "muse", "opencode-v2": "opencode", "poolside": "pool-*-*", "vtcode": "vtcode",
}

func LodyRoots(a store.App) (runtime, registry string) {
	data := store.StringOr(os.Getenv("LODY_DATA_DIR"), filepath.Join(a.Home, ".lody"))
	runtime = store.StringOr(store.Env("LODY_RUNTIMES"), filepath.Join(data, "agent-binaries"))
	return runtime, store.StringOr(store.Env("LODY_ACP_BIN"), filepath.Join(filepath.Dir(runtime), "acp-bin"))
}

func regularEntry(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return info, nil
}

func isTextLodyLauncher(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 400))
	if err != nil {
		return false, err
	}
	return bytes.Contains(data, []byte(lodyLauncherMark)), nil
}

// verifyValidLodyReplacement positively verifies that path is a non-empty, regular,
// readable, non-launcher executable (or Node entrypoint / Windows PE binary).
func verifyValidLodyReplacement(path string) error {
	info, err := regularEntry(path)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return fmt.Errorf("%s is empty", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	header, err := io.ReadAll(io.LimitReader(f, 400))
	if err != nil {
		return err
	}
	if len(header) == 0 {
		return fmt.Errorf("%s is empty", path)
	}
	if bytes.Contains(header, []byte(lodyLauncherMark)) {
		return fmt.Errorf("%s still contains launcher marker", path)
	}
	if NativeLodyPath(path) {
		if len(header) < 2 || header[0] != 'M' || header[1] != 'Z' {
			return fmt.Errorf("%s is not a valid Windows PE executable (missing MZ header)", path)
		}
		return nil
	}
	if lodyJS(path) {
		return nil
	}
	if !platform.IsExecutableFile(path) {
		return fmt.Errorf("%s is not an executable file", path)
	}
	return nil
}

func lodyMarker(path, marker string) bool {
	if NativeLodyPath(path) {
		if spec, err := ReadLodyLauncherSpec(path); err == nil && spec != nil {
			return strings.Contains(spec.Mark+" "+spec.Source+",", marker)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 400))
	return err == nil && bytes.Contains(data, []byte(marker))
}

func IsLodyWrapped(path string) bool { return lodyMarker(path, lodyLauncherMark) }

func lodyCandidate(root, path string) bool {
	base := filepath.Base(path)
	if _, err := regularEntry(path); err != nil || strings.Contains(base, ".next-prompt-orig") ||
		strings.Contains(base, ".next-prompt.tmp") || strings.HasSuffix(base, LodyLauncherSuffix) || strings.HasSuffix(base, ".real") || platform.Exists(path+".real") {
		return false
	}
	return containedLodyPath(root, path) && (platform.IsExecutableFile(path) || IsLodyWrapped(path))
}

func containedLodyPath(root, path string) bool {
	real, err := filepath.EvalSymlinks(path)
	realRoot, rootErr := filepath.EvalSymlinks(root)
	return err == nil && rootErr == nil && platform.InsidePath(realRoot, real)
}

func LodyRegistryEntry(id, dir string) string {
	if pattern := lodyRegistryCommand[id]; pattern != "" {
		var matches []string
		patterns := []string{pattern}
		if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(pattern), ".exe") {
			patterns = append(patterns, pattern+".exe")
		}
		for _, pattern := range patterns {
			for _, path := range platform.GlobPaths(filepath.Join(dir, pattern)) {
				if !slices.Contains(matches, path) && lodyCandidate(dir, path) {
					matches = append(matches, path)
				}
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
		return ""
	}
	seen := make(map[string]bool)
	var matches []string
	for _, pattern := range []string{"*", "bin/*", "*/*", "*/bin/*"} {
		for _, path := range platform.GlobPaths(filepath.Join(dir, pattern)) {
			if seen[path] || !lodyCandidate(dir, path) {
				continue
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				continue
			}
			parts := strings.Split(rel, string(filepath.Separator))
			bad := slices.ContainsFunc(parts, func(part string) bool {
				return strings.HasPrefix(part, ".") || slices.Contains([]string{"share", "lib", "include", "doc", "docs", "man"}, part)
			})
			ext := filepath.Ext(path)
			if !bad && !slices.Contains([]string{".dylib", ".so", ".dll", ".node", ".dSYM", ".json", ".md", ".txt", ".plist"}, ext) {
				seen[path] = true
				matches = append(matches, path)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	var narrowed []string
	prefix, _, _ := strings.Cut(id, "-")
	for _, path := range matches {
		name := filepath.Base(path)
		if runtime.GOOS == "windows" {
			name = strings.TrimSuffix(strings.ToLower(name), ".exe")
		}
		if slices.Contains([]string{id, id + "-acp", id + "-cli", prefix}, name) {
			narrowed = append(narrowed, path)
		}
	}
	if len(narrowed) == 1 {
		return narrowed[0]
	}
	return ""
}

func LodyEntries(runtime, registry string) []LodyEntry {
	var entries []LodyEntry
	for _, target := range lodyManaged {
		for _, file := range platform.GlobPaths(filepath.Join(runtime, target.runtime, "*", "*", "metadata.json")) {
			dir := filepath.Dir(file)
			if !platform.Exists(filepath.Join(dir, ".lody-complete")) {
				continue
			}
			data, err := os.ReadFile(file)
			var meta struct{ Command string }
			if err != nil || json.Unmarshal(data, &meta) != nil || meta.Command == "" || filepath.IsAbs(meta.Command) {
				continue
			}
			path := filepath.Join(dir, meta.Command)
			if _, err := regularEntry(path); err != nil {
				continue
			}
			if containedLodyPath(dir, path) && containedLodyPath(runtime, path) {
				entries = append(entries, LodyEntry{target.source, filepath.Base(filepath.Dir(dir)), path, target.always})
			}
		}
	}
	for _, marker := range platform.GlobPaths(filepath.Join(registry, "*", "*", "*", ".lody-complete")) {
		dir := filepath.Dir(marker)
		version := filepath.Dir(dir)
		id := filepath.Base(filepath.Dir(version))
		if slices.Contains(lodyExcluded, id) || store.HasPrefix(id, ".", "tmp-") {
			continue
		}
		if path := LodyRegistryEntry(id, dir); path != "" && containedLodyPath(registry, path) {
			entries = append(entries, LodyEntry{id, filepath.Base(version), path, true})
		}
	}
	return entries
}

func canonicalMissing(path string) string {
	path, _ = filepath.Abs(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(canonicalMissing(parent), filepath.Base(path))
}

func SyncLody(a store.App, exe string, remove *bool) ([]string, error) {
	if remove == nil {
		// Hook-driven refreshes also persist executable paths in launchers.
		var err error
		exe, err = InstallExecutablePath()
		if err != nil {
			return nil, err
		}
	}
	rt, reg := LodyRoots(a)
	dirs := []string{canonicalMissing(a.Data), filepath.Dir(canonicalMissing(rt)), filepath.Dir(canonicalMissing(reg))}
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		lock, err := os.OpenFile(filepath.Join(dir, ".next-prompt-lody-sync.lock"), os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, err
		}
		defer lock.Close()
		if err := platform.Flock(lock, platform.LockExclusive); err != nil {
			return nil, err
		}
	}
	if remove != nil {
		if err := a.UpdateConfig("lody_launchers", !*remove); err != nil {
			return nil, err
		}
	}
	var changes []string
	var failures []error
	legacyClaude := filepath.Join(rt, "claude-code", "*", "*")
	legacyPaths := append(platform.GlobPaths(filepath.Join(legacyClaude, "claude")), platform.GlobPaths(filepath.Join(legacyClaude, "claude.exe"))...)
	for _, path := range legacyPaths {
		if _, err := regularEntry(path); err != nil || !containedLodyPath(rt, path) || !lodyMarker(path, lodyLauncherMark+" claude-code,") {
			continue
		}
		change, err := restoreLody(path)
		if err != nil {
			failures = append(failures, err)
		}
		if change != "" {
			changes = append(changes, fmt.Sprintf("lody claude-code %s: %s", change, path))
		}
	}
	if remove == nil && !LodyEnabled(a.Config()) {
		return changes, errors.Join(failures...)
	}
	for _, entry := range LodyEntries(rt, reg) {
		var change string
		var err error
		if remove != nil && *remove {
			change, err = restoreLody(entry.Path)
		} else {
			change, err = WrapLody(exe, entry)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.Path, err))
		}
		if change != "" {
			changes = append(changes, fmt.Sprintf("lody %-8s %s %s: %s", entry.Source, entry.Version, change, entry.Path))
		}
	}
	return changes, errors.Join(failures...)
}

func LodyEnabled(cfg store.Configuration) bool {
	var enabled any
	return json.Unmarshal(cfg["lody_launchers"], &enabled) == nil && store.Truthy(enabled)
}

func lodyJS(path string) bool {
	return slices.Contains([]string{".js", ".mjs", ".cjs"}, filepath.Ext(path))
}

func lodyESM(path string) bool {
	switch filepath.Ext(path) {
	case ".mjs":
		return true
	case ".cjs":
		return false
	}
	for dir, i := filepath.Dir(path), 0; i < 4; dir, i = filepath.Dir(dir), i+1 {
		data, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if err == nil {
			var pkg struct{ Type string }
			return json.Unmarshal(data, &pkg) == nil && pkg.Type == "module"
		}
	}
	return false
}

func lodyLauncher(exe string, entry LodyEntry, original string) []byte {
	extra := ""
	if entry.Always {
		extra = " --always"
	}
	header := lodyLauncherMark + " " + entry.Source + ", put here by next-prompt install; uninstall restores the original.\n"
	if !lodyJS(entry.Path) {
		return []byte("#!/bin/sh\n# " + header + fmt.Sprintf(
			"shim=%s\nif [ -z \"${NEXT_PROMPT_SHIM:-}${NP_SHADOW_SHIM:-}\" ] && [ -x \"$shim\" ]; then\n  exec \"$shim\" acp-shim --source %s%s --real %s -- \"$@\"\nfi\nexec %s \"$@\"\n",
			ShellQuote(exe), ShellQuote(entry.Source), extra, ShellQuote(original), ShellQuote(original)))
	}
	js := func(value string) string {
		raw, _ := json.Marshal(value)
		return string(raw)
	}
	preamble := "const { spawn } = require(\"node:child_process\");\nconst { existsSync } = require(\"node:fs\");\nconst { join } = require(\"node:path\");\n"
	orig := "join(__dirname, " + js(filepath.Base(original)) + ")"
	fallback := "require(orig)"
	if lodyESM(entry.Path) {
		preamble = "import { spawn } from \"node:child_process\";\nimport { existsSync } from \"node:fs\";\nimport { dirname, join } from \"node:path\";\nimport { fileURLToPath, pathToFileURL } from \"node:url\";\n"
		orig = "join(dirname(fileURLToPath(import.meta.url)), " + js(filepath.Base(original)) + ")"
		fallback = "import(pathToFileURL(orig).href)"
	}
	always := ""
	if entry.Always {
		always = ", \"--always\""
	}
	immediate := fallback
	if lodyESM(entry.Path) {
		immediate = "await " + fallback
	}
	signals := `["SIGTERM", "SIGINT", "SIGHUP"]`
	if runtime.GOOS == "windows" {
		signals = `["SIGINT", "SIGTERM"]`
	}
	return []byte("#!/usr/bin/env node\n// " + header + preamble +
		"const orig = " + orig + ", shim = " + js(exe) + ";\n" +
		"if (process.env.NEXT_PROMPT_SHIM || process.env.NP_SHADOW_SHIM || process.env.LODY_TITLE_AGENT || process.env.NEXT_PROMPT_DISABLE || process.env.NP_SHADOW_DISABLE || !existsSync(shim)) {\n" +
		"  " + immediate + ";\n} else {\n" +
		"  const child = spawn(shim, [\"acp-shim\", \"--source\", " + js(entry.Source) + always + ", \"--runner\", process.execPath, \"--real\", orig, \"--\", ...process.argv.slice(2)], { stdio: \"inherit\" });\n" +
		"  for (const sig of " + signals + ") process.on(sig, () => child.kill(sig));\n" +
		"  child.on(\"error\", () => { " + fallback + "; });\n" +
		"  child.on(\"exit\", (code, sig) => { if (sig) { process.removeAllListeners(sig); process.kill(process.pid, sig); } else process.exit(code ?? 0); });\n}\n")
}

func WrapLody(exe string, entry LodyEntry) (string, error) {
	if runtime.GOOS == "windows" && !lodyJS(entry.Path) {
		if !NativeLodyPath(entry.Path) {
			return "", fmt.Errorf("Windows Lody launcher requires a native .exe or Node entrypoint")
		}
		return wrapNativeLody(exe, entry)
	}
	path := entry.Path
	original := OriginalACPPath(path)
	source, err := regularEntry(path)
	if err != nil {
		return "", err
	}
	launcher := lodyLauncher(exe, entry, original)
	mode := os.FileMode(0755)
	if lodyJS(path) {
		mode = source.Mode().Perm()
	}
	wrapped, err := isTextLodyLauncher(path)
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", path, err)
	}
	if wrapped {
		origInfo, origErr := os.Lstat(original)
		if errors.Is(origErr, os.ErrNotExist) {
			return "launcher without its original, left alone", nil
		}
		if origErr != nil {
			return "", origErr
		}
		if !origInfo.Mode().IsRegular() {
			return "", fmt.Errorf("conflict: backup %s is not a regular file", original)
		}
		current, err := os.ReadFile(path)
		if err != nil || bytes.Equal(current, launcher) {
			return "", err
		}
		staged, err := platform.StagedFile(path, launcher, mode)
		if err != nil {
			return "", err
		}
		defer os.Remove(staged)
		dest, err := regularEntry(path)
		if err != nil || !os.SameFile(source, dest) {
			return "", err
		}
		checkBackup, err := regularEntry(original)
		if err != nil || !os.SameFile(origInfo, checkBackup) {
			return "", err
		}
		return "launcher updated", platform.ReplaceFile(staged, path)
	}

	origInfo, origErr := os.Lstat(original)
	alreadyLinked := false
	replacingStaleOriginal := false
	if origErr == nil {
		if !origInfo.Mode().IsRegular() {
			return "", fmt.Errorf("conflict: backup %s is not a regular file", original)
		}
		if os.SameFile(source, origInfo) {
			alreadyLinked = true
		} else {
			replacingStaleOriginal = true
		}
	} else if !errors.Is(origErr, os.ErrNotExist) {
		return "", origErr
	}
	if err := verifyValidLodyReplacement(path); err != nil {
		if replacingStaleOriginal {
			return "", fmt.Errorf("conflict: %s is not a managed launcher and is not a valid replacement (preserving backup %s): %w", path, original, err)
		}
		return "", fmt.Errorf("refusing to wrap anomalous entry %s: %w", path, err)
	}

	staged, err := platform.StagedFile(path, launcher, mode)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged)
	createdOriginal := false
	var prevOriginal string
	restoreOriginalOnFailure := func() error {
		if prevOriginal != "" {
			return platform.ReplaceFile(prevOriginal, original)
		}
		if createdOriginal {
			return os.Remove(original)
		}
		return nil
	}
	if !alreadyLinked {
		link := staged + ".original"
		defer os.Remove(link)
		linked, err := stageLodyOriginal(path, link, source)
		if err != nil || !linked {
			return "", err
		}
		current, err := regularEntry(path)
		if err != nil || !os.SameFile(source, current) {
			return "", err
		}
		if replacingStaleOriginal {
			prevLink := staged + ".prev-original"
			defer os.Remove(prevLink)
			origCheck, err := regularEntry(original)
			if err != nil {
				return "", err
			}
			if !os.SameFile(origInfo, origCheck) {
				return "", fmt.Errorf("conflict: backup %s changed during wrap", original)
			}
			if err := os.Link(original, prevLink); err != nil {
				return "", err
			}
			prevCheck, err := regularEntry(prevLink)
			if err != nil || !os.SameFile(origInfo, prevCheck) {
				return "", errors.Join(fmt.Errorf("conflict: backup %s changed during wrap", original), err)
			}
			if err := platform.ReplaceFile(link, original); err != nil {
				return "", err
			}
			prevOriginal = prevLink
		} else {
			if err := os.Link(link, original); err != nil {
				if errors.Is(err, os.ErrExist) {
					return "", fmt.Errorf("conflict: backup %s already exists while %s is not a managed launcher; inspect and resolve before wrapping", original, path)
				}
				return "", err
			}
			createdOriginal = true
		}
	}
	current, err := regularEntry(path)
	if err != nil || !os.SameFile(source, current) {
		return "", errors.Join(err, restoreOriginalOnFailure())
	}
	if err := platform.ReplaceFile(staged, path); err != nil {
		return "", errors.Join(err, restoreOriginalOnFailure())
	}
	return "launcher installed", nil
}

func stageLodyOriginal(path, link string, source os.FileInfo) (bool, error) {
	// Older hooks could wrap this entry without holding the shared sync lock.
	// Check the pathname right before linking, then verify what was captured.
	current, err := regularEntry(path)
	if err != nil || !os.SameFile(source, current) || IsLodyWrapped(path) {
		return false, err
	}
	if err := os.Link(path, link); err != nil {
		return false, err
	}
	captured, err := regularEntry(link)
	return err == nil && os.SameFile(source, captured) && !IsLodyWrapped(link), err
}

func restoreLody(path string) (string, error) {
	original := OriginalACPPath(path)
	if NativeLodyPath(path) {
		spec, err := ReadLodyLauncherSpec(path)
		if err != nil {
			return "", err
		}
		if spec != nil {
			return restoreNativeLody(path, *spec)
		}
		origInfo, origErr := os.Lstat(original)
		if errors.Is(origErr, os.ErrNotExist) {
			wrapped, werr := isTextLodyLauncher(path)
			if werr != nil {
				if errors.Is(werr, os.ErrNotExist) {
					return "", nil
				}
				return "", werr
			}
			if wrapped {
				return "launcher without its original, left alone", nil
			}
			return "", nil
		}
		if origErr != nil {
			return "", origErr
		}
		if !origInfo.Mode().IsRegular() {
			return "", fmt.Errorf("conflict: backup %s is not a regular file; refusing to modify", original)
		}
		if _, err := regularEntry(path); err != nil {
			return "", fmt.Errorf("conflict: cannot verify %s while backup %s exists and launcher metadata %s is missing: %w", path, original, path+LodyLauncherSuffix, err)
		}
		wrapped, werr := isTextLodyLauncher(path)
		if werr != nil {
			return "", fmt.Errorf("conflict: cannot verify %s while backup %s exists and launcher metadata %s is missing: %w", path, original, path+LodyLauncherSuffix, werr)
		}
		if wrapped {
			return "original restored", platform.ReplaceFile(original, path)
		}
		return "", fmt.Errorf("conflict: backup %s exists for %s but launcher metadata %s is missing; inspect and resolve manually (preserving backup)", original, path, path+LodyLauncherSuffix)
	}
	origInfo, origErr := os.Lstat(original)
	if errors.Is(origErr, os.ErrNotExist) {
		wrapped, werr := isTextLodyLauncher(path)
		if werr != nil {
			if errors.Is(werr, os.ErrNotExist) {
				return "", nil
			}
			return "", werr
		}
		if wrapped {
			return "launcher without its original, left alone", nil
		}
		return "", nil
	}
	if origErr != nil {
		return "", origErr
	}
	if !origInfo.Mode().IsRegular() {
		return "", fmt.Errorf("conflict: backup %s is not a regular file; refusing to modify", original)
	}
	if _, err := regularEntry(path); err != nil {
		return "", fmt.Errorf("conflict: cannot verify %s while backup %s exists (preserving backup): %w", path, original, err)
	}
	wrapped, err := isTextLodyLauncher(path)
	if err != nil {
		return "", fmt.Errorf("conflict: cannot verify %s while backup %s exists (preserving backup): %w", path, original, err)
	}
	if wrapped {
		return "original restored", platform.ReplaceFile(original, path)
	}
	if err := verifyValidLodyReplacement(path); err != nil {
		return "", fmt.Errorf("conflict: %s is not a managed launcher and is not a valid replacement executable (preserving backup %s): %w", path, original, err)
	}
	return "stale original removed", os.Remove(original)
}
