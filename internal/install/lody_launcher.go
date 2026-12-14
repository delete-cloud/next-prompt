package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func IsACPLauncher(path string) (bool, error) {
	if NativeLodyPath(path) {
		spec, err := ReadLodyLauncherSpec(path)
		if spec != nil || err != nil {
			return spec != nil, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 400))
	return bytes.Contains(data, []byte("next-prompt: launcher")), err
}

func OriginalACPPath(path string) string {
	ext := filepath.Ext(path)
	if slices.Contains([]string{".js", ".mjs", ".cjs"}, ext) {
		return strings.TrimSuffix(path, ext) + ".next-prompt-orig" + ext
	}
	return path + ".next-prompt-orig"
}

const LodyLauncherSuffix = ".next-prompt-launcher.json"

type LodyLauncherSpec struct {
	Mark              string `json:"mark"`
	Source            string `json:"source"`
	Real              string `json:"real"`
	Always            bool   `json:"always"`
	ShimSHA256        string `json:"shim_sha256,omitempty"`
	PendingShimSHA256 string `json:"pending_shim_sha256,omitempty"`
}

// Test hook invoked during native launcher upgrade after the binary is replaced
// and before the final sidecar metadata is committed.
var afterNativeLauncherBinaryWrite func() error

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return store.SHA256Hex(data), nil
}

func nativeEntryMatchesShim(path string, spec LodyLauncherSpec) (bool, error) {
	if spec.ShimSHA256 == "" && spec.PendingShimSHA256 == "" {
		return false, fmt.Errorf("launcher metadata for %s is missing shim_sha256", path)
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return false, err
	}
	return (spec.ShimSHA256 != "" && sum == spec.ShimSHA256) ||
		(spec.PendingShimSHA256 != "" && sum == spec.PendingShimSHA256), nil
}

func NativeLodyPath(path string) bool { return strings.EqualFold(filepath.Ext(path), ".exe") }

func ReadLodyLauncherSpec(path string) (*LodyLauncherSpec, error) {
	sidecar := path + LodyLauncherSuffix
	if _, err := regularEntry(sidecar); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	data, err := os.ReadFile(sidecar)
	if err != nil {
		return nil, err
	}
	var spec LodyLauncherSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("%s: %w", sidecar, err)
	}
	relative, err := filepath.Rel(OriginalACPPath(path), spec.Real)
	if !strings.HasPrefix(spec.Mark, lodyLauncherMark) || strings.TrimSpace(spec.Source) == "" ||
		!filepath.IsAbs(spec.Real) || err != nil || relative != "." {
		return nil, fmt.Errorf("%s: invalid Lody launcher metadata", sidecar)
	}
	return &spec, nil
}

func (spec LodyLauncherSpec) Arguments(args []string) []string {
	shimArgs := []string{"--source", spec.Source}
	if spec.Always {
		shimArgs = append(shimArgs, "--always")
	}
	return append(append(shimArgs, "--real", spec.Real, "--"), args...)
}

func wrapNativeLody(exe string, entry LodyEntry) (string, error) {
	path, err := filepath.Abs(entry.Path)
	if err != nil {
		return "", err
	}
	source, err := regularEntry(path)
	if err != nil {
		return "", err
	}
	binary, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	if !NativeLodyPath(exe) || !binary.Mode().IsRegular() {
		return "", fmt.Errorf("native Lody launcher requires a next-prompt .exe file: %s", exe)
	}
	if os.SameFile(source, binary) {
		return "", fmt.Errorf("cannot wrap next-prompt itself: %s", path)
	}
	payload, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	original := OriginalACPPath(path)
	spec := LodyLauncherSpec{
		Mark:       lodyLauncherMark,
		Source:     entry.Source,
		Real:       original,
		Always:     entry.Always,
		ShimSHA256: store.SHA256Hex(payload),
	}
	current, err := ReadLodyLauncherSpec(path)
	if err != nil {
		return "", err
	}
	sidecar := path + LodyLauncherSuffix
	if current != nil {
		matches, err := nativeEntryMatchesShim(path, *current)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			// Only treat a mismatched target as a Lody in-place repair if it is a
			// positively verified valid Windows PE executable; otherwise fail closed
			// and preserve the existing backup and sidecar untouched.
			if err := verifyValidLodyReplacement(path); err != nil {
				return "", fmt.Errorf("conflict: %s does not match installed launcher and is not a valid PE replacement (preserving backup %s): %w", path, original, err)
			}
			origInfo, origErr := os.Lstat(original)
			if origErr == nil {
				if !origInfo.Mode().IsRegular() {
					return "", fmt.Errorf("conflict: backup %s is not a regular file", original)
				}
				if !os.SameFile(source, origInfo) {
					if err := os.Remove(original); err != nil && !errors.Is(err, os.ErrNotExist) {
						return "", err
					}
				}
			} else if !errors.Is(origErr, os.ErrNotExist) {
				return "", origErr
			}
			if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			current = nil
		} else {
			backup, err := regularEntry(original)
			if err != nil {
				return "", fmt.Errorf("launcher original: %w", err)
			}
			if os.SameFile(source, backup) {
				// An interrupted installation published metadata and the backup
				// before replacing the original executable.
				if _, err := restoreNativeLody(path, *current); err != nil {
					return "", err
				}
				current = nil
			}
		}
	} else {
		wrapped, werr := isTextLodyLauncher(path)
		if werr != nil {
			return "", fmt.Errorf("inspect %s: %w", path, werr)
		}
		if wrapped {
			// Restore a legacy shell wrapper before replacing it with a native one.
			if _, err := regularEntry(original); err != nil {
				return "", fmt.Errorf("legacy launcher original: %w", err)
			}
			if _, err := restoreLody(path); err != nil {
				return "", err
			}
			source, err = regularEntry(path)
			if err != nil {
				return "", err
			}
		} else if origInfo, origErr := os.Lstat(original); origErr == nil {
			if !origInfo.Mode().IsRegular() || !os.SameFile(source, origInfo) {
				return "", fmt.Errorf("conflict: backup %s already exists for %s without launcher metadata %s; inspect and resolve before wrapping", original, path, sidecar)
			}
		} else if !errors.Is(origErr, os.ErrNotExist) {
			return "", origErr
		}
	}
	if current == nil {
		if err := verifyValidLodyReplacement(path); err != nil {
			return "", fmt.Errorf("refusing to wrap anomalous executable %s: %w", path, err)
		}
	}
	metadata, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	metadata = append(metadata, '\n')

	if current != nil {
		old, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		change := ""
		if !bytes.Equal(old, payload) {
			// Publish the verified on-disk shim SHA-256 alongside the incoming hash before
			// replacing the executable so even consecutive interrupted upgrades (v1->v2, then v3)
			// never lose the on-disk hash and misidentify the shim as a Lody-repaired original.
			prepared := *current
			prepared.ShimSHA256 = store.SHA256Hex(old)
			prepared.PendingShimSHA256 = spec.ShimSHA256
			prepData, err := json.Marshal(prepared)
			if err != nil {
				return "", err
			}
			if err := platform.AtomicFile(sidecar, append(prepData, '\n'), 0600); err != nil {
				return "", err
			}
			if err := platform.AtomicFile(path, payload, 0755); err != nil {
				return "", err
			}
			change = "launcher updated"
			if afterNativeLauncherBinaryWrite != nil {
				if err := afterNativeLauncherBinaryWrite(); err != nil {
					return change, err
				}
			}
			if err := platform.AtomicFile(sidecar, metadata, 0600); err != nil {
				return change, err
			}
			return change, nil
		}
		if *current != spec {
			if err := platform.AtomicFile(sidecar, metadata, 0600); err != nil {
				return change, err
			}
			change = "launcher updated"
		}
		return change, nil
	}

	staged, err := platform.StagedFile(path, payload, 0755)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged)
	stagedSpec, err := platform.StagedFile(sidecar, metadata, 0600)
	if err != nil {
		return "", err
	}
	defer os.Remove(stagedSpec)
	// Preserve the original inode without overwriting an existing backup.
	// Publish metadata before the shim becomes visible at the runtime path.
	linkErr := os.Link(path, original)
	if linkErr != nil && !errors.Is(linkErr, os.ErrExist) {
		return "", fmt.Errorf("preserve original executable: %w", linkErr)
	}
	removeNewBackup := func() error {
		if linkErr == nil {
			return os.Remove(original)
		}
		return nil
	}
	backup, err := regularEntry(original)
	if err != nil || !os.SameFile(source, backup) {
		return "", errors.Join(fmt.Errorf("cannot preserve original executable %s", path), linkErr, err, removeNewBackup())
	}
	if err := os.Link(stagedSpec, sidecar); err != nil {
		return "", errors.Join(err, removeNewBackup())
	}
	dest, err := regularEntry(path)
	if err != nil || !os.SameFile(source, dest) {
		err = errors.Join(fmt.Errorf("%s changed during launcher install", path), err)
	} else {
		err = platform.ReplaceFile(staged, path)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(sidecar), removeNewBackup())
	}
	return "launcher installed", nil
}

func restoreNativeLody(path string, spec LodyLauncherSpec) (string, error) {
	sidecar := path + LodyLauncherSuffix
	current, err := regularEntry(path)
	if err != nil {
		return "", err
	}
	original, origErr := os.Lstat(spec.Real)
	if errors.Is(origErr, os.ErrNotExist) {
		// Interrupted restore after renaming original back but before deleting sidecar:
		// if path is no longer our shim and is a valid PE binary, finish cleanup cleanly so uninstall is idempotent.
		matches, err := nativeEntryMatchesShim(path, spec)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			if err := verifyValidLodyReplacement(path); err != nil {
				return "", fmt.Errorf("conflict: %s does not match launcher and is not a valid PE executable while %s is missing: %w", path, spec.Real, err)
			}
			return "original restored", os.Remove(sidecar)
		}
		return "", fmt.Errorf("launcher original: %w", origErr)
	}
	if origErr != nil {
		return "", fmt.Errorf("launcher original: %w", origErr)
	}
	if !original.Mode().IsRegular() {
		return "", fmt.Errorf("conflict: launcher original %s is not a regular file", spec.Real)
	}
	if !os.SameFile(current, original) {
		matches, err := nativeEntryMatchesShim(path, spec)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			// Lody repaired or replaced the executable in place: only remove stale backup
			// and sidecar after positively verifying path is a valid Windows PE binary.
			if err := verifyValidLodyReplacement(path); err != nil {
				return "", fmt.Errorf("conflict: %s does not match installed launcher and is not a valid PE replacement (preserving backup %s): %w", path, spec.Real, err)
			}
			if err := os.Remove(spec.Real); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			return "removed stale launcher metadata (kept repaired binary)", os.Remove(sidecar)
		}
	}
	if os.SameFile(current, original) {
		if err := verifyValidLodyReplacement(path); err != nil {
			return "", fmt.Errorf("conflict: %s is anomalous while backup %s shares inode (preserving backup): %w", path, spec.Real, err)
		}
		// Renaming hard links to the same inode can leave both paths intact.
		if err := os.Remove(spec.Real); err != nil {
			return "", err
		}
	} else if err := platform.ReplaceFile(spec.Real, path); err != nil {
		return "", err
	}
	return "original restored", os.Remove(sidecar)
}
