//go:build windows

package platform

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

func Flock(f *os.File, mode int) error {
	var flags uint32
	switch mode {
	case LockExclusive:
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK
	case LockShared:
	default:
		return fmt.Errorf("invalid file lock mode %d", mode)
	}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, ^uint32(0), ^uint32(0), &windows.Overlapped{})
}

// singleLinkRegularFile verifies the opened handle refers to a regular non-reparse file with
// exactly one hard link so in-place log truncation cannot alter an unrelated hard-linked file.
func SingleLinkRegularFile(f *os.File) error {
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
func ReplaceFile(src, dst string) error {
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
	return ToWindowsLongPath(filepath.Clean(path))
}

// readFileShareDelete opens a file for reading with FILE_SHARE_DELETE and retries
// briefly on transient Windows sharing/access errors during concurrent atomic renames.
func ReadFileShareDelete(path string) ([]byte, error) {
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
func CreatePrivateFileExclusive(path string) (*os.File, error) {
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
		f, err := CreatePrivateFileExclusive(name)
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

func ACPPathCandidates(path string) []string {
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

func CheckExecutableAccess(path string) error {
	if err := CheckRegularFile(path); err != nil {
		return err
	}
	if !slices.Contains(executableExtensions(), strings.ToLower(filepath.Ext(path))) {
		return fmt.Errorf("%s has no executable PATHEXT extension", path)
	}
	return nil
}

func DetachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
		HideWindow:    true,
	}
}

func HideChildWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.SysProcAttr.HideWindow = true
}

func Exec(argv []string) int {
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
	return ACPExecStatus(err)
}

func NotifyProxySignals(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt) }

func StartPipeSignalGuard() func() { return func() {} }

func ForwardProxySignal(p *os.Process, _ os.Signal) { _ = TerminateChildGraceful(p) }

func TerminateChildGraceful(p *os.Process) error { return p.Kill() }

func TerminateChildForce(p *os.Process) error { return p.Kill() }

func BrokenPipeExitCode(error) (int, bool) { return 0, false }

func SignalExitStatus(*exec.ExitError, func()) (int, bool) { return 0, false }

func verifyWindowsNonReparseDirChain(root string, dirs []string) (string, bool, error) {
	cur := filepath.Clean(root)
	checkDir := func(p string) (bool, error) {
		ptr, err := windows.UTF16PtrFromString(windowsLongPath(p))
		if err != nil {
			return false, err
		}
		attrs, err := windows.GetFileAttributes(ptr)
		if err != nil {
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
				return false, nil
			}
			return false, err
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return false, fmt.Errorf("%s is not a regular directory", p)
		}
		return true, nil
	}
	ok, err := checkDir(cur)
	if err != nil || !ok {
		return "", ok, err
	}
	for _, seg := range dirs {
		cur = filepath.Join(cur, seg)
		ok, err = checkDir(cur)
		if err != nil || !ok {
			return "", ok, err
		}
	}
	return cur, true, nil
}

func readAllWindowsHandle(h windows.Handle) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32*1024)
	for {
		var done uint32
		err := windows.ReadFile(h, buf, &done, nil)
		if done > 0 {
			out = append(out, buf[:done]...)
		}
		if err != nil {
			if errors.Is(err, windows.ERROR_HANDLE_EOF) {
				return out, nil
			}
			return nil, err
		}
		if done == 0 {
			return out, nil
		}
	}
}

// RemoveVerifiedRegularFile opens rel strictly inside root with FILE_FLAG_OPEN_REPARSE_POINT
// and without write/delete sharing, verifies match(content) from the opened handle, and marks
// that exact handle for deletion via FileDispositionInfo.
func RemoveVerifiedRegularFile(root, rel string, match func([]byte) bool) (removed bool, preserved bool, err error) {
	parts, err := splitSafeRelativePath(rel)
	if err != nil {
		return false, false, err
	}
	parentDir, exists, err := verifyWindowsNonReparseDirChain(root, parts[:len(parts)-1])
	if err != nil || !exists {
		return false, false, err
	}
	target := filepath.Join(parentDir, parts[len(parts)-1])
	ptr, err := windows.UTF16PtrFromString(windowsLongPath(target))
	if err != nil {
		return false, false, err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ|windows.DELETE,
		windows.FILE_SHARE_READ,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, false, nil
		}
		return false, false, err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, false, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, true, nil
	}
	data, err := readAllWindowsHandle(h)
	if err != nil {
		return false, false, err
	}
	if !match(data) {
		return false, true, nil
	}
	var disp struct{ DeleteFile byte }
	disp.DeleteFile = 1
	if err := windows.SetFileInformationByHandle(
		h,
		windows.FileDispositionInfo,
		(*byte)(unsafe.Pointer(&disp)),
		uint32(unsafe.Sizeof(disp)),
	); err != nil {
		return false, false, err
	}
	return true, false, nil
}

// RemoveEmptyDirWithin removes an empty subdirectory relDir confined strictly inside root
// without following reparse points. Non-empty or absent directories are ignored cleanly.
func RemoveEmptyDirWithin(root, relDir string) error {
	parts, err := splitSafeRelativePath(relDir)
	if err != nil {
		return err
	}
	parentDir, exists, err := verifyWindowsNonReparseDirChain(root, parts[:len(parts)-1])
	if err != nil || !exists {
		return err
	}
	target := filepath.Join(parentDir, parts[len(parts)-1])
	ptr, err := windows.UTF16PtrFromString(windowsLongPath(target))
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		ptr,
		windows.DELETE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(h)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil
	}
	var disp struct{ DeleteFile byte }
	disp.DeleteFile = 1
	err = windows.SetFileInformationByHandle(
		h,
		windows.FileDispositionInfo,
		(*byte)(unsafe.Pointer(&disp)),
		uint32(unsafe.Sizeof(disp)),
	)
	if err == nil || errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	return err
}
