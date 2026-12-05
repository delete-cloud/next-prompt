package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (a app) paseoConfigPath() string {
	home := stringOr(os.Getenv("PASEO_HOME"), filepath.Join(a.home, ".paseo"))
	return filepath.Join(home, "config.json")
}

func (a app) paseoManagedPluginPath() string {
	return a.path(filepath.Join("runtime", "paseo-plugin"))
}

func (a app) isOwnedPaseoEntry(entry record) bool {
	if entry == nil || str(entry["source"]) != "directory" {
		return false
	}
	dir := str(entry["path"])
	if dir == "" {
		return false
	}
	cleaned := filepath.Clean(dir)
	for _, owned := range []string{
		a.paseoManagedPluginPath(),
		a.path("paseo-plugin"),
		filepath.Join(a.home, ".local", "share", "next-prompt", "paseo-plugin"),
	} {
		if cleaned == filepath.Clean(owned) {
			return true
		}
	}
	return false
}

func sameResolvedPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && ra == rb
}

func (a app) paseoReferencesManagedRuntime() (bool, error) {
	path := a.paseoConfigPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, plugins, err := decodePaseoConfig(path, data)
	if err != nil {
		return false, err
	}
	managed := a.paseoManagedPluginPath()
	for _, raw := range plugins {
		entry := object(raw)
		if entry == nil || str(entry["source"]) != "directory" {
			continue
		}
		if dir := str(entry["path"]); dir != "" && sameResolvedPath(dir, managed) {
			return true, nil
		}
	}
	return false, nil
}

func decodePaseoConfig(path string, data []byte) (cfg, plugins record, err error) {
	cfg, err = decodeInstallConfig(path, data)
	if err != nil {
		return nil, nil, err
	}
	if value, found := cfg["plugins"]; found {
		plugins = object(value)
		if plugins == nil {
			return nil, nil, fmt.Errorf("%s: plugins must be a JSON object", path)
		}
	}
	return cfg, plugins, nil
}

func (a app) editPaseoConfig(backup string, remove bool) (string, error) {
	path := a.paseoConfigPath()
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "skipped: " + path + " not found", nil
	} else if err != nil {
		return "", err
	}
	lock, err := a.lockInstallConfig(path)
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
	cfg, plugins, err := decodePaseoConfig(path, before)
	if err != nil {
		return "", err
	}
	original, err := encodeHookConfig(cfg, before)
	if err != nil {
		return "", err
	}

	message := "configured in: " + path + " (restart Paseo to activate)"
	if remove {
		entry := object(plugins["next-prompt"])
		if !a.isOwnedPaseoEntry(entry) {
			return "nothing to remove from: " + path, nil
		}
		delete(plugins, "next-prompt")
		message = "removed from: " + path
	} else {
		if plugins == nil {
			plugins = record{}
			cfg["plugins"] = plugins
		}
		enabled := true
		if raw, exists := plugins["next-prompt"]; exists {
			existing := object(raw)
			if !a.isOwnedPaseoEntry(existing) {
				return "", fmt.Errorf("refusing to overwrite non-managed plugins.next-prompt entry in %s", path)
			}
			if b, ok := existing["enabled"].(bool); ok {
				enabled = b
			}
		}
		plugins["next-prompt"] = record{
			"source":  "directory",
			"path":    a.paseoManagedPluginPath(),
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
