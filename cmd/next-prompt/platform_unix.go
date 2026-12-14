//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func flock(f *os.File, mode int) error {
	flags := syscall.LOCK_SH
	switch mode {
	case lockExclusive:
		flags = syscall.LOCK_EX
	case lockShared:
	default:
		return fmt.Errorf("invalid file lock mode %d", mode)
	}
	for {
		err := syscall.Flock(int(f.Fd()), flags)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func readFileShareDelete(path string) ([]byte, error) { return os.ReadFile(path) }

func replaceFile(src, dst string) error { return os.Rename(src, dst) }

func createPrivateFileExclusive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
}

func createPrivateTempFile(dir, prefix string) (*os.File, error) {
	return os.CreateTemp(dir, prefix+"*")
}

func acpPathCandidates(path string) []string { return []string{path} }

func checkExecutableAccess(path string) error {
	if err := checkRegularFile(path); err != nil {
		return err
	}
	return syscall.Access(path, 1)
}

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func hideChildWindow(*exec.Cmd) {}

// singleLinkRegularFile verifies the opened descriptor refers to a regular file with exactly one
// directory entry so in-place log truncation cannot alter an unrelated hard-linked file.
func singleLinkRegularFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("log path %s is not a regular file", f.Name())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 {
		return fmt.Errorf("log path %s has multiple hard links", f.Name())
	}
	return nil
}

func execPassthrough(argv []string) int {
	err := syscall.Exec(argv[0], argv, os.Environ())
	fmt.Fprintln(os.Stderr, "np-acp:", err)
	return acpExecStatus(err)
}

func notifyProxySignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
}

func startPipeSignalGuard() func() {
	// A Go handler produces EPIPE locally and resets the disposition on exec.
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() { signal.Stop(ch) }
}

func forwardProxySignal(p *os.Process, sig os.Signal) {
	_ = p.Signal(sig)
}

func terminateChildGraceful(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

func terminateChildForce(p *os.Process) error { return p.Signal(syscall.SIGKILL) }

func brokenPipeExitCode(err error) (int, bool) {
	if errors.Is(err, syscall.EPIPE) {
		return 128 + int(syscall.SIGPIPE), true
	}
	return 0, false
}

func signalExitStatus(exited *exec.ExitError, finish func()) (int, bool) {
	if status, ok := exited.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		finish()
		return exitWithACPSignal(status.Signal()), true
	}
	return 0, false
}

func exitWithACPSignal(sig syscall.Signal) int {
	signal.Reset(sig)
	switch sig {
	case syscall.SIGTERM, syscall.SIGKILL:
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			fmt.Fprintln(os.Stderr, "np-acp:", err)
			return 128 + int(sig)
		}
		for {
			time.Sleep(time.Hour)
		}
	default:
		// Exec restores native dispositions for signals Go handles itself.
		// INT and HUP may have been ignored by the original launcher. Install
		// a handler so exec can reset them to their terminating defaults.
		if sig == syscall.SIGINT || sig == syscall.SIGHUP {
			signal.Notify(make(chan os.Signal, 1), sig)
		}
		code := `ulimit -c 0; trap - "$1"; kill -"$1" "$$"; /bin/sleep 0.1; exit "$((128 + $1))"`
		err := syscall.Exec("/bin/sh", []string{"sh", "-c", code, "next-prompt", strconv.Itoa(int(sig))}, os.Environ())
		fmt.Fprintln(os.Stderr, "np-acp:", err)
		return 128 + int(sig)
	}
}
