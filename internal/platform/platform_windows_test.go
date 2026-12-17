package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func assertProtectedDACL(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", path, err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("Control(%s): %v", path, err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s DACL is not protected (control=0x%x)", path, control)
	}
}

func TestCreatePrivateFileExclusiveUnderGC(t *testing.T) {
	dir := t.TempDir()
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			_ = make([]byte, 64*1024)
			runtime.GC()
		}
	}()
	defer func() {
		stop.Store(true)
		<-done
	}()

	for i := 0; i < 64; i++ {
		runtime.GC()
		path := filepath.Join(dir, fmt.Sprintf("private-%02d.json", i))
		f, err := CreatePrivateFileExclusive(path)
		if err != nil {
			t.Fatalf("iteration %d: createPrivateFileExclusive: %v", i, err)
		}
		payload := fmt.Sprintf("{\"iter\":%d}\n", i)
		if _, err := f.WriteString(payload); err != nil {
			_ = f.Close()
			t.Fatalf("iteration %d: write: %v", i, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("iteration %d: close: %v", i, err)
		}
		got, err := ReadFileShareDelete(path)
		if err != nil || string(got) != payload {
			t.Fatalf("iteration %d: read back = (%q, %v), want %q", i, string(got), err, payload)
		}
		if i == 0 || i == 63 {
			assertProtectedDACL(t, path)
		}
	}
}

func TestHideChildWindowWindows(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	HideChildWindow(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("hideChildWindow on nil SysProcAttr = %+v", cmd.SysProcAttr)
	}

	existing := exec.Command("cmd.exe", "/c", "echo", "ok")
	existing.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:    windows.CREATE_NEW_PROCESS_GROUP,
		NoInheritHandles: true,
		CmdLine:          "keep-me",
	}
	HideChildWindow(existing)
	wantFlags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	if existing.SysProcAttr.CreationFlags != wantFlags || !existing.SysProcAttr.HideWindow ||
		!existing.SysProcAttr.NoInheritHandles || existing.SysProcAttr.CmdLine != "keep-me" {
		t.Fatalf("hideChildWindow clobbered existing SysProcAttr: %+v", existing.SysProcAttr)
	}
}

func TestAtomicFilePrivateDACLWindows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ignored.json")
	if err := AtomicFile(path, []byte(`{"v":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	assertProtectedDACL(t, path)
}

func TestSameResolvedPathWindowsCaseInsensitive(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "MixedCaseDir")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if !SameResolvedPath(sub, strings.ToLower(sub)) {
		t.Fatalf("sameResolvedPath(%q, %q) = false, want true on Windows", sub, strings.ToLower(sub))
	}
}

func TestPinWindowsNonReparseDirChainBlocksRename(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "runtime", "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	_, parentFinal, closeAll, exists, err := pinWindowsNonReparseDirChain(root, []string{"runtime", "sub"})
	if err != nil || !exists || parentFinal == "" {
		t.Fatalf("pinWindowsNonReparseDirChain = (%q, %v, %v)", parentFinal, exists, err)
	}
	defer closeAll()

	renamed := filepath.Join(root, "runtime-moved")
	if err := os.Rename(filepath.Join(root, "runtime"), renamed); err == nil {
		_ = os.Rename(renamed, filepath.Join(root, "runtime"))
		t.Fatal("expected os.Rename of pinned ancestor directory to fail while handles are held")
	}
}
