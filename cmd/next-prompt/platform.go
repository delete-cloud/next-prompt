package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	lockExclusive = iota + 1
	lockShared
)

var passthroughExec = execPassthrough

func isExecutableFile(path string) bool { return checkExecutableAccess(path) == nil }

func checkRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be an executable regular file", path)
	}
	return nil
}

func acpExecStatus(err error) int {
	if errors.Is(err, os.ErrNotExist) {
		return 127
	}
	return 126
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

func samePathForOS(a, b, goos string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if goos == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func samePath(a, b string) bool {
	return samePathForOS(a, b, runtime.GOOS)
}

func sameResolvedPath(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(filepath.Clean(a))
	rb, errB := filepath.EvalSymlinks(filepath.Clean(b))
	return errA == nil && errB == nil && samePath(ra, rb)
}

func lodyPlatform(goos, arch string) string {
	if goos == "windows" {
		goos = "win32"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	return goos + "-" + arch
}

func insidePath(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func globPaths(pattern string) []string {
	paths, _ := filepath.Glob(pattern)
	return paths
}

// stripWindowsExeExt removes a trailing Windows executable extension (.exe, .cmd, .bat, .com)
// case-insensitively, leaving extension-only names unchanged.
func stripWindowsExeExt(name string) string {
	ext := filepath.Ext(name)
	switch strings.ToLower(ext) {
	case ".exe", ".cmd", ".bat", ".com":
		if len(name) > len(ext) {
			return name[:len(name)-len(ext)]
		}
	}
	return name
}

// baseCommandName returns the basename of command with any trailing Windows executable
// extension stripped, treating both '/' and '\' as path separators.
func baseCommandName(command string) string {
	trimmed := strings.TrimRight(command, `/\`)
	if trimmed == "" {
		return ""
	}
	if i := strings.LastIndexAny(trimmed, `/\`); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	return stripWindowsExeExt(trimmed)
}
