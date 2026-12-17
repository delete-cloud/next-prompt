package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	assets "github.com/delete-cloud/next-prompt"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	herdrModManifestName = ".manifest.json"
	herdrInstallLockName = ".next-prompt-herdr.lock"
)

// Test hook invoked right before writeHerdrModFile replaces a Herdr mod asset.
var beforeHerdrFileWrite func(name, target string)

// HerdrDetected reports whether Herdr GUI (herdr-app) is detected on this machine.
// Swappable in tests for deterministic auto-install behavior.
var HerdrDetected = defaultHerdrDetected

// HerdrModStatus summarizes the on-disk state of the Herdr GUI mod directory.
type HerdrModStatus string

const (
	HerdrModInstalled    HerdrModStatus = "installed"
	HerdrModOutdated     HerdrModStatus = "outdated"
	HerdrModNotInstalled HerdrModStatus = "not_installed"
	HerdrModModified     HerdrModStatus = "modified"
	HerdrModIncomplete   HerdrModStatus = "incomplete"
	HerdrModUnmanaged    HerdrModStatus = "unmanaged"
)

// HerdrModInfo describes the inspected state and path of the Herdr GUI mod.
type HerdrModInfo struct {
	Status          HerdrModStatus
	Path            string
	ManifestVersion string
}

// HerdrAppHome returns cleaned HERDR_APP_HOME if set, else ~/.config/herdr-app.
func HerdrAppHome(a store.App) string {
	if custom := store.Trim(os.Getenv("HERDR_APP_HOME")); custom != "" {
		return filepath.Clean(custom)
	}
	return filepath.Join(a.Home, ".config", "herdr-app")
}

// HerdrModDir returns the target directory for the bundled Herdr GUI mod.
func HerdrModDir(a store.App) string {
	return filepath.Join(HerdrAppHome(a), "mods", "next-prompt")
}

func defaultHerdrDetected(a store.App) bool {
	if platform.Exists(HerdrAppHome(a)) {
		return true
	}
	if _, err := exec.LookPath("herdr-app"); err == nil {
		return true
	}
	if runtime.GOOS == "darwin" {
		if platform.Exists("/Applications/Herdr.app") || platform.Exists(filepath.Join(a.Home, "Applications", "Herdr.app")) {
			return true
		}
	}
	return false
}

func embeddedHerdrModFiles() ([]runtimeAsset, error) {
	var files []runtimeAsset
	err := fs.WalkDir(assets.HerdrModFS, "herdr-mod", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(assets.HerdrModFS, name)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(name, "herdr-mod/")
		files = append(files, runtimeAsset{name: rel, data: data, mode: 0644})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// verifyHerdrAncestors checks herdrHome, mods, next-prompt, and any directory components of
// relative under HerdrModDir(a), ensuring none is a symlink or non-directory. When create is true,
// missing directories are created. dirs (if non-nil) records only HerdrModDir(a) and subdirectories
// within it so uninstall pruning never deletes Herdr's own mods/ or config directory.
func verifyHerdrAncestors(a store.App, relative string, create bool, dirs map[string]struct{}) (bool, error) {
	herdrHome := HerdrAppHome(a)
	if create {
		if err := os.MkdirAll(filepath.Dir(herdrHome), 0755); err != nil {
			return false, err
		}
		if err := os.Mkdir(herdrHome, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return false, err
		}
	}
	info, err := os.Lstat(herdrHome)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("herdr mod directory %s is not a directory", herdrHome)
	}

	components := []string{"mods", "next-prompt"}
	if relDir := path.Dir(relative); relDir != "." && relDir != "" {
		components = append(components, strings.Split(relDir, "/")...)
	}
	dir := herdrHome
	for i, component := range components {
		dir = filepath.Join(dir, component)
		if create {
			if err := os.Mkdir(dir, 0755); err == nil {
				if dirs != nil && i >= 1 {
					dirs[dir] = struct{}{}
				}
				continue
			} else if !errors.Is(err, os.ErrExist) {
				return false, err
			}
		}
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false, fmt.Errorf("herdr mod directory %s is not a directory", dir)
		}
		if dirs != nil && i >= 1 {
			dirs[dir] = struct{}{}
		}
	}
	return true, nil
}

func readHerdrManifestWithState(a store.App) (bool, *runtimeManifest, runtimeAssetState, error) {
	exists, err := verifyHerdrAncestors(a, ".", false, nil)
	if err != nil || !exists {
		return false, nil, runtimeAssetState{}, err
	}
	manifestPath := filepath.Join(HerdrModDir(a), herdrModManifestName)
	manifestInfo, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil, runtimeAssetState{}, nil
	}
	if err != nil {
		return true, nil, runtimeAssetState{}, err
	}
	if !manifestInfo.Mode().IsRegular() {
		return true, nil, runtimeAssetState{}, fmt.Errorf("herdr mod manifest %s is not a regular file", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return true, nil, runtimeAssetState{}, err
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return true, nil, runtimeAssetState{}, fmt.Errorf("herdr mod manifest %s: %w", manifestPath, err)
	}
	if manifest.Files == nil {
		return true, nil, runtimeAssetState{}, fmt.Errorf("herdr mod manifest %s: missing files map", manifestPath)
	}
	state := runtimeAssetState{
		existed: true,
		sha256:  store.SHA256Hex(raw),
		info:    manifestInfo,
	}
	return true, &manifest, state, nil
}

func checkHerdrAssetWritable(a store.App, name string, data []byte, existing *runtimeManifest) (runtimeAssetState, error) {
	ancestorsExist, err := verifyHerdrAncestors(a, name, false, nil)
	if err != nil || !ancestorsExist {
		return runtimeAssetState{}, err
	}
	target := filepath.Join(HerdrModDir(a), filepath.FromSlash(name))
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return runtimeAssetState{}, nil
	}
	if err != nil {
		return runtimeAssetState{}, err
	}
	if !info.Mode().IsRegular() {
		return runtimeAssetState{}, fmt.Errorf("herdr mod file %s is not a regular file", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return runtimeAssetState{}, err
	}
	currentHash := store.SHA256Hex(current)
	state := runtimeAssetState{
		existed: true,
		sha256:  currentHash,
		info:    info,
	}
	if bytes.Equal(current, data) {
		return state, nil
	}
	if expectedHash, ok := manifestExpectedHashForFile(HerdrModDir(a), name, info, existing); ok && currentHash == expectedHash {
		return state, nil
	}
	return runtimeAssetState{}, fmt.Errorf("herdr mod file %s was modified locally or is unmanaged; move or remove it before reinstalling", target)
}

func verifyHerdrFileState(target string, expected runtimeAssetState) (os.FileInfo, []byte, error) {
	info, err := os.Lstat(target)
	if !expected.existed {
		if err == nil {
			return nil, nil, fmt.Errorf("herdr mod file %s appeared concurrently; move or remove it before reinstalling", target)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("herdr mod file %s disappeared concurrently; rerun install", target)
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("herdr mod file %s is not a regular file", target)
	}
	if expected.info != nil && !os.SameFile(expected.info, info) {
		return nil, nil, fmt.Errorf("herdr mod file %s changed concurrently; rerun install", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return nil, nil, err
	}
	if store.SHA256Hex(current) != expected.sha256 {
		return nil, nil, fmt.Errorf("herdr mod file %s changed concurrently; rerun install", target)
	}
	return info, current, nil
}

func writeHerdrModFile(a store.App, name string, data []byte, mode os.FileMode, expected runtimeAssetState) error {
	if _, err := verifyHerdrAncestors(a, name, true, nil); err != nil {
		return err
	}
	target := filepath.Join(HerdrModDir(a), filepath.FromSlash(name))
	info, current, err := verifyHerdrFileState(target, expected)
	if err != nil {
		return err
	}
	if expected.existed {
		sameMode := info.Mode() == mode
		if runtime.GOOS == "windows" {
			sameMode = info.Mode().Perm()&0200 == mode&0200
		}
		if sameMode && bytes.Equal(current, data) {
			return nil
		}
	}
	staged, err := platform.StagedFile(target, data, mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	if !expected.existed {
		if err := os.Link(staged, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("herdr mod file %s appeared concurrently; move or remove it before reinstalling", target)
			}
			return err
		}
		return nil
	}
	if _, err := verifyHerdrAncestors(a, name, false, nil); err != nil {
		return err
	}
	if _, _, err := verifyHerdrFileState(target, expected); err != nil {
		return err
	}
	return platform.ReplaceFile(staged, target)
}

// Test hook invoked right before acquiring herdrInstallLockName during Refresh.
var beforeHerdrRefreshLock func(modDir string)

func installHerdrMod(a store.App, explicit bool) (string, error) {
	msg, _, err := installOrRefreshHerdrMod(a, explicit, false)
	return msg, err
}

func refreshHerdrMod(a store.App) (string, bool, error) {
	_, preManifest, _, err := readHerdrManifestWithState(a)
	if err != nil {
		return "", false, err
	}
	if !isManagedManifest(preManifest) {
		return "", false, nil
	}
	if beforeHerdrRefreshLock != nil {
		beforeHerdrRefreshLock(HerdrModDir(a))
	}
	return installOrRefreshHerdrMod(a, true, true)
}

func installOrRefreshHerdrMod(a store.App, explicit, refreshOnly bool) (string, bool, error) {
	if !refreshOnly && !explicit && !HerdrDetected(a) {
		return "skipped: herdr-app not detected", false, nil
	}
	lock, err := a.AcquireLock(herdrInstallLockName)
	if err != nil {
		return "", false, err
	}
	defer lock.Close()

	modDir := HerdrModDir(a)
	dirExists, existing, manifestState, err := readHerdrManifestWithState(a)
	if err != nil {
		return "", false, err
	}
	if refreshOnly && !isManagedManifest(existing) {
		return "", false, nil
	}
	if dirExists && !isManagedManifest(existing) {
		return "", false, fmt.Errorf("herdr mod directory %s already exists without an installer manifest; move or remove it before installing", modDir)
	}
	planned, err := embeddedHerdrModFiles()
	if err != nil {
		return "", false, err
	}
	for i := range planned {
		state, err := checkHerdrAssetWritable(a, planned[i].name, planned[i].data, existing)
		if err != nil {
			return "", false, err
		}
		planned[i].state = state
	}
	manifest := runtimeManifest{
		Version: BuildVersion,
		Files:   make(map[string]string, len(planned)),
	}
	plannedNames := make(map[string]struct{}, len(planned))
	for _, asset := range planned {
		if beforeHerdrFileWrite != nil {
			beforeHerdrFileWrite(asset.name, filepath.Join(modDir, filepath.FromSlash(asset.name)))
		}
		if err := writeHerdrModFile(a, asset.name, asset.data, asset.mode, asset.state); err != nil {
			return "", false, err
		}
		manifest.Files[asset.name] = store.SHA256Hex(asset.data)
		plannedNames[path.Clean(asset.name)] = struct{}{}
	}
	keptObsolete, pruneErr := pruneObsoleteHerdrFiles(a, modDir, existing, plannedNames)
	for name, hash := range keptObsolete {
		manifest.Files[name] = hash
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", false, errors.Join(err, pruneErr)
	}
	if beforeHerdrFileWrite != nil {
		beforeHerdrFileWrite(herdrModManifestName, filepath.Join(modDir, herdrModManifestName))
	}
	writeErr := writeHerdrModFile(a, herdrModManifestName, append(encoded, '\n'), 0600, manifestState)
	if err := errors.Join(writeErr, pruneErr); err != nil {
		return "", false, err
	}
	return "installed in: " + modDir + " (enable once in Herdr via Palette: 'Next Prompt: Toggle floating card' or 'herdr-app do mod.open --name next-prompt')", true, nil
}

func pruneObsoleteHerdrFiles(a store.App, modDir string, existing *runtimeManifest, planned map[string]struct{}) (map[string]string, error) {
	if !isManagedManifest(existing) {
		return nil, nil
	}
	anchor := HerdrAppHome(a)
	plannedByLower := indexPlannedByLower(planned)
	kept := make(map[string]string)
	dirs := map[string]struct{}{}
	var errs []error
	for name, expectedHash := range existing.Files {
		clean := path.Clean(name)
		if _, keep := planned[clean]; keep {
			continue
		}
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			kept[name] = expectedHash
			errs = append(errs, fmt.Errorf("herdr manifest contains invalid obsolete path %q", name))
			continue
		}
		if aliasesPlannedFile(modDir, clean, plannedByLower) {
			continue
		}
		removed, preserved, err := platform.RemoveVerifiedRegularFile(anchor, "mods/next-prompt/"+clean, func(data []byte) bool {
			return store.SHA256Hex(data) == expectedHash
		})
		if err != nil {
			kept[clean] = expectedHash
			errs = append(errs, fmt.Errorf("prune obsolete herdr asset %s: %w", clean, err))
			continue
		}
		if preserved {
			kept[clean] = expectedHash
			fmt.Printf("herdr   note: kept locally modified obsolete file %s\n", filepath.Join(modDir, filepath.FromSlash(clean)))
			continue
		}
		if removed {
			for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
				dirs[dir] = struct{}{}
			}
		}
	}
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	slices.SortFunc(dirList, func(x, y string) int {
		if len(x) != len(y) {
			return len(y) - len(x)
		}
		return strings.Compare(y, x)
	})
	for _, d := range dirList {
		if err := platform.RemoveEmptyDirWithin(anchor, "mods/next-prompt/"+d); err != nil {
			errs = append(errs, fmt.Errorf("prune empty herdr directory %s: %w", d, err))
		}
	}
	return kept, errors.Join(errs...)
}

// herdrGeneratedFiles are editor-support files Herdr itself writes inside a mod directory.
var herdrGeneratedFiles = []string{"gpui-kit.d.ts", "jsconfig.json"}

func uninstallHerdrMod(a store.App) (string, error) {
	exists, err := verifyHerdrAncestors(a, ".", false, nil)
	if err != nil {
		return "", err
	}
	if !exists {
		return "nothing to remove", nil
	}
	lock, err := a.AcquireLock(herdrInstallLockName)
	if err != nil {
		return "", err
	}
	defer lock.Close()

	modDir := HerdrModDir(a)
	dirExists, manifest, _, err := readHerdrManifestWithState(a)
	if err != nil {
		return "", err
	}
	if !dirExists {
		return "nothing to remove", nil
	}
	if manifest == nil {
		return "skipped: " + modDir + " has no installer manifest (unmanaged)", nil
	}

	dirs := map[string]struct{}{modDir: {}}
	removed := false
	preserved := false
	for name, expectedHash := range manifest.Files {
		clean := path.Clean(name)
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			continue
		}
		ancestorsExist, aerr := verifyHerdrAncestors(a, clean, false, dirs)
		if aerr != nil {
			return "", aerr
		}
		if !ancestorsExist {
			continue
		}
		target := filepath.Join(modDir, filepath.FromSlash(clean))
		st, lerr := os.Lstat(target)
		if errors.Is(lerr, os.ErrNotExist) {
			continue
		}
		if lerr != nil {
			return "", lerr
		}
		if !st.Mode().IsRegular() {
			preserved = true
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return "", rerr
		}
		if store.SHA256Hex(current) != expectedHash {
			preserved = true
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		removed = true
	}

	// Remove Herdr-generated editor files only as regular files inside our manifest-owned mod dir.
	if _, err := verifyHerdrAncestors(a, ".", false, nil); err != nil {
		return "", err
	}
	for _, gen := range herdrGeneratedFiles {
		target := filepath.Join(modDir, gen)
		st, lerr := os.Lstat(target)
		if errors.Is(lerr, os.ErrNotExist) {
			continue
		}
		if lerr != nil {
			return "", lerr
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		removed = true
	}

	manifestPath := filepath.Join(modDir, herdrModManifestName)
	if err := os.Remove(manifestPath); err == nil {
		removed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	slices.SortFunc(dirList, func(x, y string) int {
		if len(x) != len(y) {
			return len(y) - len(x)
		}
		return strings.Compare(y, x)
	})
	dirRemoved := false
	for _, d := range dirList {
		if err := os.Remove(d); err == nil {
			removed = true
			if d == modDir {
				dirRemoved = true
			}
		}
	}

	switch {
	case dirRemoved:
		return "removed: " + modDir, nil
	case removed:
		return "removed managed files in: " + modDir + " (preserved local files)", nil
	case preserved:
		return "nothing to remove (preserved local files in " + modDir + ")", nil
	default:
		return "nothing to remove", nil
	}
}

// InspectHerdrMod inspects HerdrModDir(a) strictly read-only for status and doctor.
func InspectHerdrMod(a store.App) (HerdrModInfo, error) {
	modDir := HerdrModDir(a)
	dirExists, manifest, _, err := readHerdrManifestWithState(a)
	if err != nil {
		return HerdrModInfo{Path: modDir}, err
	}
	if !dirExists {
		return HerdrModInfo{Status: HerdrModNotInstalled, Path: modDir}, nil
	}
	if manifest == nil || len(manifest.Files) == 0 {
		return HerdrModInfo{Status: HerdrModUnmanaged, Path: modDir}, nil
	}
	planned, err := embeddedHerdrModFiles()
	if err != nil {
		return HerdrModInfo{Path: modDir}, err
	}

	plannedHash := make(map[string]string, len(planned))
	for _, asset := range planned {
		plannedHash[asset.name] = store.SHA256Hex(asset.data)
	}

	modified := false
	incomplete := false
	outdated := false
	for name, expectedHash := range manifest.Files {
		clean := path.Clean(name)
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			return HerdrModInfo{Path: modDir}, fmt.Errorf("herdr mod manifest %s: invalid file path %q", filepath.Join(modDir, herdrModManifestName), name)
		}
		ancestorsExist, aerr := verifyHerdrAncestors(a, clean, false, nil)
		if aerr != nil {
			return HerdrModInfo{Path: modDir}, aerr
		}
		embeddedHash, inPlan := plannedHash[clean]
		if !ancestorsExist {
			if inPlan {
				incomplete = true
			} else {
				outdated = true
			}
			continue
		}
		target := filepath.Join(modDir, filepath.FromSlash(clean))
		st, lerr := os.Lstat(target)
		if errors.Is(lerr, os.ErrNotExist) {
			if inPlan {
				incomplete = true
			} else {
				outdated = true
			}
			continue
		}
		if lerr != nil {
			return HerdrModInfo{Path: modDir}, lerr
		}
		if !st.Mode().IsRegular() {
			modified = true
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return HerdrModInfo{Path: modDir}, rerr
		}
		diskHash := store.SHA256Hex(current)
		if !inPlan {
			if diskHash == expectedHash {
				outdated = true
			} else {
				modified = true
			}
			continue
		}
		if diskHash == embeddedHash {
			continue
		}
		if diskHash != expectedHash {
			modified = true
		} else {
			outdated = true
		}
	}
	for _, asset := range planned {
		if _, ok := manifest.Files[asset.name]; ok {
			continue
		}
		ancestorsExist, aerr := verifyHerdrAncestors(a, asset.name, false, nil)
		if aerr != nil {
			return HerdrModInfo{Path: modDir}, aerr
		}
		if !ancestorsExist {
			outdated = true
			continue
		}
		target := filepath.Join(modDir, filepath.FromSlash(asset.name))
		st, lerr := os.Lstat(target)
		if errors.Is(lerr, os.ErrNotExist) {
			outdated = true
			continue
		}
		if lerr != nil {
			return HerdrModInfo{Path: modDir}, lerr
		}
		if !st.Mode().IsRegular() {
			modified = true
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return HerdrModInfo{Path: modDir}, rerr
		}
		diskHash := store.SHA256Hex(current)
		if diskHash == plannedHash[asset.name] {
			outdated = true
		} else if expectedHash, ok := manifestExpectedHashForFile(modDir, asset.name, st, manifest); ok && diskHash == expectedHash {
			outdated = true
		} else {
			modified = true
		}
	}
	res := HerdrModInfo{Path: modDir, ManifestVersion: manifest.Version}
	switch {
	case modified:
		res.Status = HerdrModModified
	case incomplete:
		res.Status = HerdrModIncomplete
	case outdated:
		res.Status = HerdrModOutdated
	default:
		res.Status = HerdrModInstalled
	}
	return res, nil
}
