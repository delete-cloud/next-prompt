package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	managedDirManifestName = ".manifest.json"
	verbUpToDate           = "up to date"
)

// managedDir is a directory of bundled files inside another app's plugin folder (a Herdr mod, an
// Alma plugin). Its SHA-256 manifest lets install, refresh and uninstall touch only files this
// installer wrote and the user has not edited.
type managedDir struct {
	name     string                 // install target, as in --only
	label    string                 // what messages call it
	lockName string                 // under the data directory
	root     func(store.App) string // the app's own directory; never followed through a symlink
	rel      string                 // slash-separated path of the managed directory under root
	files    func() ([]runtimeAsset, error)

	generated    []string               // files the app itself writes there; uninstall removes them
	beforeRemove func(store.App) string // runs before uninstall deletes files; returns a note for its result
}

func (d managedDir) dir(a store.App) string {
	return filepath.Join(d.root(a), filepath.FromSlash(d.rel))
}

// ModStatus summarizes the on-disk state of a managed plugin directory.
type ModStatus string

const (
	ModInstalled    ModStatus = "installed"
	ModOutdated     ModStatus = "outdated"
	ModNotInstalled ModStatus = "not_installed"
	ModModified     ModStatus = "modified"
	ModIncomplete   ModStatus = "incomplete"
	ModUnmanaged    ModStatus = "unmanaged"
)

// ModInfo describes the inspected state and path of a managed plugin directory.
type ModInfo struct {
	Status          ModStatus
	Path            string
	ManifestVersion string
}

// Test hook invoked right before writeFile replaces a managed file.
var beforeManagedFileWrite func(name, target string)

// Test hook invoked right before a refresh acquires the directory's install lock.
var beforeManagedRefreshLock func(dir string)

// embeddedDirFiles lists the files of files under dir, named relative to it.
func embeddedDirFiles(files fs.FS, dir string) ([]runtimeAsset, error) {
	var out []runtimeAsset
	err := fs.WalkDir(files, dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		out = append(out, runtimeAsset{name: strings.TrimPrefix(name, dir+"/"), data: data, mode: 0644})
		return nil
	})
	return out, err
}

// verifyAncestors checks root, each component of rel, and any directory components of
// relative under dir(a), ensuring none is a symlink or non-directory. When create is true,
// missing directories are created. dirs (if non-nil) records only dir(a) and subdirectories
// within it so uninstall pruning never deletes the host app's own directories.
func (d managedDir) verifyAncestors(a store.App, relative string, create bool, dirs map[string]struct{}) (bool, error) {
	root := d.root(a)
	if create {
		if err := os.MkdirAll(filepath.Dir(root), 0755); err != nil {
			return false, err
		}
		if err := os.Mkdir(root, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return false, err
		}
	}
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf(d.label+" directory %s is not a directory", root)
	}

	components := strings.Split(d.rel, "/")
	own := len(components) - 1
	if relDir := path.Dir(relative); relDir != "." && relDir != "" {
		components = append(components, strings.Split(relDir, "/")...)
	}
	dir := root
	for i, component := range components {
		dir = filepath.Join(dir, component)
		if create {
			if err := os.Mkdir(dir, 0755); err == nil {
				if dirs != nil && i >= own {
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
			return false, fmt.Errorf(d.label+" directory %s is not a directory", dir)
		}
		if dirs != nil && i >= own {
			dirs[dir] = struct{}{}
		}
	}
	return true, nil
}

func (d managedDir) readManifest(a store.App) (bool, *runtimeManifest, runtimeAssetState, error) {
	exists, err := d.verifyAncestors(a, ".", false, nil)
	if err != nil || !exists {
		return false, nil, runtimeAssetState{}, err
	}
	manifestPath := filepath.Join(d.dir(a), managedDirManifestName)
	manifestInfo, err := os.Lstat(manifestPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil, runtimeAssetState{}, nil
	}
	if err != nil {
		return true, nil, runtimeAssetState{}, err
	}
	if !manifestInfo.Mode().IsRegular() {
		return true, nil, runtimeAssetState{}, fmt.Errorf(d.label+" manifest %s is not a regular file", manifestPath)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return true, nil, runtimeAssetState{}, err
	}
	var manifest runtimeManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return true, nil, runtimeAssetState{}, fmt.Errorf(d.label+" manifest %s: %w", manifestPath, err)
	}
	if manifest.Files == nil {
		return true, nil, runtimeAssetState{}, fmt.Errorf(d.label+" manifest %s: missing files map", manifestPath)
	}
	state := runtimeAssetState{
		existed: true,
		sha256:  store.SHA256Hex(raw),
		info:    manifestInfo,
	}
	return true, &manifest, state, nil
}

func (d managedDir) checkWritable(a store.App, name string, data []byte, existing *runtimeManifest) (runtimeAssetState, error) {
	ancestorsExist, err := d.verifyAncestors(a, name, false, nil)
	if err != nil || !ancestorsExist {
		return runtimeAssetState{}, err
	}
	target := filepath.Join(d.dir(a), filepath.FromSlash(name))
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return runtimeAssetState{}, nil
	}
	if err != nil {
		return runtimeAssetState{}, err
	}
	if !info.Mode().IsRegular() {
		return runtimeAssetState{}, fmt.Errorf(d.label+" file %s is not a regular file", target)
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
	if expectedHash, ok := manifestExpectedHashForFile(d.dir(a), name, info, existing); ok && currentHash == expectedHash {
		return state, nil
	}
	return runtimeAssetState{}, fmt.Errorf(d.label+" file %s was modified locally or is unmanaged; move or remove it before reinstalling", target)
}

func (d managedDir) verifyFileState(target string, expected runtimeAssetState) (os.FileInfo, []byte, error) {
	info, err := os.Lstat(target)
	if !expected.existed {
		if err == nil {
			return nil, nil, fmt.Errorf(d.label+" file %s appeared concurrently; move or remove it before reinstalling", target)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf(d.label+" file %s disappeared concurrently; rerun install", target)
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf(d.label+" file %s is not a regular file", target)
	}
	if expected.info != nil && !os.SameFile(expected.info, info) {
		return nil, nil, fmt.Errorf(d.label+" file %s changed concurrently; rerun install", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return nil, nil, err
	}
	if store.SHA256Hex(current) != expected.sha256 {
		return nil, nil, fmt.Errorf(d.label+" file %s changed concurrently; rerun install", target)
	}
	return info, current, nil
}

func (d managedDir) writeFile(a store.App, name string, data []byte, mode os.FileMode, expected runtimeAssetState) (bool, error) {
	if _, err := d.verifyAncestors(a, name, true, nil); err != nil {
		return false, err
	}
	target := filepath.Join(d.dir(a), filepath.FromSlash(name))
	info, current, err := d.verifyFileState(target, expected)
	if err != nil {
		return false, err
	}
	if expected.existed {
		sameMode := info.Mode() == mode
		if runtime.GOOS == "windows" {
			sameMode = info.Mode().Perm()&0200 == mode&0200
		}
		if sameMode && bytes.Equal(current, data) {
			return false, nil
		}
	}
	staged, err := platform.StagedFile(target, data, mode)
	if err != nil {
		return false, err
	}
	defer os.Remove(staged)
	if !expected.existed {
		if err := os.Link(staged, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				return false, fmt.Errorf(d.label+" file %s appeared concurrently; move or remove it before reinstalling", target)
			}
			return false, err
		}
		return true, nil
	}
	if _, err := d.verifyAncestors(a, name, false, nil); err != nil {
		return false, err
	}
	if _, _, err := d.verifyFileState(target, expected); err != nil {
		return false, err
	}
	if err := platform.ReplaceFile(staged, target); err != nil {
		return false, err
	}
	return true, nil
}

// install writes the bundled files, or with refreshOnly updates a copy this installer already
// manages. It returns the verb for the result line and false when there was nothing to refresh.
func (d managedDir) install(a store.App, refreshOnly bool) (string, bool, error) {
	if refreshOnly {
		_, existing, _, err := d.readManifest(a)
		if err != nil {
			return "", false, err
		}
		if !isManagedManifest(existing) {
			return "", false, nil
		}
		if beforeManagedRefreshLock != nil {
			beforeManagedRefreshLock(d.dir(a))
		}
	}
	lock, err := a.AcquireLock(d.lockName)
	if err != nil {
		return "", false, err
	}
	defer lock.Close()

	modDir := d.dir(a)
	dirExists, existing, manifestState, err := d.readManifest(a)
	if err != nil {
		return "", false, err
	}
	if refreshOnly && !isManagedManifest(existing) {
		return "", false, nil
	}
	if dirExists && !isManagedManifest(existing) {
		return "", false, fmt.Errorf(d.label+" directory %s already exists without an installer manifest; move or remove it before installing", modDir)
	}
	planned, err := d.files()
	if err != nil {
		return "", false, err
	}
	for i := range planned {
		state, err := d.checkWritable(a, planned[i].name, planned[i].data, existing)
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
	changed := false
	for _, asset := range planned {
		if beforeManagedFileWrite != nil {
			beforeManagedFileWrite(asset.name, filepath.Join(modDir, filepath.FromSlash(asset.name)))
		}
		wrote, err := d.writeFile(a, asset.name, asset.data, asset.mode, asset.state)
		if err != nil {
			return "", false, err
		}
		if wrote {
			changed = true
		}
		manifest.Files[asset.name] = store.SHA256Hex(asset.data)
		plannedNames[path.Clean(asset.name)] = struct{}{}
	}
	keptObsolete, pruned, pruneErr := d.pruneObsolete(a, modDir, existing, plannedNames)
	if pruned {
		changed = true
	}
	for name, hash := range keptObsolete {
		manifest.Files[name] = hash
	}
	if existing == nil || !maps.Equal(existing.Files, manifest.Files) {
		changed = true
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", false, errors.Join(err, pruneErr)
	}
	if beforeManagedFileWrite != nil {
		beforeManagedFileWrite(managedDirManifestName, filepath.Join(modDir, managedDirManifestName))
	}
	_, writeErr := d.writeFile(a, managedDirManifestName, append(encoded, '\n'), 0600, manifestState)
	if err := errors.Join(writeErr, pruneErr); err != nil {
		return "", false, err
	}
	switch {
	case !changed:
		return verbUpToDate, true, nil
	case refreshOnly:
		return "refreshed", true, nil
	default:
		return "installed in", true, nil
	}
}

func (d managedDir) pruneObsolete(a store.App, modDir string, existing *runtimeManifest, planned map[string]struct{}) (map[string]string, bool, error) {
	if !isManagedManifest(existing) {
		return nil, false, nil
	}
	anchor := d.root(a)
	plannedByLower := indexPlannedByLower(planned)
	kept := make(map[string]string)
	dirs := map[string]struct{}{}
	pruned := false
	var errs []error
	for name, expectedHash := range existing.Files {
		clean := path.Clean(name)
		if _, keep := planned[clean]; keep {
			continue
		}
		if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) ||
			runtime.GOOS == "windows" && strings.ContainsRune(clean, '\\') {
			kept[name] = expectedHash
			errs = append(errs, fmt.Errorf("%s manifest contains invalid obsolete path %q", d.name, name))
			continue
		}
		if aliasesPlannedFile(modDir, clean, plannedByLower) {
			continue
		}
		removed, preserved, err := platform.RemoveVerifiedRegularFile(anchor, d.rel+"/"+clean, func(data []byte) bool {
			return store.SHA256Hex(data) == expectedHash
		})
		if err != nil {
			kept[clean] = expectedHash
			errs = append(errs, fmt.Errorf("prune obsolete %s asset %s: %w", d.name, clean, err))
			continue
		}
		if preserved {
			kept[clean] = expectedHash
			fmt.Printf("%-7s note: kept locally modified obsolete file %s\n", d.name, filepath.Join(modDir, filepath.FromSlash(clean)))
			continue
		}
		if removed {
			pruned = true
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
	for _, sub := range dirList {
		if err := platform.RemoveEmptyDirWithin(anchor, d.rel+"/"+sub); err != nil {
			errs = append(errs, fmt.Errorf("prune empty %s directory %s: %w", d.name, sub, err))
		}
	}
	return kept, pruned, errors.Join(errs...)
}

func (d managedDir) uninstall(a store.App) (string, error) {
	exists, err := d.verifyAncestors(a, ".", false, nil)
	if err != nil {
		return "", err
	}
	if !exists {
		return "nothing to remove", nil
	}
	lock, err := a.AcquireLock(d.lockName)
	if err != nil {
		return "", err
	}
	defer lock.Close()

	modDir := d.dir(a)
	dirExists, manifest, _, err := d.readManifest(a)
	if err != nil {
		return "", err
	}
	if !dirExists {
		return "nothing to remove", nil
	}
	if manifest == nil {
		return "skipped: " + modDir + " has no installer manifest (unmanaged)", nil
	}

	closedNote := ""
	if d.beforeRemove != nil {
		closedNote = d.beforeRemove(a)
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
		ancestorsExist, aerr := d.verifyAncestors(a, clean, false, dirs)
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

	// Remove host-generated files only as regular files inside our manifest-owned directory.
	if _, err := d.verifyAncestors(a, ".", false, nil); err != nil {
		return "", err
	}
	for _, gen := range d.generated {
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

	manifestPath := filepath.Join(modDir, managedDirManifestName)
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
		return "removed: " + modDir + closedNote, nil
	case removed:
		return "removed managed files in: " + modDir + " (preserved local files)" + closedNote, nil
	case preserved:
		return "nothing to remove (preserved local files in " + modDir + ")" + closedNote, nil
	default:
		return "nothing to remove" + closedNote, nil
	}
}

// inspect reads dir(a) strictly read-only for status and doctor.
func (d managedDir) inspect(a store.App) (ModInfo, error) {
	modDir := d.dir(a)
	dirExists, manifest, _, err := d.readManifest(a)
	if err != nil {
		return ModInfo{Path: modDir}, err
	}
	if !dirExists {
		return ModInfo{Status: ModNotInstalled, Path: modDir}, nil
	}
	if manifest == nil || len(manifest.Files) == 0 {
		return ModInfo{Status: ModUnmanaged, Path: modDir}, nil
	}
	planned, err := d.files()
	if err != nil {
		return ModInfo{Path: modDir}, err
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
			return ModInfo{Path: modDir}, fmt.Errorf(d.label+" manifest %s: invalid file path %q", filepath.Join(modDir, managedDirManifestName), name)
		}
		ancestorsExist, aerr := d.verifyAncestors(a, clean, false, nil)
		if aerr != nil {
			return ModInfo{Path: modDir}, aerr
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
			return ModInfo{Path: modDir}, lerr
		}
		if !st.Mode().IsRegular() {
			modified = true
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return ModInfo{Path: modDir}, rerr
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
		ancestorsExist, aerr := d.verifyAncestors(a, asset.name, false, nil)
		if aerr != nil {
			return ModInfo{Path: modDir}, aerr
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
			return ModInfo{Path: modDir}, lerr
		}
		if !st.Mode().IsRegular() {
			modified = true
			continue
		}
		current, rerr := os.ReadFile(target)
		if rerr != nil {
			return ModInfo{Path: modDir}, rerr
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
	res := ModInfo{Path: modDir, ManifestVersion: manifest.Version}
	switch {
	case modified:
		res.Status = ModModified
	case incomplete:
		res.Status = ModIncomplete
	case outdated:
		res.Status = ModOutdated
	default:
		res.Status = ModInstalled
	}
	return res, nil
}
