package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	hookMark        = "next-prompt hook"
	windowsHookMark = "next-prompt-hook"
)

// Test hook invoked right before replacing a host or Paseo settings file.
var beforeHookRename func(path string)

type hostHook struct {
	source, path string
}

const windowsLongPathThreshold = 248

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// cleanWindowsPath normalizes a Windows path string (converting '/' to '\', collapsing redundant
// separators, and resolving '.' and '..' segments) without relying on runtime.GOOS.
func cleanWindowsPath(p string) string {
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `\??\`) {
		return p
	}
	s := strings.ReplaceAll(p, "/", `\`)
	var prefix, rest string
	switch {
	case strings.HasPrefix(s, `\\`):
		after := s[2:]
		i := strings.IndexByte(after, '\\')
		if i <= 0 {
			return s
		}
		host := after[:i]
		afterHost := after[i+1:]
		if afterHost == "" {
			return s
		}
		j := strings.IndexByte(afterHost, '\\')
		var share string
		if j < 0 {
			share = afterHost
			rest = ""
		} else if j == 0 {
			return s
		} else {
			share = afterHost[:j]
			rest = afterHost[j+1:]
		}
		prefix = `\\` + host + `\` + share
	case len(s) >= 3 && isASCIIAlpha(s[0]) && s[1] == ':' && s[2] == '\\':
		prefix = s[:2]
		rest = s[3:]
	default:
		return s
	}
	var parts []string
	for _, seg := range strings.Split(rest, `\`) {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return prefix + `\`
	}
	return prefix + `\` + strings.Join(parts, `\`)
}

// toWindowsLongPath prefixes cleaned absolute Windows paths at or above 248 bytes
// with \\?\ or \\?\UNC\ for direct Win32 API calls that do not auto-normalize MAX_PATH.
func toWindowsLongPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`) {
		return path
	}
	clean := cleanWindowsPath(path)
	if len(clean) < windowsLongPathThreshold {
		if len(path) >= windowsLongPathThreshold {
			return clean
		}
		return path
	}
	if strings.HasPrefix(clean, `\\`) {
		after := clean[2:]
		i := strings.IndexByte(after, '\\')
		if i > 0 && i+1 < len(after) && after[i+1] != '\\' {
			return `\\?\UNC\` + after
		}
		return path
	}
	if len(clean) >= 3 && isASCIIAlpha(clean[0]) && clean[1] == ':' && clean[2] == '\\' {
		return `\\?\` + clean
	}
	return path
}

func samePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func (a app) windowsAppData() string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		return ""
	}
	// If app.home points to an isolated scratch directory instead of the process user's home,
	// ignore ambient APPDATA unless it also lives inside app.home.
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		if !samePath(a.home, userHome) && !insidePath(a.home, appData) {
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
			if exists(winPath) || !exists(legacy) {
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
				if !samePath(primary, candidate) {
					paths = append(paths, candidate)
				}
			}
		}
	}
	return paths
}

func (a app) hostHooksFor(goos, appData string, remove bool) []hostHook {
	hooks := []hostHook{
		{"claude", filepath.Join(a.home, ".claude", "settings.json")},
		{"codex", filepath.Join(a.home, ".codex", "hooks.json")},
	}
	devinPaths := devinHookPaths(a.home, goos, appData)
	hooks = append(hooks, hostHook{"devin", devinPaths[0]})
	if remove {
		for _, extra := range devinPaths[1:] {
			if exists(extra) {
				hooks = append(hooks, hostHook{"devin", extra})
			}
		}
	}
	hooks = append(hooks, hostHook{"agy", filepath.Join(a.home, ".gemini", "config", "hooks.json")})
	return hooks
}

func (a app) hostHooks() []hostHook {
	return a.hostHooksFor(runtime.GOOS, a.windowsAppData(), false)
}

var shellWord = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

func shellQuote(s string) string {
	if shellWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func resolvedExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func installExecutablePath() (string, error) {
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
		if err := checkExecutableAccess(path); err != nil {
			return "", fmt.Errorf("NEXT_PROMPT_BIN %q must be an executable regular file: %w", path, err)
		}
		return path, nil
	}
	var candidate string
	var err error
	if isExplicitCommand(arg0) {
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

func formatHookCommand(exe, host, goos string) string {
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
	return shellQuote(exe) + " hook --source " + host + " # " + hookMark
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

func ownedHook(value any) bool {
	command := str(value)
	return ownedUnixMarkRe.MatchString(command) ||
		ownedWindowsMarkRe.MatchString(command) ||
		ownedLegacyHookRe.MatchString(command)
}

func stripHookGroups(groups []any) []any {
	var out []any
	for _, entry := range groups {
		group := object(entry)
		if hooks, ok := group["hooks"].([]any); ok {
			var kept []any
			for _, hook := range hooks {
				if !ownedHook(object(hook)["command"]) {
					kept = append(kept, hook)
				}
			}
			if len(kept) == 0 && len(hooks) != 0 {
				continue
			}
			if len(kept) != len(hooks) {
				group["hooks"] = kept
			}
		} else if ownedHook(group["command"]) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func rewriteHooks(cfg record, host, exe string, remove bool) error {
	command := formatHookCommand(exe, host, runtime.GOOS)
	hook := record{"type": "command", "command": command, "timeout": 10}
	if host == "agy" {
		delete(cfg, "np-shadow")
		delete(cfg, "next-prompt")
		if !remove {
			cfg["next-prompt"] = record{"Stop": []record{hook}}
		}
		return nil
	}
	hooks := object(cfg["hooks"])
	if hooks == nil {
		if cfg["hooks"] != nil {
			return errors.New("hooks must be a JSON object")
		}
		if remove {
			return nil
		}
		hooks = record{}
		cfg["hooks"] = hooks
	}
	for _, name := range []string{"Stop", "UserPromptSubmit"} {
		if hooks[name] != nil && list(hooks[name]) == nil {
			return fmt.Errorf("hooks.%s must be an array", name)
		}
		groups := stripHookGroups(list(hooks[name]))
		if !remove {
			groups = append(groups, record{"hooks": []record{hook}})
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

func encodeHookConfig(config record, before []byte) ([]byte, error) {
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
	f, err := createPrivateFileExclusive(path)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Close())
}

func decodeInstallConfig(path string, data []byte) (record, error) {
	var cfg record
	decoder := json.NewDecoder(bytes.NewReader(stripUTF8BOM(data)))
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

func (a app) lockInstallConfig(path string) (*os.File, error) {
	if err := a.ensureDirs(); err != nil {
		return nil, err
	}
	key := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		key = resolved
	}
	lock, err := os.OpenFile(a.path(".next-prompt-host-"+sha1Hex(key)[:12]+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := flock(lock, lockExclusive); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

func installBackupName(path string) string {
	clean := filepath.Clean(path)
	base := strings.ReplaceAll(filepath.Base(clean), ":", "_")
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "config"
	}
	return base + "-" + sha1Hex(clean)[:8]
}

func replaceInstallConfig(path, real, backup string, before, after []byte, mode os.FileMode, created bool) error {
	staged, err := stagedFile(real, after, mode)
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
	return replaceFile(staged, real)
}

func (a app) editHostHook(target hostHook, exe, backup string, remove bool) (string, error) {
	path := target.path
	if !exists(path) && target.source != "agy" {
		return "skipped: " + path + " not found", nil
	}
	if target.source == "agy" && !exists(filepath.Dir(path)) {
		return "skipped: " + filepath.Dir(path) + " not found", nil
	}
	lock, err := a.lockInstallConfig(path)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	before, err := os.ReadFile(path)
	created := errors.Is(err, os.ErrNotExist)
	if err != nil && !created {
		return "", err
	}
	cfg := record{}
	mode := os.FileMode(0600)
	real := path
	if !created {
		cfg, err = decodeInstallConfig(path, before)
		if err != nil {
			return "", err
		}
		real, err = filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		mode = info.Mode().Perm()
	} else if remove {
		return "removed from: " + path, nil
	} else {
		before = []byte("{}\n")
	}
	original, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", err
	}
	if err := rewriteHooks(cfg, target.source, exe, remove); err != nil {
		return "", err
	}
	after, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(original, after) {
		if err := replaceInstallConfig(path, real, backup, before, after, mode, created); err != nil {
			return "", err
		}
	}
	if remove {
		return "removed from: " + path, nil
	}
	return "installed in: " + path, nil
}

func (a app) install(only string, remove bool) error {
	wanted := commaList(only)
	if only != "" && len(wanted) == 0 {
		return fmt.Errorf("--only requires at least one target")
	}
	for _, name := range wanted {
		if !includes([]string{"claude", "codex", "devin", "agy", "lody", "paseo", "t3", "runtime"}, name) {
			return fmt.Errorf("unknown install target %q", name)
		}
	}
	var exe string
	if !remove {
		var err error
		exe, err = installExecutablePath()
		if err != nil {
			return err
		}
	}
	if err := a.ensureDirs(); err != nil {
		return err
	}
	backup, err := os.MkdirTemp(a.path("backups"), time.Now().Format("20060102-150405")+"-")
	if err != nil {
		return err
	}
	wantRuntime := len(wanted) == 0 || includes(wanted, "runtime")
	wantMaterialize := !remove && (wantRuntime || includes(wanted, "lody") || includes(wanted, "paseo") || includes(wanted, "t3"))
	wantPaseo := len(wanted) == 0 || includes(wanted, "paseo")
	var runtimeLock *os.File
	if wantMaterialize || wantPaseo || (remove && wantRuntime) {
		runtimeLock, err = a.lockRuntime()
		if err != nil {
			return err
		}
		defer runtimeLock.Close()
	}
	if wantMaterialize {
		if err := a.materializeRuntimeLocked(exe); err != nil {
			return err
		}
		fmt.Printf("%-7s materialized in: %s\n", "runtime", a.path("runtime"))
	}
	if err := a.installHostHooks(wanted, exe, backup, remove); err != nil {
		return err
	}
	if len(wanted) == 0 || includes(wanted, "lody") {
		cfgPath := a.path("config.json")
		cfg, err := os.ReadFile(cfgPath)
		if err == nil {
			if err := writeExactBackup(filepath.Join(backup, "next-prompt-config.json"), cfg); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		changes, err := a.lodySync(exe, &remove)
		for _, line := range changes {
			fmt.Println(line)
		}
		if err != nil {
			return fmt.Errorf("lody (backups: %s): %w", backup, err)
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
		message, err := a.editPaseoConfig(backup, remove)
		if err != nil {
			return fmt.Errorf("paseo (backups: %s): %w", backup, err)
		}
		fmt.Printf("%-7s %s\n", "paseo", message)
	}
	if remove && wantRuntime {
		referenced, err := a.paseoReferencesManagedRuntime()
		if err != nil {
			return fmt.Errorf("runtime (backups: %s): %w", backup, err)
		}
		if referenced {
			return fmt.Errorf("runtime: paseo config still references %s; remove that plugin entry first (or run uninstall --only paseo,runtime)", a.paseoManagedPluginPath())
		}
		removed, err := a.removeRuntimeLocked()
		if err != nil {
			return err
		}
		if removed {
			fmt.Printf("%-7s removed: %s\n", "runtime", a.path("runtime"))
		} else {
			fmt.Printf("%-7s nothing to remove\n", "runtime")
		}
	}
	fmt.Println("backups: " + backup)
	fmt.Println("grok    reads the Claude and Codex hook files itself (compat.claude.hooks / compat.codex.hooks), nothing to install")
	return nil
}

func containsOwnedHookEntry(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if ownedHook(x["command"]) {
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

// hasOwnedHook reports whether a host settings file contains a next-prompt hook.
func hasOwnedHook(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	cfg, err := decodeInstallConfig(path, data)
	if err != nil {
		return false
	}
	for _, key := range []string{"hooks", "next-prompt", "np-shadow"} {
		if containsOwnedHookEntry(cfg[key]) {
			return true
		}
	}
	return false
}

// installHostHooks edits the CLI hook files. Claude goes last so the Grok compat decision knows
// whether ~/.codex/hooks.json was installed. A default install leaves a respected source's file
// alone unless it already has our hook (refreshed) or, for Claude, Grok needs it; uninstall always
// removes owned hooks.
func (a app) installHostHooks(wanted []string, exe, backup string, remove bool) error {
	cfg, _ := a.loadConfigSilent()
	var targets, claude []hostHook
	for _, target := range a.hostHooksFor(runtime.GOOS, a.windowsAppData(), remove) {
		if len(wanted) != 0 && !includes(wanted, target.source) {
			continue
		}
		if target.source == "claude" {
			claude = append(claude, target)
		} else {
			targets = append(targets, target)
		}
	}
	installed := make(map[string]bool)
	edit := func(target hostHook) (string, error) {
		message, err := a.editHostHook(target, exe, backup, remove)
		if err != nil {
			return "", fmt.Errorf("%s (backups: %s): %w", target.source, backup, err)
		}
		installed[target.source] = strings.HasPrefix(message, "installed in:")
		return message, nil
	}
	for _, target := range append(targets, claude...) {
		policy, _ := resolveNativePolicy(cfg, entryInstall, target.source, nil)
		// A missing file is reported by editHostHook as skipped (agy, whose file install may create,
		// is handled below like any other respected source).
		if remove || policy != nativeRespect || !exists(target.path) && target.source != "agy" {
			message, err := edit(target)
			if err != nil {
				return err
			}
			fmt.Printf("%-7s %s\n", target.source, message)
			continue
		}
		switch {
		case len(wanted) != 0:
			message, err := edit(target)
			if err != nil {
				return err
			}
			fmt.Printf("%-7s %s\n", target.source, message)
			if installed[target.source] {
				fmt.Printf("note: native policy for %[1]s is 'respect' (%[2]s turns are skipped; Grok compat still runs). Run 'next-prompt native %[1]s shadow' or 'override' to enable %[2]s hooks.\n",
					target.source, hookDisplayName(target.source))
			}
		case hasOwnedHook(target.path):
			if _, err := edit(target); err != nil {
				return err
			}
			fmt.Printf("%-7s refreshed existing hook (native=respect: skipped for %s turns; still active for Grok/compat harnesses)\n",
				target.source, hookDisplayName(target.source))
		case target.source == "claude" && !installed["codex"] && grokDetected(a.home):
			if _, err := edit(target); err != nil {
				return err
			}
			fmt.Printf("%-7s installed for Grok compat (~/.codex/hooks.json absent; idle for Claude under native=respect)\n", target.source)
		default:
			fmt.Printf("%-7s skipped (native=respect; pass '--only %s' to opt in for %s shadow/override%s)\n",
				target.source, target.source, hookDisplayName(target.source), map[bool]string{true: " or Grok compat"}[target.source == "claude"])
		}
	}
	if !remove && len(wanted) == 0 && !installed["codex"] && !installed["claude"] && grokDetected(a.home) {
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
