package main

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
)

const lodyLauncherMark = "next-prompt: launcher for Lody's"

type lodyEntry struct {
	source, version, path string
	always                bool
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

func (a app) lodyRoots() (runtime, registry string) {
	data := stringOr(os.Getenv("LODY_DATA_DIR"), filepath.Join(a.home, ".lody"))
	runtime = stringOr(env("LODY_RUNTIMES"), filepath.Join(data, "agent-binaries"))
	return runtime, stringOr(env("LODY_ACP_BIN"), filepath.Join(filepath.Dir(runtime), "acp-bin"))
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

func lodyMarker(path, marker string) bool {
	if nativeLodyPath(path) {
		if spec, err := readLodyLauncherSpec(path); err == nil && spec != nil {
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

func isLodyWrapped(path string) bool { return lodyMarker(path, lodyLauncherMark) }

func lodyCandidate(root, path string) bool {
	base := filepath.Base(path)
	if _, err := regularEntry(path); err != nil || strings.Contains(base, ".next-prompt-orig") ||
		strings.Contains(base, ".next-prompt.tmp") || strings.HasSuffix(base, lodyLauncherSuffix) || strings.HasSuffix(base, ".real") || exists(path+".real") {
		return false
	}
	return containedLodyPath(root, path) && (isExecutableFile(path) || isLodyWrapped(path))
}

func containedLodyPath(root, path string) bool {
	real, err := filepath.EvalSymlinks(path)
	realRoot, rootErr := filepath.EvalSymlinks(root)
	return err == nil && rootErr == nil && insidePath(realRoot, real)
}

func lodyRegistryEntry(id, dir string) string {
	if pattern := lodyRegistryCommand[id]; pattern != "" {
		var matches []string
		patterns := []string{pattern}
		if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(pattern), ".exe") {
			patterns = append(patterns, pattern+".exe")
		}
		for _, pattern := range patterns {
			for _, path := range globPaths(filepath.Join(dir, pattern)) {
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
		for _, path := range globPaths(filepath.Join(dir, pattern)) {
			if seen[path] || !lodyCandidate(dir, path) {
				continue
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				continue
			}
			parts := strings.Split(rel, string(filepath.Separator))
			bad := slices.ContainsFunc(parts, func(part string) bool {
				return strings.HasPrefix(part, ".") || includes([]string{"share", "lib", "include", "doc", "docs", "man"}, part)
			})
			ext := filepath.Ext(path)
			if !bad && !includes([]string{".dylib", ".so", ".dll", ".node", ".dSYM", ".json", ".md", ".txt", ".plist"}, ext) {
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
		if includes([]string{id, id + "-acp", id + "-cli", prefix}, name) {
			narrowed = append(narrowed, path)
		}
	}
	if len(narrowed) == 1 {
		return narrowed[0]
	}
	return ""
}

func lodyEntries(runtime, registry string) []lodyEntry {
	var entries []lodyEntry
	for _, target := range lodyManaged {
		for _, file := range globPaths(filepath.Join(runtime, target.runtime, "*", "*", "metadata.json")) {
			dir := filepath.Dir(file)
			if !exists(filepath.Join(dir, ".lody-complete")) {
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
				entries = append(entries, lodyEntry{target.source, filepath.Base(filepath.Dir(dir)), path, target.always})
			}
		}
	}
	for _, marker := range globPaths(filepath.Join(registry, "*", "*", "*", ".lody-complete")) {
		dir := filepath.Dir(marker)
		version := filepath.Dir(dir)
		id := filepath.Base(filepath.Dir(version))
		if includes(lodyExcluded, id) || hasPrefix(id, ".", "tmp-") {
			continue
		}
		if path := lodyRegistryEntry(id, dir); path != "" && containedLodyPath(registry, path) {
			entries = append(entries, lodyEntry{id, filepath.Base(version), path, true})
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

func (a app) lodySync(exe string, remove *bool) ([]string, error) {
	if remove == nil {
		// Hook-driven refreshes also persist executable paths in launchers.
		var err error
		exe, err = installExecutablePath()
		if err != nil {
			return nil, err
		}
	}
	rt, reg := a.lodyRoots()
	dirs := []string{canonicalMissing(a.data), filepath.Dir(canonicalMissing(rt)), filepath.Dir(canonicalMissing(reg))}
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
		if err := flock(lock, lockExclusive); err != nil {
			return nil, err
		}
	}
	if remove != nil {
		if err := a.updateConfig("lody_launchers", !*remove); err != nil {
			return nil, err
		}
	}
	var changes []string
	var failures []error
	legacyClaude := filepath.Join(rt, "claude-code", "*", "*")
	legacyPaths := append(globPaths(filepath.Join(legacyClaude, "claude")), globPaths(filepath.Join(legacyClaude, "claude.exe"))...)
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
	if remove == nil && !lodyEnabled(a.config()) {
		return changes, errors.Join(failures...)
	}
	for _, entry := range lodyEntries(rt, reg) {
		var change string
		var err error
		if remove != nil && *remove {
			change, err = restoreLody(entry.path)
		} else {
			change, err = wrapLody(exe, entry)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.path, err))
		}
		if change != "" {
			changes = append(changes, fmt.Sprintf("lody %-8s %s %s: %s", entry.source, entry.version, change, entry.path))
		}
	}
	return changes, errors.Join(failures...)
}

func lodyEnabled(cfg configuration) bool {
	var enabled any
	return json.Unmarshal(cfg["lody_launchers"], &enabled) == nil && truthy(enabled)
}

func lodyJS(path string) bool {
	return includes([]string{".js", ".mjs", ".cjs"}, filepath.Ext(path))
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

func lodyLauncher(exe string, entry lodyEntry, original string) []byte {
	extra := ""
	if entry.always {
		extra = " --always"
	}
	header := lodyLauncherMark + " " + entry.source + ", put here by next-prompt install; uninstall restores the original.\n"
	if !lodyJS(entry.path) {
		return []byte("#!/bin/sh\n# " + header + fmt.Sprintf(
			"shim=%s\nif [ -z \"${NEXT_PROMPT_SHIM:-}${NP_SHADOW_SHIM:-}\" ] && [ -x \"$shim\" ]; then\n  exec \"$shim\" acp-shim --source %s%s --real %s -- \"$@\"\nfi\nexec %s \"$@\"\n",
			shellQuote(exe), shellQuote(entry.source), extra, shellQuote(original), shellQuote(original)))
	}
	js := func(value string) string {
		raw, _ := json.Marshal(value)
		return string(raw)
	}
	preamble := "const { spawn } = require(\"node:child_process\");\nconst { existsSync } = require(\"node:fs\");\nconst { join } = require(\"node:path\");\n"
	orig := "join(__dirname, " + js(filepath.Base(original)) + ")"
	fallback := "require(orig)"
	if lodyESM(entry.path) {
		preamble = "import { spawn } from \"node:child_process\";\nimport { existsSync } from \"node:fs\";\nimport { dirname, join } from \"node:path\";\nimport { fileURLToPath, pathToFileURL } from \"node:url\";\n"
		orig = "join(dirname(fileURLToPath(import.meta.url)), " + js(filepath.Base(original)) + ")"
		fallback = "import(pathToFileURL(orig).href)"
	}
	always := ""
	if entry.always {
		always = ", \"--always\""
	}
	immediate := fallback
	if lodyESM(entry.path) {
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
		"  const child = spawn(shim, [\"acp-shim\", \"--source\", " + js(entry.source) + always + ", \"--runner\", process.execPath, \"--real\", orig, \"--\", ...process.argv.slice(2)], { stdio: \"inherit\" });\n" +
		"  for (const sig of " + signals + ") process.on(sig, () => child.kill(sig));\n" +
		"  child.on(\"error\", () => { " + fallback + "; });\n" +
		"  child.on(\"exit\", (code, sig) => { if (sig) { process.removeAllListeners(sig); process.kill(process.pid, sig); } else process.exit(code ?? 0); });\n}\n")
}

func wrapLody(exe string, entry lodyEntry) (string, error) {
	if runtime.GOOS == "windows" && !lodyJS(entry.path) {
		if !nativeLodyPath(entry.path) {
			return "", fmt.Errorf("Windows Lody launcher requires a native .exe or Node entrypoint")
		}
		return wrapNativeLody(exe, entry)
	}
	path := entry.path
	original := originalACPPath(path)
	source, err := regularEntry(path)
	if err != nil {
		return "", err
	}
	launcher := lodyLauncher(exe, entry, original)
	mode := os.FileMode(0755)
	if lodyJS(path) {
		mode = source.Mode().Perm()
	}
	if isLodyWrapped(path) {
		backup, err := regularEntry(original)
		if err != nil {
			return "launcher without its original, left alone", nil
		}
		current, err := os.ReadFile(path)
		if err != nil || bytes.Equal(current, launcher) {
			return "", err
		}
		staged, err := stagedFile(path, launcher, mode)
		if err != nil {
			return "", err
		}
		defer os.Remove(staged)
		dest, err := regularEntry(path)
		if err != nil || !os.SameFile(source, dest) {
			return "", err
		}
		checkBackup, err := regularEntry(original)
		if err != nil || !os.SameFile(backup, checkBackup) {
			return "", err
		}
		return "launcher updated", replaceFile(staged, path)
	}

	staged, err := stagedFile(path, launcher, mode)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged)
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
	if err := replaceFile(link, original); err != nil {
		return "", err
	}
	return "launcher installed", replaceFile(staged, path)
}

func stageLodyOriginal(path, link string, source os.FileInfo) (bool, error) {
	// Older hooks could wrap this entry without holding the shared sync lock.
	// Check the pathname right before linking, then verify what was captured.
	current, err := regularEntry(path)
	if err != nil || !os.SameFile(source, current) || isLodyWrapped(path) {
		return false, err
	}
	if err := os.Link(path, link); err != nil {
		return false, err
	}
	captured, err := regularEntry(link)
	return err == nil && os.SameFile(source, captured) && !isLodyWrapped(link), err
}

func restoreLody(path string) (string, error) {
	if nativeLodyPath(path) {
		spec, err := readLodyLauncherSpec(path)
		if err != nil {
			return "", err
		}
		if spec != nil {
			return restoreNativeLody(path, *spec)
		}
	}
	original := originalACPPath(path)
	if _, err := regularEntry(original); err != nil {
		if isLodyWrapped(path) {
			return "launcher without its original, left alone", nil
		}
		return "", nil
	}
	if isLodyWrapped(path) {
		return "original restored", replaceFile(original, path)
	}
	return "stale original removed", os.Remove(original)
}
