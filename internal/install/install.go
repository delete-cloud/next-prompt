// Package install manages embedded runtime assets, hooks and host launchers.
package install

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	hookMark        = "next-prompt hook"
	windowsHookMark = "next-prompt-hook"
)

// Test hook invoked right before replacing a host or Paseo settings file.
var beforeHookRename func(path string)

type hostHook struct {
	Source, Path string
}

func windowsAppData(a store.App) string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		return ""
	}
	// If app.home points to an isolated scratch directory instead of the process user's home,
	// ignore ambient APPDATA unless it also lives inside app.home.
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		if !platform.SamePath(a.Home, userHome) && !platform.InsidePath(a.Home, appData) {
			return ""
		}
	}
	return appData
}

func devinHookPath(home, goos, appData string) string {
	legacy := filepath.Join(home, ".config", "devin", "config.json")
	if goos == "windows" {
		if appData = strings.TrimSpace(appData); appData != "" {
			winPath := filepath.Join(appData, "devin", "config.json")
			if platform.Exists(winPath) || !platform.Exists(legacy) {
				return winPath
			}
		}
	}
	return legacy
}

func devinHookPaths(home, goos, appData string) []string {
	primary := devinHookPath(home, goos, appData)
	paths := []string{primary}
	if goos == "windows" {
		if appData = strings.TrimSpace(appData); appData != "" {
			legacy := filepath.Join(home, ".config", "devin", "config.json")
			winPath := filepath.Join(appData, "devin", "config.json")
			for _, candidate := range []string{winPath, legacy} {
				if !platform.SamePath(primary, candidate) {
					paths = append(paths, candidate)
				}
			}
		}
	}
	return paths
}

func hostHooksFor(a store.App, goos, appData string, remove bool) []hostHook {
	hooks := []hostHook{
		{"claude", filepath.Join(a.Home, ".claude", "settings.json")},
		{"codex", filepath.Join(a.Home, ".codex", "hooks.json")},
	}
	devinPaths := devinHookPaths(a.Home, goos, appData)
	hooks = append(hooks, hostHook{"devin", devinPaths[0]})
	if remove {
		for _, extra := range devinPaths[1:] {
			if platform.Exists(extra) {
				hooks = append(hooks, hostHook{"devin", extra})
			}
		}
	}
	hooks = append(hooks, hostHook{"agy", filepath.Join(a.Home, ".gemini", "config", "hooks.json")})
	return hooks
}

func HostHooks(a store.App) []hostHook {
	return hostHooksFor(a, runtime.GOOS, windowsAppData(a), false)
}

var shellWord = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func ShellQuote(s string) string {
	if shellWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func InstallExecutablePath() (string, error) {
	// NEXT_PROMPT_BIN is Go-era only (no legacy NP_SHADOW_BIN alias).
	binEnv := os.Getenv("NEXT_PROMPT_BIN")
	if binEnv != "" {
		return resolveInstallExecutable(binEnv, "", "", exec.LookPath)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return resolveInstallExecutable("", os.Args[0], exe, exec.LookPath)
}

func resolveInstallExecutable(binEnv, arg0, exePath string, lookPath func(string) (string, error)) (string, error) {
	if binEnv != "" {
		path, err := filepath.Abs(binEnv)
		if err != nil {
			return "", fmt.Errorf("NEXT_PROMPT_BIN %q: %w", binEnv, err)
		}
		if err := platform.CheckExecutableAccess(path); err != nil {
			return "", fmt.Errorf("NEXT_PROMPT_BIN %q must be an executable regular file: %w", path, err)
		}
		return path, nil
	}
	var candidate string
	var err error
	if platform.IsExplicitCommand(arg0) {
		candidate, err = filepath.Abs(arg0)
	} else {
		candidate, err = lookPath(arg0)
	}
	if err == nil {
		candidateInfo, candidateErr := os.Stat(candidate)
		exeInfo, exeErr := os.Stat(exePath)
		if candidateErr == nil && exeErr == nil && os.SameFile(candidateInfo, exeInfo) {
			if abs, absErr := filepath.Abs(candidate); absErr == nil {
				return abs, nil
			}
		}
	}
	return filepath.Abs(exePath)
}

var windowsSafeWord = regexp.MustCompile(`^[A-Za-z0-9_.:\\/-]+$`)

// Windows paths cannot contain double quotes and executable paths do not end in a separator.
func windowsQuote(path string) string { return `"` + path + `"` }

func powershellQuote(path string) string { return "'" + strings.ReplaceAll(path, "'", "''") + "'" }

func FormatHookCommand(exe, host, goos string) string {
	if goos == "windows" {
		args := " hook --source " + host + " --marker " + windowsHookMark
		// An unquoted safe path works identically in PowerShell 5.1, pwsh, and cmd.exe.
		if windowsSafeWord.MatchString(exe) {
			return exe + args
		}
		// Paths with spaces/metacharacters need PowerShell's call operator `&` for PowerShell-backed hosts
		// (Claude Code and Codex on Windows); cmd-style quoting stays for other hosts.
		if host == "claude" || host == "codex" {
			return "& " + powershellQuote(exe) + args
		}
		return windowsQuote(exe) + args
	}
	return ShellQuote(exe) + " hook --source " + host + " # " + hookMark
}

var (
	ownedUnixMarkRe    = regexp.MustCompile(`(?:^|\s)#\s+` + regexp.QuoteMeta(hookMark) + `(?:\s|$)`)
	ownedWindowsMarkRe = regexp.MustCompile(`(?:^|\s)--marker(?:=|\s+)` + regexp.QuoteMeta(windowsHookMark) + `(?:\s|$)`)
	// Matches legacy Python hook commands only when next_prompt.py or np_shadow.py is in
	// executable/script position (directly or via python/python3/py) followed by the hook subcommand.
	ownedLegacyHookRe = regexp.MustCompile(
		`(?i)^\s*(?:(?:"(?:[^"]*[/\\])?(?:python(?:\d+(?:\.\d+)?)?|py)(?:\.exe)?"|'(?:[^']*[/\\])?(?:python(?:\d+(?:\.\d+)?)?|py)(?:\.exe)?'|(?:[^\s"']*[/\\])?(?:python(?:\d+(?:\.\d+)?)?|py)(?:\.exe)?)(?:\s+-[A-Za-z0-9]+)*\s+)?(?:"(?:[^"]*[/\\])?(?:next_prompt|np_shadow)\.py"|'(?:[^']*[/\\])?(?:next_prompt|np_shadow)\.py'|(?:[^\s"']*[/\\])?(?:next_prompt|np_shadow)\.py)\s+hook(?:\s|$)`,
	)
)

func OwnedHook(value any) bool {
	command := store.Str(value)
	return ownedUnixMarkRe.MatchString(command) ||
		ownedWindowsMarkRe.MatchString(command) ||
		ownedLegacyHookRe.MatchString(command)
}

func stripHookGroups(groups []any) []any {
	var out []any
	for _, entry := range groups {
		group := store.Object(entry)
		if hooks, ok := group["hooks"].([]any); ok {
			var kept []any
			for _, hook := range hooks {
				if !OwnedHook(store.Object(hook)["command"]) {
					kept = append(kept, hook)
				}
			}
			if len(kept) == 0 && len(hooks) != 0 {
				continue
			}
			if len(kept) != len(hooks) {
				group["hooks"] = kept
			}
		} else if OwnedHook(group["command"]) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// upsertHookGroup updates an existing standalone next-prompt hook group in place
// (preserving array indices for hosts like Codex that key trusted_hash by group index),
// strips duplicate or mixed owned entries, and appends a new group if none existed.
func upsertHookGroup(groups []any, hook store.Record) []any {
	replacement := store.Record{"hooks": []store.Record{hook}}
	var out []any
	placed := false
	for _, entry := range groups {
		group := store.Object(entry)
		if hooks, ok := group["hooks"].([]any); ok {
			var kept []any
			for _, h := range hooks {
				if !OwnedHook(store.Object(h)["command"]) {
					kept = append(kept, h)
				}
			}
			if len(kept) == 0 && len(hooks) != 0 {
				if !placed {
					out = append(out, replacement)
					placed = true
				}
				continue
			}
			if len(kept) != len(hooks) {
				group["hooks"] = kept
			}
		} else if OwnedHook(group["command"]) {
			if !placed {
				out = append(out, replacement)
				placed = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !placed {
		out = append(out, replacement)
	}
	return out
}

func stripAGYHookSection(cfg store.Record, key string) error {
	raw, exists := cfg[key]
	if !exists || raw == nil {
		return nil
	}
	if list := store.List(raw); list != nil {
		for _, entry := range list {
			if store.Object(entry) == nil {
				return fmt.Errorf("%s contains non-object hook entry; refusing to overwrite", key)
			}
		}
		kept := stripHookGroups(list)
		if len(kept) == 0 {
			delete(cfg, key)
		} else {
			cfg[key] = kept
		}
		return nil
	}
	section := store.Object(raw)
	if section == nil {
		return fmt.Errorf("%s must be a JSON object or array", key)
	}
	for event, val := range section {
		if val == nil {
			continue
		}
		if list := store.List(val); list != nil {
			kept := stripHookGroups(list)
			if len(kept) == 0 {
				delete(section, event)
			} else {
				section[event] = kept
			}
			continue
		}
		if sub := store.Object(val); sub != nil {
			if OwnedHook(sub["command"]) {
				delete(section, event)
			}
			continue
		}
		if event == "Stop" || event == "UserPromptSubmit" {
			return fmt.Errorf("%s.%s must be an array", key, event)
		}
	}
	if len(section) == 0 {
		delete(cfg, key)
	}
	return nil
}

func rewriteHooks(cfg store.Record, host, exe string, remove bool) error {
	command := FormatHookCommand(exe, host, runtime.GOOS)
	hook := store.Record{"type": "command", "command": command, "timeout": 10}
	if host == "agy" {
		for _, key := range []string{"np-shadow", "next-prompt", "hooks"} {
			if err := stripAGYHookSection(cfg, key); err != nil {
				return err
			}
		}
		if !remove {
			section := store.Object(cfg["next-prompt"])
			if section == nil {
				if cfg["next-prompt"] != nil {
					return errors.New("next-prompt must be a JSON object")
				}
				section = store.Record{}
				cfg["next-prompt"] = section
			}
			var stop []any
			if section["Stop"] != nil {
				stop = store.List(section["Stop"])
				if stop == nil {
					return errors.New("next-prompt.Stop must be an array")
				}
			}
			section["Stop"] = append(stop, hook)
		}
		return nil
	}
	hooks := store.Object(cfg["hooks"])
	if hooks == nil {
		if cfg["hooks"] != nil {
			return errors.New("hooks must be a JSON object")
		}
		if remove {
			return nil
		}
		hooks = store.Record{}
		cfg["hooks"] = hooks
	}
	for _, name := range []string{"Stop", "UserPromptSubmit"} {
		if hooks[name] != nil && store.List(hooks[name]) == nil {
			return fmt.Errorf("hooks.%s must be an array", name)
		}
		var groups []any
		if remove {
			groups = stripHookGroups(store.List(hooks[name]))
		} else {
			groups = upsertHookGroup(store.List(hooks[name]), hook)
		}
		if len(groups) > 0 {
			hooks[name] = groups
		} else {
			delete(hooks, name)
		}
	}
	return nil
}

var firstHookIndent = regexp.MustCompile(`\n([ \t]+)"`)

var spacedHookColon = regexp.MustCompile(`"[ \t]:[ \t]`)

func encodeHookConfig(config store.Record, before []byte) ([]byte, error) {
	indent := "  "
	if match := firstHookIndent.FindSubmatch(before); len(match) > 0 {
		indent = string(match[1])
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetIndent("", indent)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(config); err != nil {
		return nil, err
	}
	raw := buffer.Bytes()
	if spacedHookColon.Match(before) {
		buffer = bytes.Buffer{}
		quoted, escape := false, false
		for _, b := range raw {
			if !quoted && b == ':' {
				buffer.WriteByte(' ')
			}
			buffer.WriteByte(b)
			switch {
			case escape:
				escape = false
			case quoted && b == '\\':
				escape = true
			case b == '"':
				quoted = !quoted
			}
		}
		raw = buffer.Bytes()
	}
	if bytes.Contains(before, []byte(`\/`)) {
		raw = bytes.ReplaceAll(raw, []byte("/"), []byte(`\/`))
	}
	if !bytes.HasSuffix(before, []byte("\n")) {
		raw = bytes.TrimSuffix(raw, []byte("\n"))
	}
	return raw, nil
}

func writeExactBackup(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := platform.CreatePrivateFileExclusive(path)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Close())
}

func newInstallBackupPath(root string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return filepath.Join(root, time.Now().Format("20060102-150405")+"-"+hex.EncodeToString(raw[:])), nil
}

func installErrWithBackup(scope, backup string, err error) error {
	if platform.Exists(backup) {
		return fmt.Errorf("%s (backups: %s): %w", scope, backup, err)
	}
	return fmt.Errorf("%s: %w", scope, err)
}

func decodeInstallConfig(path string, data []byte) (store.Record, error) {
	var cfg store.Record
	decoder := json.NewDecoder(bytes.NewReader(platform.StripUTF8BOM(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&cfg); err != nil || cfg == nil {
		return nil, fmt.Errorf("%s: settings must be a JSON object", path)
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("%s: unexpected data after settings", path)
	}
	return cfg, nil
}

func lockInstallConfig(a store.App, path string) (*os.File, error) {
	key := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		key = resolved
	}
	return a.AcquireLock(".next-prompt-host-" + store.SHA1Hex(key)[:12] + ".lock")
}

func installBackupName(path string) string {
	clean := filepath.Clean(path)
	base := strings.ReplaceAll(filepath.Base(clean), ":", "_")
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "config"
	}
	return base + "-" + store.SHA1Hex(clean)[:8]
}

func replaceInstallConfig(path, real, backup string, before, after []byte, mode os.FileMode, created bool) error {
	staged, err := platform.StagedFile(real, after, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if !created {
		if err := writeExactBackup(filepath.Join(backup, installBackupName(path)), before); err != nil {
			return err
		}
	}
	if beforeHookRename != nil {
		beforeHookRename(real)
	}
	if created {
		// Link fails if the path appeared meanwhile, so a new file is never replaced.
		if err := os.Link(staged, real); err != nil {
			if errors.Is(err, os.ErrExist) {
				if info, lerr := os.Lstat(real); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("%s is a symlink install will not replace; fix or remove it, then rerun install", path)
				}
				return fmt.Errorf("%s created concurrently; rerun install", path)
			}
			return err
		}
		return nil
	}
	// The host does not take our lock. Check the target and re-read as late
	// as possible to narrow the window for non-cooperating writers.
	currentPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if currentPath != real {
		return fmt.Errorf("%s changed concurrently; rerun install", path)
	}
	current, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, before) {
		return fmt.Errorf("%s changed concurrently; rerun install", path)
	}
	return platform.ReplaceFile(staged, real)
}

// Test hook invoked right before acquiring the per-host lock during Refresh.
var beforeHookRefreshLock func(path string)

func editHostHook(a store.App, target hostHook, exe, backup string, remove bool) (string, error) {
	msg, _, _, err := editHostHookMode(a, target, exe, backup, remove, false)
	return msg, err
}

func editHostHookMode(a store.App, target hostHook, exe, backup string, remove, refreshOnly bool) (string, bool, bool, error) {
	path := target.Path
	if refreshOnly && !platform.Exists(path) {
		return "", false, false, nil
	}
	if !platform.Exists(path) && target.Source != "agy" {
		return "skipped: " + path + " not found", false, false, nil
	}
	if target.Source == "agy" && !platform.Exists(filepath.Dir(path)) {
		return "skipped: " + filepath.Dir(path) + " not found", false, false, nil
	}
	if refreshOnly && beforeHookRefreshLock != nil {
		beforeHookRefreshLock(path)
	}
	lock, err := lockInstallConfig(a, path)
	if err != nil {
		return "", false, false, err
	}
	defer lock.Close()
	before, err := os.ReadFile(path)
	created := errors.Is(err, os.ErrNotExist)
	if err != nil && !created {
		return "", false, false, err
	}
	if refreshOnly && created {
		return "", false, false, nil
	}
	cfg := store.Record{}
	mode := os.FileMode(0600)
	real := path
	if !created {
		cfg, err = decodeInstallConfig(path, before)
		if err != nil {
			return "", false, false, err
		}
		if refreshOnly && !hasOwnedHookInRecord(cfg) {
			return "", false, false, nil
		}
		real, err = filepath.EvalSymlinks(path)
		if err != nil {
			return "", false, false, err
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", false, false, err
		}
		mode = info.Mode().Perm()
	} else if remove {
		return "removed from: " + path, false, false, nil
	} else {
		before = []byte("{}\n")
	}
	original, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", false, false, err
	}
	if err := rewriteHooks(cfg, target.Source, exe, remove); err != nil {
		return "", false, false, err
	}
	after, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", false, false, err
	}
	changed := !bytes.Equal(original, after)
	if changed {
		if err := replaceInstallConfig(path, real, backup, before, after, mode, created); err != nil {
			return "", false, false, err
		}
	}
	if remove {
		return "removed from: " + path, true, changed, nil
	}
	if !changed {
		return "up to date: " + path, true, false, nil
	}
	return "installed in: " + path, true, true, nil
}

func Install(a store.App, only string, remove bool) error {
	wanted := store.CommaList(only)
	if only != "" && len(wanted) == 0 {
		return fmt.Errorf("--only requires at least one target")
	}
	for _, name := range wanted {
		if !slices.Contains([]string{"claude", "codex", "devin", "agy", "lody", "paseo", "herdr", "alma", "t3", "runtime"}, name) {
			return fmt.Errorf("unknown install target %q", name)
		}
	}
	var exe string
	if !remove {
		var err error
		exe, err = InstallExecutablePath()
		if err != nil {
			return err
		}
	}
	backup, err := newInstallBackupPath(a.Path("backups"))
	if err != nil {
		return err
	}
	wantRuntime := len(wanted) == 0 || slices.Contains(wanted, "runtime")
	wantMaterialize := !remove && (wantRuntime || slices.Contains(wanted, "lody") || slices.Contains(wanted, "paseo") || slices.Contains(wanted, "t3"))
	wantPaseo := len(wanted) == 0 || slices.Contains(wanted, "paseo")
	wantHerdr := len(wanted) == 0 || slices.Contains(wanted, "herdr")
	wantAlma := len(wanted) == 0 || slices.Contains(wanted, "alma")
	wantHooks := len(wanted) == 0 || slices.Contains(wanted, "claude") || slices.Contains(wanted, "codex") || slices.Contains(wanted, "devin") || slices.Contains(wanted, "agy")
	rtApp := bindRuntimeApp(a)
	var runtimeLock *os.File
	if wantMaterialize || wantPaseo || (remove && wantRuntime) {
		runtimeLock, err = rtApp.LockRuntime()
		if err != nil {
			return err
		}
		defer runtimeLock.Close()
	}
	if wantMaterialize {
		changed, err := materializeRuntimeLocked(rtApp, exe)
		if err != nil {
			return err
		}
		if changed {
			fmt.Printf("%-7s materialized in: %s\n", "runtime", a.Path("runtime"))
		} else {
			fmt.Printf("%-7s up to date: %s\n", "runtime", a.Path("runtime"))
		}
	}
	if wantHooks {
		if err := InstallHostHooks(a, wanted, exe, backup, remove); err != nil {
			return err
		}
	}
	if len(wanted) == 0 || slices.Contains(wanted, "lody") {
		cfgPath := a.Path("config.json")
		cfg, err := os.ReadFile(cfgPath)
		if err == nil {
			if err := writeExactBackup(filepath.Join(backup, "next-prompt-config.json"), cfg); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		changes, err := SyncLody(a, exe, &remove)
		for _, line := range changes {
			fmt.Println(line)
		}
		if err != nil {
			return installErrWithBackup("lody", backup, err)
		}
		if len(changes) == 0 {
			if remove {
				fmt.Println("lody    nothing to restore")
			} else {
				fmt.Println("lody    no managed runtime to wrap (or already wrapped)")
			}
		}
	}
	if wantPaseo {
		message, err := editPaseoConfig(a, backup, remove)
		if err != nil {
			return installErrWithBackup("paseo", backup, err)
		}
		fmt.Printf("%-7s %s\n", "paseo", message)
	}
	if wantHerdr {
		var message string
		var err error
		if remove {
			message, err = uninstallHerdrMod(a)
		} else {
			message, err = installHerdrMod(a, slices.Contains(wanted, "herdr"))
		}
		if err != nil {
			return installErrWithBackup("herdr", backup, err)
		}
		fmt.Printf("%-7s %s\n", "herdr", message)
	}
	if wantAlma {
		var message string
		var err error
		if remove {
			message, err = uninstallAlmaPlugin(a)
		} else {
			message, err = installAlmaPlugin(a, slices.Contains(wanted, "alma"))
		}
		if err != nil {
			return installErrWithBackup("alma", backup, err)
		}
		fmt.Printf("%-7s %s\n", "alma", message)
	}
	if remove && slices.Contains(wanted, "t3") {
		if wantRuntime {
			fmt.Printf("%-7s shares runtime/ (removed below); unload and remove any user LaunchAgent at ~/Library/LaunchAgents/local.next-prompt.t3.plist manually\n", "t3")
		} else {
			fmt.Printf("%-7s shares runtime/ (remove with 'next-prompt uninstall --only runtime'); unload and remove any user LaunchAgent at ~/Library/LaunchAgents/local.next-prompt.t3.plist manually\n", "t3")
		}
	}
	if remove && wantRuntime {
		referenced, err := paseoReferencesManagedRuntime(rtApp)
		if err != nil {
			return installErrWithBackup("runtime", backup, err)
		}
		if referenced {
			return fmt.Errorf("runtime: paseo config still references %s; remove that plugin entry first (or run uninstall --only paseo,runtime)", PaseoManagedPluginPath(rtApp))
		}
		removed, err := removeRuntimeLocked(rtApp)
		if err != nil {
			return err
		}
		if removed {
			fmt.Printf("%-7s removed: %s\n", "runtime", a.Path("runtime"))
		} else {
			fmt.Printf("%-7s nothing to remove\n", "runtime")
		}
	}
	if platform.Exists(backup) {
		fmt.Println("backups: " + backup)
	}
	if !remove && wantHooks {
		fmt.Println("grok    reads the Claude and Codex hook files itself (compat.claude.hooks / compat.codex.hooks), nothing to install")
	}
	return nil
}

// Refresh updates only already-installed managed integrations in place without enabling
// unconfigured hosts or modifying host-level plugin configuration (such as Paseo's config.json).
func Refresh(a store.App, only string) error {
	wanted := store.CommaList(only)
	if only != "" && len(wanted) == 0 {
		return fmt.Errorf("--only requires at least one target")
	}
	for _, name := range wanted {
		if !slices.Contains([]string{"claude", "codex", "devin", "agy", "lody", "paseo", "herdr", "alma", "t3", "runtime"}, name) {
			return fmt.Errorf("unknown install target %q", name)
		}
	}
	exe, err := InstallExecutablePath()
	if err != nil {
		return err
	}
	backup, err := newInstallBackupPath(a.Path("backups"))
	if err != nil {
		return err
	}

	wantRuntime := len(wanted) == 0 || slices.Contains(wanted, "runtime") || slices.Contains(wanted, "paseo") || slices.Contains(wanted, "t3")
	wantHooks := len(wanted) == 0 || slices.Contains(wanted, "claude") || slices.Contains(wanted, "codex") || slices.Contains(wanted, "devin") || slices.Contains(wanted, "agy")
	wantLody := len(wanted) == 0 || slices.Contains(wanted, "lody")
	wantHerdr := len(wanted) == 0 || slices.Contains(wanted, "herdr")
	wantAlma := len(wanted) == 0 || slices.Contains(wanted, "alma")

	refreshed := false

	if wantRuntime {
		rtApp := bindRuntimeApp(a)
		manifest, err := readRuntimeManifest(rtApp)
		if err != nil {
			return err
		}
		if isManagedManifest(manifest) {
			runtimeLock, lerr := rtApp.LockRuntime()
			if lerr != nil {
				return lerr
			}
			var runtimeChanged bool
			manifest, err = readRuntimeManifest(rtApp)
			if err == nil && isManagedManifest(manifest) {
				runtimeChanged, err = materializeRuntimeLocked(rtApp, exe)
			}
			_ = runtimeLock.Close()
			if err != nil {
				return err
			}
			if isManagedManifest(manifest) {
				if runtimeChanged {
					fmt.Printf("%-7s refreshed in: %s (reload Paseo / restart T3 if active)\n", "runtime", a.Path("runtime"))
				} else {
					fmt.Printf("%-7s up to date: %s\n", "runtime", a.Path("runtime"))
				}
				refreshed = true
			}
		}
	}

	if wantHooks {
		for _, target := range HostHooks(a) {
			if len(wanted) > 0 && !slices.Contains(wanted, target.Source) {
				continue
			}
			if !HasOwnedHook(target.Path) {
				continue
			}
			_, didRefresh, changed, err := editHostHookMode(a, target, exe, backup, false, true)
			if err != nil {
				return installErrWithBackup(target.Source, backup, err)
			}
			if didRefresh {
				verb := "up to date"
				if changed {
					verb = "refreshed"
				}
				fmt.Printf("%-7s %s: %s\n", target.Source, verb, target.Path)
				if target.Source == "codex" {
					if note := codexTrustNote(a, changed); note != "" {
						fmt.Println(note)
					}
				}
				refreshed = true
			}
		}
	}

	if wantLody {
		cfg, err := a.LoadConfig()
		if err != nil {
			return err
		}
		if LodyEnabled(cfg) {
			// Pass nil remove pointer so Refresh never enables lody_launchers or writes config.json.
			changes, err := SyncLody(a, exe, nil)
			for _, line := range changes {
				fmt.Println(line)
			}
			if err != nil {
				return installErrWithBackup("lody", backup, err)
			}
			if len(changes) == 0 {
				fmt.Println("lody    up to date")
			}
			refreshed = true
		}
	}

	if wantHerdr {
		message, didRefresh, err := refreshHerdrMod(a)
		if err != nil {
			return installErrWithBackup("herdr", backup, err)
		}
		if didRefresh {
			fmt.Printf("%-7s %s\n", "herdr", message)
			refreshed = true
		}
	}

	if wantAlma {
		message, didRefresh, err := refreshAlmaPlugin(a)
		if err != nil {
			return installErrWithBackup("alma", backup, err)
		}
		if didRefresh {
			fmt.Printf("%-7s %s\n", "alma", message)
			refreshed = true
		}
	}

	if !refreshed {
		fmt.Println("nothing installed to refresh (run 'next-prompt install' to set up integrations)")
	}
	if platform.Exists(backup) {
		fmt.Println("backups: " + backup)
	}
	return nil
}

func containsOwnedHookEntry(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if OwnedHook(x["command"]) {
			return true
		}
		for _, child := range x {
			if containsOwnedHookEntry(child) {
				return true
			}
		}
	case []any:
		for _, child := range x {
			if containsOwnedHookEntry(child) {
				return true
			}
		}
	}
	return false
}

func hasOwnedHookInRecord(cfg store.Record) bool {
	for _, key := range []string{"hooks", "next-prompt", "np-shadow"} {
		if containsOwnedHookEntry(cfg[key]) {
			return true
		}
	}
	return false
}

// HasOwnedHook reports whether a host settings file contains a next-prompt hook.
func HasOwnedHook(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	cfg, err := decodeInstallConfig(path, data)
	if err != nil {
		return false
	}
	return hasOwnedHookInRecord(cfg)
}

// InstallHostHooks edits the CLI hook files. Claude goes last so the Grok compat decision knows
// whether ~/.codex/hooks.json was installed. A default install leaves a respected source's file
// alone unless it already has our hook (refreshed) or, for Claude, Grok needs it; uninstall always
// removes owned hooks.
func InstallHostHooks(a store.App, wanted []string, exe, backup string, remove bool) error {
	cfg, _ := a.LoadConfig()
	var targets, claude []hostHook
	for _, target := range hostHooksFor(a, runtime.GOOS, windowsAppData(a), remove) {
		if len(wanted) != 0 && !slices.Contains(wanted, target.Source) {
			continue
		}
		if target.Source == "claude" {
			claude = append(claude, target)
		} else {
			targets = append(targets, target)
		}
	}
	installed := make(map[string]bool)
	codexChanged := false
	edit := func(target hostHook) (string, bool, error) {
		message, didEdit, changed, err := editHostHookMode(a, target, exe, backup, remove, false)
		if err != nil {
			return "", false, installErrWithBackup(target.Source, backup, err)
		}
		installed[target.Source] = !remove && didEdit
		if target.Source == "codex" && changed {
			codexChanged = true
		}
		return message, changed, nil
	}
	for _, target := range append(targets, claude...) {
		policy, _ := store.ResolveNativePolicy(cfg, store.EntryInstall, target.Source, nil)
		// A missing file is reported by editHostHook as skipped (agy, whose file install may create,
		// is handled below like any other respected source).
		if remove || policy != store.NativeRespect || !platform.Exists(target.Path) && target.Source != "agy" {
			message, _, err := edit(target)
			if err != nil {
				return err
			}
			fmt.Printf("%-7s %s\n", target.Source, message)
			if !remove && target.Source == "codex" && installed["codex"] {
				if note := codexTrustNote(a, codexChanged); note != "" {
					fmt.Println(note)
				}
			}
			continue
		}
		switch {
		case len(wanted) != 0:
			message, _, err := edit(target)
			if err != nil {
				return err
			}
			fmt.Printf("%-7s %s\n", target.Source, message)
			if installed[target.Source] {
				fmt.Printf("note: native policy for %[1]s is 'respect' (%[2]s turns are skipped; Grok compat still runs). Run 'next-prompt native %[1]s shadow' or 'override' to enable %[2]s hooks.\n",
					target.Source, hookDisplayName(target.Source))
				if target.Source == "codex" {
					if note := codexTrustNote(a, codexChanged); note != "" {
						fmt.Println(note)
					}
				}
			}
		case HasOwnedHook(target.Path):
			_, changed, err := edit(target)
			if err != nil {
				return err
			}
			if changed {
				fmt.Printf("%-7s refreshed existing hook (native=respect: skipped for %s turns; still active for Grok/compat harnesses)\n",
					target.Source, hookDisplayName(target.Source))
			} else {
				fmt.Printf("%-7s up to date: %s (native=respect: skipped for %s turns; still active for Grok/compat harnesses)\n",
					target.Source, target.Path, hookDisplayName(target.Source))
			}
			if target.Source == "codex" {
				if note := codexTrustNote(a, codexChanged); note != "" {
					fmt.Println(note)
				}
			}
		case target.Source == "claude" && !installed["codex"] && store.GrokDetected(a.Home):
			if _, _, err := edit(target); err != nil {
				return err
			}
			fmt.Printf("%-7s installed for Grok compat (~/.codex/hooks.json absent; idle for Claude under native=respect)\n", target.Source)
		default:
			fmt.Printf("%-7s skipped (native=respect; pass '--only %s' to opt in for %s shadow/override%s)\n",
				target.Source, target.Source, hookDisplayName(target.Source), map[bool]string{true: " or Grok compat"}[target.Source == "claude"])
		}
	}
	if !remove && len(wanted) == 0 && !installed["codex"] && !installed["claude"] && store.GrokDetected(a.Home) {
		fmt.Println("grok    note: neither ~/.codex/hooks.json nor ~/.claude/settings.json exists; create ~/.codex/hooks.json (recommended) or ~/.claude/settings.json and rerun install for Grok compat")
	}
	return nil
}

func hookDisplayName(source string) string {
	switch source {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "devin":
		return "Devin"
	case "agy":
		return "Antigravity"
	}
	return source
}
