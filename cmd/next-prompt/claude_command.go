package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const nativeClaudeModel = "claude-code/native"

type claudeMetadata struct {
	SchemaVersion  int
	RuntimeName    string
	RuntimeVersion string
	PlatformArch   string
	Command        string
	InstalledAt    *string
}

func claudePlatform() string {
	return lodyPlatform(runtime.GOOS, runtime.GOARCH)
}

func lodyPlatform(goos, arch string) string {
	if goos == "windows" {
		goos = "win32"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	return goos + "-" + arch
}

var claudeReleasePattern = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
var numericVersionLabel = regexp.MustCompile(`^[0-9]+$`)

func compareVersionNumber(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

func compareClaudeRelease(a, b []string) int {
	for i := 1; i <= 3; i++ {
		if cmp := compareVersionNumber(a[i], b[i]); cmp != 0 {
			return cmp
		}
	}
	if a[4] == "" || b[4] == "" {
		switch {
		case a[4] == b[4]:
			return 0
		case a[4] == "":
			return 1
		default:
			return -1
		}
	}
	return slices.CompareFunc(strings.Split(a[4], "."), strings.Split(b[4], "."), func(a, b string) int {
		numericA, numericB := numericVersionLabel.MatchString(a), numericVersionLabel.MatchString(b)
		switch {
		case numericA && numericB:
			return compareVersionNumber(a, b)
		case numericA:
			return -1
		case numericB:
			return 1
		default:
			return strings.Compare(a, b)
		}
	})
}

func realClaudeExecutable(path string, self os.FileInfo) string {
	real, err := filepath.EvalSymlinks(expandACPPath(path))
	if err != nil || !isRegularACP(real, true) {
		return ""
	}
	info, err := os.Stat(real)
	if err != nil || self != nil && os.SameFile(info, self) {
		return ""
	}
	switch strings.ToLower(filepath.Base(real)) {
	case "claude-np", "claude-np.exe", "np_claude_shim.py", "next-prompt", "next-prompt.exe":
		return ""
	}
	launcher, err := isACPLauncher(real)
	if err != nil || launcher {
		return ""
	}
	absolute, _ := filepath.Abs(real)
	return absolute
}

func insidePath(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (a app) realClaude(self os.FileInfo) string {
	if override := os.Getenv("NEXT_PROMPT_CLAUDE_REAL"); override != "" {
		if real := realClaudeExecutable(override, self); real != "" {
			return real
		}
	}
	host := claudePlatform()
	command := "claude"
	if runtime.GOOS == "windows" {
		command = "claude.exe"
	}
	root := os.Getenv("LODY_DATA_DIR")
	if root == "" {
		root = filepath.Join(a.home, ".lody")
	}
	markers := globPaths(filepath.Join(root, "agent-binaries", "claude-code", "*", "*", ".lody-complete"))
	var best []string
	installed, selected := "", ""
	for _, marker := range markers {
		dir := filepath.Dir(marker)
		version := filepath.Base(filepath.Dir(dir))
		release, target := claudeReleasePattern.FindStringSubmatch(version), filepath.Base(dir)
		if release == nil || target != host && !strings.HasPrefix(target, host+".gen-") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
		if err != nil {
			continue
		}
		var meta claudeMetadata
		if json.Unmarshal(data, &meta) != nil || meta.SchemaVersion != 1 || meta.RuntimeName != "claude-code" ||
			meta.RuntimeVersion != version || meta.PlatformArch != host || meta.InstalledAt == nil || filepath.IsAbs(meta.Command) {
			continue
		}
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		realDir, err = filepath.Abs(realDir)
		if err != nil {
			continue
		}
		real := realClaudeExecutable(filepath.Join(dir, stringOr(meta.Command, command)), self)
		if real == "" || !insidePath(realDir, real) {
			continue
		}
		cmp := 1
		if best != nil {
			cmp = compareClaudeRelease(release, best)
		}
		if cmp > 0 || cmp == 0 && (*meta.InstalledAt > installed || *meta.InstalledAt == installed && real > selected) {
			best, installed, selected = release, *meta.InstalledAt, real
		}
	}
	if selected != "" {
		return selected
	}
	return realClaudeExecutable(filepath.Join(a.home, ".local", "bin", command), self)
}

func globPaths(pattern string) []string {
	paths, _ := filepath.Glob(pattern)
	return paths
}

func claudeOption(args []string, names ...string) string {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		if !includes(names, name) {
			continue
		}
		if inline {
			return value
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			return args[i+1]
		}
	}
	return ""
}

func runClaude(args []string) int {
	a, err := newApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-np:", err)
		return 1
	}
	selfPath, _ := resolvedExecutablePath()
	self, _ := os.Stat(selfPath)
	real := a.realClaude(self)
	if real == "" {
		fmt.Fprintln(os.Stderr, "claude-np: Claude Code executable not found; set NEXT_PROMPT_CLAUDE_REAL to its path")
		return 127
	}
	// Claude dispatches its internal tools via argv[0]. Both exec inputs
	// must refer to the actual executable, even when the override is a symlink.
	argv := append([]string{real}, args...)
	if claudeOption(args, "--output-format") != "stream-json" || env("SHIM") != "" ||
		os.Getenv("LODY_TITLE_AGENT") != "" || a.paused() {
		return passthroughExec(argv)
	}
	// An explicitly respected Claude runs untouched: no proxy, no writes, no model calls.
	cfg, _ := a.loadConfigSilent()
	if policy, _ := resolveNativePolicy(cfg, entryClaudeShim, "claude", nil); policy == nativeRespect {
		return passthroughExec(argv)
	}
	_, host := hostInfo("claude")
	if isOrchestrated(host) {
		return passthroughExec(argv)
	}
	if a.ensureDirs() != nil {
		return passthroughExec(argv)
	}
	sid := stringOr(claudeOption(args, "--resume", "-r"), claudeOption(args, "--session-id"))
	shim := newClaudeShim(a, sid, os.Stdout, host)
	asyncErr := make(chan error, 1)
	shim.onOutputErr = func(err error) {
		select {
		case asyncErr <- err:
		default:
		}
	}
	return runStdioProxyWithAbort("claude-np", argv, shim.readInput, shim.writeOutput, shim.closeOutput, shim.drain, asyncErr)
}
