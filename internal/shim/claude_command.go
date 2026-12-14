package shim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const NativeClaudeModel = "claude-code/native"

type claudeMetadata struct {
	SchemaVersion  int
	RuntimeName    string
	RuntimeVersion string
	PlatformArch   string
	Command        string
	InstalledAt    *string
}

func claudePlatform() string {
	return platform.LodyPlatform(runtime.GOOS, runtime.GOARCH)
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
	switch strings.ToLower(platform.BaseCommandName(real)) {
	case "claude-np", "np-claude", "np_claude_shim.py", "next-prompt":
		return ""
	}
	launcher, err := install.IsACPLauncher(real)
	if err != nil || launcher {
		return ""
	}
	absolute, _ := filepath.Abs(real)
	return absolute
}

func realClaude(a store.App, self os.FileInfo) string {
	if override := store.Env("CLAUDE_REAL"); override != "" {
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
		root = filepath.Join(a.Home, ".lody")
	}
	markers := platform.GlobPaths(filepath.Join(root, "agent-binaries", "claude-code", "*", "*", ".lody-complete"))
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
		real := realClaudeExecutable(filepath.Join(dir, store.StringOr(meta.Command, command)), self)
		if real == "" || !platform.InsidePath(realDir, real) {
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
	return realClaudeExecutable(filepath.Join(a.Home, ".local", "bin", command), self)
}

func claudeOption(args []string, names ...string) string {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		name, value, inline := strings.Cut(arg, "=")
		if !slices.Contains(names, name) {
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

func RunClaude(args []string) int {
	a, err := store.NewApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, "claude-np:", err)
		return 1
	}
	selfPath, _ := platform.ResolvedExecutablePath()
	self, _ := os.Stat(selfPath)
	real := realClaude(a, self)
	if real == "" {
		fmt.Fprintln(os.Stderr, "claude-np: Claude Code executable not found; set NEXT_PROMPT_CLAUDE_REAL to its path")
		return 127
	}
	// Claude dispatches its internal tools via argv[0]. Both exec inputs
	// must refer to the actual executable, even when the override is a symlink.
	argv := append([]string{real}, args...)
	if claudeOption(args, "--output-format") != "stream-json" || store.Env("SHIM") != "" ||
		os.Getenv("LODY_TITLE_AGENT") != "" || a.Paused() {
		return passthroughExec(argv)
	}
	// An explicitly respected Claude runs untouched: no proxy, no writes, no model calls.
	cfg, _ := a.LoadConfig()
	if policy, _ := store.ResolveNativePolicy(cfg, store.EntryClaudeShim, "claude", nil); policy == store.NativeRespect {
		return passthroughExec(argv)
	}
	_, host := store.HostInfo("claude")
	if store.IsOrchestrated(host) {
		return passthroughExec(argv)
	}
	if a.EnsureDirs() != nil {
		return passthroughExec(argv)
	}
	sid := store.StringOr(claudeOption(args, "--resume", "-r"), claudeOption(args, "--session-id"))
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
