package install

import (
	"os"
	"path/filepath"

	assets "github.com/delete-cloud/next-prompt"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const almaRestartHint = "restart Alma to load it"

var almaPlugin = managedDir{
	name:     "alma",
	label:    "alma plugin",
	lockName: ".next-prompt-alma.lock",
	root:     AlmaPluginsDir,
	rel:      "next-prompt",
	files:    almaPluginFiles,
}

// AlmaPluginsDir returns cleaned ALMA_PLUGINS_DIR if set, else ~/.config/alma/plugins, as Alma does.
func AlmaPluginsDir(a store.App) string {
	if custom := store.Trim(os.Getenv("ALMA_PLUGINS_DIR")); custom != "" {
		return filepath.Clean(custom)
	}
	return filepath.Join(a.Home, ".config", "alma", "plugins")
}

// AlmaDetected reports whether Alma has run on this machine: it creates its config directory then.
func AlmaDetected(a store.App) bool { return platform.Exists(filepath.Dir(AlmaPluginsDir(a))) }

// almaPluginFiles are the plugin's own files plus the core wire it shares with the Paseo plugin.
func almaPluginFiles() ([]runtimeAsset, error) {
	files, err := embeddedDirFiles(assets.AlmaPluginFS, "alma-plugin")
	if err != nil {
		return nil, err
	}
	wire, err := assets.PaseoPluginFS.ReadFile("paseo-plugin/server/turn.ts")
	if err != nil {
		return nil, err
	}
	return append(files, runtimeAsset{name: "turn.ts", data: wire, mode: 0644}), nil
}

func installAlmaPlugin(a store.App, explicit bool) (string, error) {
	if !explicit && !AlmaDetected(a) {
		return "skipped: Alma not detected", nil
	}
	verb, _, err := almaPlugin.install(a, false)
	if err != nil {
		return "", err
	}
	return almaInstallMessage(a, verb), nil
}

func refreshAlmaPlugin(a store.App) (string, bool, error) {
	verb, managed, err := almaPlugin.install(a, true)
	if err != nil || !managed {
		return "", false, err
	}
	return almaInstallMessage(a, verb), true, nil
}

func almaInstallMessage(a store.App, verb string) string {
	message := verb + ": " + almaPlugin.dir(a)
	if verb == verbUpToDate {
		return message
	}
	return message + " (" + almaRestartHint + ")"
}

func uninstallAlmaPlugin(a store.App) (string, error) { return almaPlugin.uninstall(a) }

// InspectAlmaPlugin inspects the installed Alma plugin strictly read-only for status and doctor.
func InspectAlmaPlugin(a store.App) (ModInfo, error) { return almaPlugin.inspect(a) }
