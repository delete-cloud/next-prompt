//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func e2eSystemRoot() string {
	if s := os.Getenv("SystemRoot"); s != "" {
		return s
	}
	if s := os.Getenv("WINDIR"); s != "" {
		return s
	}
	return `C:\Windows`
}

func e2eLauncherCommand(ctx context.Context, dataDir, source, fakeAgent string) *exec.Cmd {
	cmdExe := filepath.Join(e2eSystemRoot(), "System32", "cmd.exe")
	launcher := filepath.Join(dataDir, "runtime", "launchers", "np-acp.cmd")
	cmd := exec.CommandContext(ctx, cmdExe)
	// cmd.exe /c strips the first and last quote when multiple quoted paths appear, so wrap
	// the entire command string in an outer pair of quotes and pass /d to disable AutoRun.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /d /c ""%s" --source %s -- "%s" --stdio"`, cmdExe, launcher, source, fakeAgent),
	}
	return cmd
}

func e2eConfigureProcessTree(cmd *exec.Cmd) {}

func e2eKillProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	taskkill := filepath.Join(e2eSystemRoot(), "System32", "taskkill.exe")
	_ = exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	_ = cmd.Process.Kill()
}

func e2eBaseEnv(tmpDir string) []string {
	allow := map[string]bool{
		"SYSTEMROOT":             true,
		"WINDIR":                 true,
		"COMSPEC":                true,
		"PATHEXT":                true,
		"SYSTEMDRIVE":            true,
		"OS":                     true,
		"NUMBER_OF_PROCESSORS":   true,
		"PROCESSOR_ARCHITECTURE": true,
		"PROGRAMFILES":           true,
		"PROGRAMFILES(X86)":      true,
		"COMMONPROGRAMFILES":     true,
	}
	sysRoot := e2eSystemRoot()
	var out []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if allow[strings.ToUpper(key)] {
			out = append(out, kv)
		}
	}
	return append(out,
		"PATH="+filepath.Join(sysRoot, "System32")+";"+sysRoot,
		"TEMP="+tmpDir,
		"TMP="+tmpDir,
	)
}
