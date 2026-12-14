//go:build windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func flock(f *os.File, mode int) error {
	var flags uint32
	switch mode {
	case lockExclusive:
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	case lockShared:
	default:
		return fmt.Errorf("invalid file lock mode %d", mode)
	}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, ^uint32(0), ^uint32(0), &windows.Overlapped{})
}

// singleLinkRegularFile verifies the opened handle refers to a regular non-reparse file with
// exactly one hard link so in-place log truncation cannot alter an unrelated hard-linked file.
func singleLinkRegularFile(f *os.File) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("log path %s is not a regular file", f.Name())
	}
	if info.NumberOfLinks != 1 {
		return fmt.Errorf("log path %s has multiple hard links", f.Name())
	}
	return nil
}

func isWindowsTransientShareErr(err error) bool {
	var se syscall.Errno
	if errors.As(err, &se) {
		switch windows.Errno(se) {
		case windows.ERROR_ACCESS_DENIED, windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION:
			return true
		}
	}
	var we windows.Errno
	if errors.As(err, &we) {
		switch we {
		case windows.ERROR_ACCESS_DENIED, windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION:
			return true
		}
	}
	return false
}

// replaceFile atomically replaces dst with src, retrying briefly on transient Windows
// sharing/access errors when an uncoordinated reader (e.g., AV/indexer or pre-lock read)
// holds a handle to dst during MoveFileExW.
func replaceFile(src, dst string) error {
	var err error
	for attempt := 0; attempt < 25; attempt++ {
		err = os.Rename(src, dst)
		if err == nil || !isWindowsTransientShareErr(err) {
			return err
		}
		time.Sleep(time.Duration(min(2*(attempt+1), 10)) * time.Millisecond)
	}
	return err
}

// windowsLongPath normalizes absolute Windows paths at or above 248 bytes
// with the Win32 extended-length prefix (\\?\ or \\?\UNC\) so direct
// windows.CreateFile calls succeed beyond MAX_PATH.
func windowsLongPath(path string) string {
	return toWindowsLongPath(filepath.Clean(path))
}

// readFileShareDelete opens a file for reading with FILE_SHARE_DELETE and retries
// briefly on transient Windows sharing/access errors during concurrent atomic renames.
func readFileShareDelete(path string) ([]byte, error) {
	namePtr, err := windows.UTF16PtrFromString(windowsLongPath(path))
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	for attempt := 0; attempt < 25; attempt++ {
		h, err = windows.CreateFile(
			namePtr,
			windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if err == nil {
			break
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, os.ErrNotExist
		}
		if !isWindowsTransientShareErr(err) {
			return nil, err
		}
		time.Sleep(time.Duration(min(2*(attempt+1), 10)) * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return io.ReadAll(f)
}

// createPrivateFileExclusive creates a new file with a protected owner-only DACL at creation time,
// preventing inherited ACLs on a shared directory from exposing stored API keys or backups.
func createPrivateFileExclusive(path string) (*os.File, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return nil, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}}, nil)
	runtime.KeepAlive(user)
	if err != nil {
		return nil, err
	}
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		return nil, err
	}
	if err := sd.SetDACL(acl, true, false); err != nil {
		runtime.KeepAlive(acl)
		return nil, err
	}
	if err := sd.SetControl(windows.SE_DACL_PROTECTED, windows.SE_DACL_PROTECTED); err != nil {
		runtime.KeepAlive(acl)
		return nil, err
	}
	relSD, err := sd.ToSelfRelative()
	runtime.KeepAlive(sd)
	if err != nil {
		runtime.KeepAlive(acl)
		return nil, err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: relSD,
	}
	namePtr, err := windows.UTF16PtrFromString(windowsLongPath(path))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		sa,
		windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	runtime.KeepAlive(acl)
	runtime.KeepAlive(relSD)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func createPrivateTempFile(dir, prefix string) (*os.File, error) {
	for i := 0; i < 64; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, prefix+hex.EncodeToString(rnd[:]))
		f, err := createPrivateFileExclusive(name)
		if errors.Is(err, windows.ERROR_FILE_EXISTS) {
			continue
		}
		return f, err
	}
	return nil, errors.New("could not create unique private temp file")
}

func executableExtensions() []string {
	if value := os.Getenv("PATHEXT"); value != "" {
		var extensions []string
		for _, ext := range strings.Split(strings.ToLower(value), ";") {
			if ext == "" {
				continue
			}
			extensions = append(extensions, "."+strings.TrimPrefix(ext, "."))
		}
		return extensions
	}
	return []string{".exe", ".cmd", ".bat", ".com"}
}

func acpPathCandidates(path string) []string {
	if ext := strings.ToLower(filepath.Ext(path)); slices.Contains(executableExtensions(), ext) {
		return []string{path}
	}
	extensions := executableExtensions()
	candidates := make([]string, 0, len(extensions)+1)
	for _, ext := range extensions {
		candidates = append(candidates, path+ext)
	}
	return append(candidates, path)
}

func checkExecutableAccess(path string) error {
	if err := checkRegularFile(path); err != nil {
		return err
	}
	if !slices.Contains(executableExtensions(), strings.ToLower(filepath.Ext(path))) {
		return fmt.Errorf("%s has no executable PATHEXT extension", path)
	}
	return nil
}

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
		HideWindow:    true,
	}
}

func hideChildWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.HideWindow = true
}

func execPassthrough(argv []string) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return exited.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "np-acp:", err)
	return acpExecStatus(err)
}

func notifyProxySignals(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt) }

func startPipeSignalGuard() func() { return func() {} }

func forwardProxySignal(p *os.Process, _ os.Signal) { _ = terminateChildGraceful(p) }

func terminateChildGraceful(p *os.Process) error { return p.Kill() }

func terminateChildForce(p *os.Process) error { return p.Kill() }

func brokenPipeExitCode(error) (int, bool) { return 0, false }

func signalExitStatus(*exec.ExitError, func()) (int, bool) { return 0, false }
