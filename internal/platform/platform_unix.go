//go:build unix

package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func Flock(f *os.File, mode int) error {
	flags := syscall.LOCK_SH
	switch mode {
	case LockExclusive:
		flags = syscall.LOCK_EX
	case LockShared:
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

func ReadFileShareDelete(path string) ([]byte, error) { return os.ReadFile(path) }

func ReplaceFile(src, dst string) error { return os.Rename(src, dst) }

func CreatePrivateFileExclusive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
}

func createPrivateTempFile(dir, prefix string) (*os.File, error) {
	return os.CreateTemp(dir, prefix+"*")
}

func ACPPathCandidates(path string) []string { return []string{path} }

func CheckExecutableAccess(path string) error {
	if err := CheckRegularFile(path); err != nil {
		return err
	}
	return syscall.Access(path, 1)
}

func DetachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func HideChildWindow(*exec.Cmd) {}

// SingleLinkRegularFile verifies the opened descriptor refers to a regular file with exactly one
// directory entry so in-place log truncation cannot alter an unrelated hard-linked file.
func SingleLinkRegularFile(f *os.File) error {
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

func Exec(argv []string) int {
	err := syscall.Exec(argv[0], argv, os.Environ())
	fmt.Fprintln(os.Stderr, "np-acp:", err)
	return ACPExecStatus(err)
}

func NotifyProxySignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
}

func StartPipeSignalGuard() func() {
	// A Go handler produces EPIPE locally and resets the disposition on exec.
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() { signal.Stop(ch) }
}

func ForwardProxySignal(p *os.Process, sig os.Signal) {
	_ = p.Signal(sig)
}

func TerminateChildGraceful(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

func TerminateChildForce(p *os.Process) error { return p.Signal(syscall.SIGKILL) }

func BrokenPipeExitCode(err error) (int, bool) {
	if errors.Is(err, syscall.EPIPE) {
		return 128 + int(syscall.SIGPIPE), true
	}
	return 0, false
}

func SignalExitStatus(exited *exec.ExitError, finish func()) (int, bool) {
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

func openNoFollowDirChain(root string, dirs []string) (int, bool, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return -1, false, nil
		}
		return -1, false, err
	}
	for _, seg := range dirs {
		next, err := unix.Openat(fd, seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			if errors.Is(err, unix.ENOENT) {
				return -1, false, nil
			}
			return -1, false, err
		}
		fd = next
	}
	return fd, true, nil
}

func readAllFD(fd int) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32*1024)
	for {
		n, err := unix.Read(fd, buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
	}
}

// RemoveVerifiedRegularFile opens rel strictly inside root without following symlinks on any
// intermediate segment or leaf, reads from the opened descriptor, verifies match(content),
// re-checks directory-entry identity (Dev, Ino, Size, Mtime, Ctime) under the pinned parent
// directory descriptor while holding the file descriptor open, and unlinks via unlinkat.
// Cooperating next-prompt writers are serialized by the caller's installer lock; descriptor-pinned
// openat/unlinkat eliminates symlink directory-escape races, while POSIX itself offers no atomic
// conditional-unlink syscall against uncoordinated same-directory external replacement.
// Returns (true, false, nil) if removed, (false, true, nil) if preserved (modified or non-regular),
// (false, false, nil) if already absent, or an error on I/O, symlink-ancestor, or concurrent swap.
func RemoveVerifiedRegularFile(root, rel string, match func([]byte) bool) (removed bool, preserved bool, err error) {
	parts, err := splitSafeRelativePath(rel)
	if err != nil {
		return false, false, err
	}
	parentFD, exists, err := openNoFollowDirChain(root, parts[:len(parts)-1])
	if err != nil || !exists {
		return false, false, err
	}
	defer unix.Close(parentFD)

	leaf := parts[len(parts)-1]
	leafFD, err := unix.Openat(parentFD, leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, false, nil
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EISDIR) {
			return false, true, nil
		}
		return false, false, err
	}
	defer unix.Close(leafFD)

	var fSt unix.Stat_t
	if err := unix.Fstat(leafFD, &fSt); err != nil {
		return false, false, err
	}
	if (fSt.Mode & unix.S_IFMT) != unix.S_IFREG {
		return false, true, nil
	}
	data, err := readAllFD(leafFD)
	if err != nil {
		return false, false, err
	}
	if !match(data) {
		return false, true, nil
	}
	var atSt unix.Stat_t
	if err := unix.Fstatat(parentFD, leaf, &atSt, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, false, nil
		}
		return false, false, err
	}
	if atSt.Dev != fSt.Dev || atSt.Ino != fSt.Ino || atSt.Size != fSt.Size || atSt.Mtim != fSt.Mtim || atSt.Ctim != fSt.Ctim {
		return false, false, fmt.Errorf("%s changed concurrently during prune", rel)
	}
	if err := unix.Unlinkat(parentFD, leaf, 0); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, false, nil
		}
		return false, false, err
	}
	return true, false, nil
}

// RemoveEmptyDirWithin removes an empty subdirectory relDir confined strictly inside root
// without following symlinks. Non-empty or already-absent directories are ignored cleanly.
func RemoveEmptyDirWithin(root, relDir string) error {
	parts, err := splitSafeRelativePath(relDir)
	if err != nil {
		return err
	}
	parentFD, exists, err := openNoFollowDirChain(root, parts[:len(parts)-1])
	if err != nil || !exists {
		return err
	}
	defer unix.Close(parentFD)

	leaf := parts[len(parts)-1]
	err = unix.Unlinkat(parentFD, leaf, unix.AT_REMOVEDIR)
	if err == nil || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return nil
	}
	return err
}
