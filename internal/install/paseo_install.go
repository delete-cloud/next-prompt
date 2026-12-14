package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func PaseoConfigPath(a store.App) string {
	home := store.StringOr(os.Getenv("PASEO_HOME"), filepath.Join(a.Home, ".paseo"))
	return filepath.Join(home, "config.json")
}

func PaseoManagedPluginPath(a store.App) string {
	return a.Path(filepath.Join("runtime", "paseo-plugin"))
}

func IsOwnedPaseoEntry(a store.App, entry store.Record) bool {
	if entry == nil || store.Str(entry["source"]) != "directory" {
		return false
	}
	dir := store.Str(entry["path"])
	if dir == "" {
		return false
	}
	for _, owned := range []string{
		PaseoManagedPluginPath(a),
		a.Path("paseo-plugin"),
		filepath.Join(a.Home, ".local", "share", "next-prompt", "paseo-plugin"),
	} {
		if platform.SameResolvedPath(dir, owned) {
			return true
		}
	}
	return false
}

func paseoReferencesManagedRuntime(a store.App) (bool, error) {
	path := PaseoConfigPath(a)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, plugins, err := DecodePaseoConfig(path, data)
	if err != nil {
		return false, err
	}
	managed := PaseoManagedPluginPath(a)
	for _, raw := range plugins {
		entry := store.Object(raw)
		if entry == nil || store.Str(entry["source"]) != "directory" {
			continue
		}
		if dir := store.Str(entry["path"]); dir != "" && platform.SameResolvedPath(dir, managed) {
			return true, nil
		}
	}
	return false, nil
}

func DecodePaseoConfig(path string, data []byte) (cfg, plugins store.Record, err error) {
	cfg, err = decodeInstallConfig(path, data)
	if err != nil {
		return nil, nil, err
	}
	if value, found := cfg["plugins"]; found {
		plugins = store.Object(value)
		if plugins == nil {
			return nil, nil, fmt.Errorf("%s: plugins must be a JSON object", path)
		}
	}
	return cfg, plugins, nil
}

func editPaseoConfig(a store.App, backup string, remove bool) (string, error) {
	path := PaseoConfigPath(a)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "skipped: " + path + " not found", nil
	} else if err != nil {
		return "", err
	}
	lock, err := lockInstallConfig(a, path)
	if err != nil {
		return "", err
	}
	defer lock.Close()

	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s: settings must be a regular file", path)
	}
	before, err := os.ReadFile(real)
	if err != nil {
		return "", err
	}
	cfg, plugins, err := DecodePaseoConfig(path, before)
	if err != nil {
		return "", err
	}
	original, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", err
	}

	message := "configured in: " + path + " (restart Paseo to activate)"
	if remove {
		entry := store.Object(plugins["next-prompt"])
		if !IsOwnedPaseoEntry(a, entry) {
			return "nothing to remove from: " + path, nil
		}
		delete(plugins, "next-prompt")
		message = "removed from: " + path
	} else {
		if plugins == nil {
			plugins = store.Record{}
			cfg["plugins"] = plugins
		}
		enabled := true
		if raw, exists := plugins["next-prompt"]; exists {
			existing := store.Object(raw)
			if !IsOwnedPaseoEntry(a, existing) {
				return "", fmt.Errorf("refusing to overwrite non-managed plugins.next-prompt entry in %s", path)
			}
			if b, ok := existing["enabled"].(bool); ok {
				enabled = b
			}
		}
		plugins["next-prompt"] = store.Record{
			"source":  "directory",
			"path":    PaseoManagedPluginPath(a),
			"enabled": enabled,
		}
		pluginsEnabled, _ := cfg["pluginsEnabled"].(bool)
		if !pluginsEnabled {
			message = "configured in: " + path + " (pluginsEnabled is false; enable plugins and restart Paseo to activate)"
		} else if !enabled {
			message = "configured in: " + path + " (plugin is disabled; enable it and restart Paseo to activate)"
		}
	}
	after, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(original, after) {
		if err := replaceInstallConfig(path, real, backup, before, after, info.Mode().Perm(), false); err != nil {
			return "", err
		}
	}
	return message, nil
}
