package platform

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

func ResolvedExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// createPrivateTempFileFn is a test seam over createPrivateTempFile.
var createPrivateTempFileFn = createPrivateTempFile

func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func StripUTF8BOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
}

func StagedFile(path string, data []byte, mode os.FileMode) (string, error) {
	var (
		f   *os.File
		err error
	)
	if mode&0077 == 0 {
		f, err = createPrivateTempFileFn(filepath.Dir(path), ".next-prompt.tmp-")
	} else {
		f, err = os.CreateTemp(filepath.Dir(path), ".next-prompt.tmp-*")
	}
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

func AtomicFile(path string, data []byte, mode os.FileMode) error {
	staged, err := StagedFile(path, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return ReplaceFile(staged, path)
}

// AcquireLock opens path and holds an exclusive lock until the caller closes the file.
func AcquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := Flock(f, LockExclusive); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// splitSafeRelativePath validates a slash-separated relative path confined strictly below a root directory.
func splitSafeRelativePath(rel string) ([]string, error) {
	if rel == "" {
		return nil, fmt.Errorf("empty relative path")
	}
	if runtime.GOOS == "windows" && strings.ContainsRune(rel, '\\') {
		return nil, fmt.Errorf("invalid relative path %q", rel)
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return nil, fmt.Errorf("invalid relative path %q", rel)
	}
	parts := strings.Split(clean, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, '\\') {
			return nil, fmt.Errorf("invalid relative path %q", rel)
		}
	}
	return parts, nil
}
