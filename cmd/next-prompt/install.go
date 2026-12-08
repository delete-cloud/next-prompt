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

func (a app) hostHooks() []hostHook {
	return []hostHook{
		{"claude", filepath.Join(a.home, ".claude", "settings.json")},
		{"codex", filepath.Join(a.home, ".codex", "hooks.json")},
		{"devin", filepath.Join(a.home, ".config", "devin", "config.json")},
		{"agy", filepath.Join(a.home, ".gemini", "config", "hooks.json")},
	}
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

func ownedHook(value any) bool {
	command := str(value)
	for _, mark := range []string{hookMark, windowsHookMark, "next_prompt.py", "np_shadow.py"} {
		if strings.Contains(command, mark) {
			return true
		}
	}
	return false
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

func stagedFile(path string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".next-prompt.tmp-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func atomicFile(path string, data []byte, mode os.FileMode) error {
	staged, err := stagedFile(path, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return replaceFile(staged, path)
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

func replaceInstallConfig(path, real, backup string, before, after []byte, mode os.FileMode, created bool) error {
	staged, err := stagedFile(real, after, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if !created {
		name := filepath.ToSlash(path)
		if runtime.GOOS == "windows" {
			// A drive colon is invalid in a Windows backup basename.
			name = strings.ReplaceAll(name, ":", "__")
		}
		filename := strings.ReplaceAll(strings.TrimLeft(name, "/"), "/", "__")
		if err := writeExactBackup(filepath.Join(backup, filename), before); err != nil {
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
	return os.Rename(staged, real)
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
	for _, target := range a.hostHooks() {
		if len(wanted) != 0 && !includes(wanted, target.source) {
			continue
		}
		message, err := a.editHostHook(target, exe, backup, remove)
		if err != nil {
			return fmt.Errorf("%s (backups: %s): %w", target.source, backup, err)
		}
		fmt.Printf("%-7s %s\n", target.source, message)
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
