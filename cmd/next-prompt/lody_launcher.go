package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const lodyLauncherSuffix = ".next-prompt-launcher.json"

type lodyLauncherSpec struct {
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
	return sha256Hex(data), nil
}

func nativeEntryMatchesShim(path string, spec lodyLauncherSpec) (bool, error) {
	if spec.ShimSHA256 == "" && spec.PendingShimSHA256 == "" {
		return true, nil
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return false, err
	}
	return (spec.ShimSHA256 != "" && sum == spec.ShimSHA256) ||
		(spec.PendingShimSHA256 != "" && sum == spec.PendingShimSHA256), nil
}

func nativeLodyPath(path string) bool { return strings.EqualFold(filepath.Ext(path), ".exe") }

func readLodyLauncherSpec(path string) (*lodyLauncherSpec, error) {
	sidecar := path + lodyLauncherSuffix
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
	var spec lodyLauncherSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("%s: %w", sidecar, err)
	}
	relative, err := filepath.Rel(originalACPPath(path), spec.Real)
	if !strings.HasPrefix(spec.Mark, lodyLauncherMark) || strings.TrimSpace(spec.Source) == "" ||
		!filepath.IsAbs(spec.Real) || err != nil || relative != "." {
		return nil, fmt.Errorf("%s: invalid Lody launcher metadata", sidecar)
	}
	return &spec, nil
}

func (spec lodyLauncherSpec) arguments(args []string) []string {
	shimArgs := []string{"--source", spec.Source}
	if spec.Always {
		shimArgs = append(shimArgs, "--always")
	}
	return append(append(shimArgs, "--real", spec.Real, "--"), args...)
}

func dispatchLodyLauncher(spec lodyLauncherSpec, args []string) int {
	if env("SHIM") != "" || env("DISABLE") != "" {
		return execPassthrough(append([]string{spec.Real}, args...))
	}
	return runACPCommand("acp-shim", spec.arguments(args))
}

func wrapNativeLody(exe string, entry lodyEntry) (string, error) {
	path, err := filepath.Abs(entry.path)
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
	if !nativeLodyPath(exe) || !binary.Mode().IsRegular() {
		return "", fmt.Errorf("native Lody launcher requires a next-prompt .exe file: %s", exe)
	}
	if os.SameFile(source, binary) {
		return "", fmt.Errorf("cannot wrap next-prompt itself: %s", path)
	}
	payload, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	original := originalACPPath(path)
	spec := lodyLauncherSpec{
		Mark:       lodyLauncherMark,
		Source:     entry.source,
		Real:       original,
		Always:     entry.always,
		ShimSHA256: sha256Hex(payload),
	}
	current, err := readLodyLauncherSpec(path)
	if err != nil {
		return "", err
	}
	sidecar := path + lodyLauncherSuffix
	if current != nil {
		matches, err := nativeEntryMatchesShim(path, *current)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			// Lody repaired or replaced the executable in place: discard stale shim metadata and backup,
			// then wrap the new binary cleanly as the fresh original.
			if backup, berr := regularEntry(original); berr == nil && !os.SameFile(source, backup) {
				if err := os.Remove(original); err != nil && !errors.Is(err, os.ErrNotExist) {
					return "", err
				}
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
	} else if lodyMarker(path, lodyLauncherMark) {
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
			prepared.ShimSHA256 = sha256Hex(old)
			prepared.PendingShimSHA256 = spec.ShimSHA256
			prepData, err := json.Marshal(prepared)
			if err != nil {
				return "", err
			}
			if err := atomicFile(sidecar, append(prepData, '\n'), 0600); err != nil {
				return "", err
			}
			if err := atomicFile(path, payload, 0755); err != nil {
				return "", err
			}
			change = "launcher updated"
			if afterNativeLauncherBinaryWrite != nil {
				if err := afterNativeLauncherBinaryWrite(); err != nil {
					return change, err
				}
			}
			if err := atomicFile(sidecar, metadata, 0600); err != nil {
				return change, err
			}
			return change, nil
		}
		if *current != spec {
			if err := atomicFile(sidecar, metadata, 0600); err != nil {
				return change, err
			}
			change = "launcher updated"
		}
		return change, nil
	}

	staged, err := stagedFile(path, payload, 0755)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged)
	stagedSpec, err := stagedFile(sidecar, metadata, 0600)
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
		err = replaceFile(staged, path)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(sidecar), removeNewBackup())
	}
	return "launcher installed", nil
}

func restoreNativeLody(path string, spec lodyLauncherSpec) (string, error) {
	sidecar := path + lodyLauncherSuffix
	current, err := regularEntry(path)
	if err != nil {
		return "", err
	}
	original, origErr := regularEntry(spec.Real)
	if errors.Is(origErr, os.ErrNotExist) {
		// Interrupted restore after renaming original back but before deleting sidecar:
		// if path is no longer our shim, finish cleanup cleanly so uninstall is idempotent.
		matches, err := nativeEntryMatchesShim(path, spec)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			return "original restored", os.Remove(sidecar)
		}
		return "", fmt.Errorf("launcher original: %w", origErr)
	}
	if origErr != nil {
		return "", fmt.Errorf("launcher original: %w", origErr)
	}
	if !os.SameFile(current, original) {
		matches, err := nativeEntryMatchesShim(path, spec)
		if err != nil {
			return "", fmt.Errorf("verify launcher %s: %w", path, err)
		}
		if !matches {
			// Lody repaired or replaced the executable in place: preserve the repaired binary
			// and clean up only our stale backup and sidecar metadata.
			if err := os.Remove(spec.Real); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			return "removed stale launcher metadata (kept repaired binary)", os.Remove(sidecar)
		}
	}
	if os.SameFile(current, original) {
		// Renaming hard links to the same inode can leave both paths intact.
		if err := os.Remove(spec.Real); err != nil {
			return "", err
		}
	} else if err := replaceFile(spec.Real, path); err != nil {
		return "", err
	}
	return "original restored", os.Remove(sidecar)
}
