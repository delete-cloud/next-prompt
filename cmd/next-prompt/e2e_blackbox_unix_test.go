//go:build !windows

package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
)

func e2eLauncherCommand(ctx context.Context, dataDir, source, fakeAgent string) *exec.Cmd {
	launcher := filepath.Join(dataDir, "runtime", "launchers", "np-acp")
	return exec.CommandContext(ctx, launcher, "--source", source, "--", fakeAgent, "--stdio")
}

func e2eConfigureProcessTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func e2eKillProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

func e2eBaseEnv(tmpDir string) []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"TMPDIR=" + tmpDir,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	}
}
