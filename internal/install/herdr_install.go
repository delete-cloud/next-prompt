package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	assets "github.com/delete-cloud/next-prompt"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	herdrModName          = "next-prompt"
	herdrModOverlayID     = "mod-next-prompt"
	herdrCLIMaxOutput     = 256 << 10
	herdrCLITimeout       = 5 * time.Second
	herdrOpenMaxAttempts  = 5
	herdrOpenRetryDelay   = 250 * time.Millisecond
	herdrManualEnableHint = "enable once in Herdr via Palette: 'Next Prompt: Toggle floating card' or 'herdr-app do mod.open --name next-prompt'"
)

var herdrMod = managedDir{
	name:     "herdr",
	label:    "herdr mod",
	lockName: ".next-prompt-herdr.lock",
	root:     HerdrAppHome,
	rel:      "mods/" + herdrModName,
	files:    func() ([]runtimeAsset, error) { return embeddedDirFiles(assets.HerdrModFS, "herdr-mod") },
	// Editor-support files Herdr itself writes inside a mod directory.
	generated: []string{"gpui-kit.d.ts", "jsconfig.json"},
	beforeRemove: func(a store.App) string {
		if closeHerdrFloatingCardIfOpen(HerdrAppHome(a)) {
			return " (closed floating card in running Herdr)"
		}
		return ""
	},
}

// HerdrDetected reports whether Herdr GUI (herdr-app) is detected on this machine.
// Swappable in tests for deterministic auto-install behavior.
var HerdrDetected = defaultHerdrDetected

// HerdrCLIResult holds the outcome of invoking the herdr-app CLI.
type HerdrCLIResult struct {
	Code     int
	Stdout   string
	Stderr   string
	TimedOut bool
	Err      error
}

// HerdrCLIRunner invokes a herdr-app CLI subcommand against herdrHome.
type HerdrCLIRunner func(herdrHome string, args []string, timeout time.Duration) HerdrCLIResult

// HerdrRunCLI runs the herdr-app CLI against a specific HERDR_APP_HOME.
// Swappable in tests so unit tests never spawn the real herdr-app binary.
var HerdrRunCLI HerdrCLIRunner = defaultHerdrCLIRunner

// herdrSleep waits between bounded retries when Herdr has not yet indexed a
// freshly created mod directory. Swappable in tests for zero-delay execution.
var herdrSleep = time.Sleep

type (
	HerdrModStatus = ModStatus
	HerdrModInfo   = ModInfo
)

const (
	HerdrModInstalled    = ModInstalled
	HerdrModOutdated     = ModOutdated
	HerdrModNotInstalled = ModNotInstalled
	HerdrModModified     = ModModified
	HerdrModIncomplete   = ModIncomplete
	HerdrModUnmanaged    = ModUnmanaged
)

// HerdrAppHome returns cleaned HERDR_APP_HOME if set, else ~/.config/herdr-app.
func HerdrAppHome(a store.App) string {
	if custom := store.Trim(os.Getenv("HERDR_APP_HOME")); custom != "" {
		return filepath.Clean(custom)
	}
	return filepath.Join(a.Home, ".config", "herdr-app")
}

// HerdrModDir returns the target directory for the bundled Herdr GUI mod.
func HerdrModDir(a store.App) string {
	return herdrMod.dir(a)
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

type herdrCappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *herdrCappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *herdrCappedBuffer) String() string { return b.buf.String() }

func withEnvOverride(environ []string, key, value string) []string {
	out := make([]string, 0, len(environ)+1)
	replaced := false
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		match := name == key
		if runtime.GOOS == "windows" {
			match = strings.EqualFold(name, key)
		}
		if match {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

func findHerdrCLI() (string, error) {
	if bin, err := exec.LookPath("herdr-app"); err == nil {
		return bin, nil
	}
	if runtime.GOOS != "windows" {
		if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
			candidate := filepath.Join(home, ".local", "bin", "herdr-app")
			if err := platform.CheckExecutableAccess(candidate); err == nil {
				return candidate, nil
			}
		}
	}
	return "", exec.ErrNotFound
}

func defaultHerdrCLIRunner(herdrHome string, args []string, timeout time.Duration) HerdrCLIResult {
	bin, err := findHerdrCLI()
	if err != nil {
		return HerdrCLIResult{Code: -1, Err: err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = withEnvOverride(os.Environ(), "HERDR_APP_HOME", herdrHome)
	stdout := &herdrCappedBuffer{max: herdrCLIMaxOutput}
	stderr := &herdrCappedBuffer{max: herdrCLIMaxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	res := HerdrCLIResult{Stdout: stdout.String(), Stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		res.Code, res.TimedOut = -1, true
	case errors.As(err, &exitErr):
		res.Code = exitErr.ExitCode()
	case err != nil:
		res.Code, res.Err = -1, err
	}
	return res
}

func herdrResultError(res HerdrCLIResult) string {
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &payload); err == nil && strings.TrimSpace(payload.Error) != "" {
		return strings.TrimSpace(payload.Error)
	}
	if res.TimedOut {
		return "timed out"
	}
	if res.Err != nil {
		return res.Err.Error()
	}
	if s := strings.TrimSpace(res.Stderr); s != "" {
		return s
	}
	if res.Code != 0 {
		return fmt.Sprintf("exit code %d", res.Code)
	}
	return ""
}

type herdrStatus struct {
	Overlays []string       `json:"overlays"`
	Floats   map[string]any `json:"floats"`
	Error    string         `json:"error"`
}

func queryHerdrStatus(herdrHome string) (herdrStatus, bool) {
	if HerdrRunCLI == nil {
		return herdrStatus{}, false
	}
	res := HerdrRunCLI(herdrHome, []string{"status"}, herdrCLITimeout)
	if herdrResultError(res) != "" {
		return herdrStatus{}, false
	}
	var st herdrStatus
	if err := json.Unmarshal([]byte(res.Stdout), &st); err != nil || strings.TrimSpace(st.Error) != "" {
		return herdrStatus{}, false
	}
	return st, true
}

type herdrOpenOutcome int

const (
	herdrCardFallback herdrOpenOutcome = iota
	herdrCardOpened
	herdrCardAlreadyOpen
)

func ensureHerdrFloatingCardOpen(herdrHome string) herdrOpenOutcome {
	st, ok := queryHerdrStatus(herdrHome)
	if !ok {
		return herdrCardFallback
	}
	if slices.Contains(st.Overlays, herdrModName) {
		return herdrCardAlreadyOpen
	}
	if _, mounted := st.Floats[herdrModName]; mounted {
		return herdrCardAlreadyOpen
	}
	for attempt := 0; attempt < herdrOpenMaxAttempts; attempt++ {
		res := HerdrRunCLI(herdrHome, []string{"do", "mod.open", "--name", herdrModName}, herdrCLITimeout)
		errMsg := herdrResultError(res)
		if errMsg == "" {
			return herdrCardOpened
		}
		if attempt+1 < herdrOpenMaxAttempts && strings.Contains(strings.ToLower(errMsg), "no mod folder") {
			if herdrSleep != nil {
				herdrSleep(herdrOpenRetryDelay)
			}
			continue
		}
		return herdrCardFallback
	}
	return herdrCardFallback
}

// closeHerdrFloatingCardIfOpen closes the floating card overlay in a running Herdr
// instance before uninstall deletes mod files. For overlays opened via mod.open the
// overlay ID is "mod-next-prompt"; for overlays restored on restart via keep:true
// Herdr assigns an opaque ID (e.g. "o1") not exposed by `status`, so replacing it
// via `mod.open` (same key) and closing "mod-next-prompt" cleanly removes both the
// window and its kept entry in windows.json.
func closeHerdrFloatingCardIfOpen(herdrHome string) bool {
	st, ok := queryHerdrStatus(herdrHome)
	if !ok || !slices.Contains(st.Overlays, herdrModName) {
		return false
	}
	if herdrResultError(HerdrRunCLI(herdrHome, []string{"do", "overlay.close", "--id", herdrModOverlayID}, herdrCLITimeout)) != "" {
		return false
	}
	st2, ok := queryHerdrStatus(herdrHome)
	if !ok {
		return false
	}
	if !slices.Contains(st2.Overlays, herdrModName) {
		return true
	}
	if herdrResultError(HerdrRunCLI(herdrHome, []string{"do", "mod.open", "--name", herdrModName}, herdrCLITimeout)) != "" {
		return false
	}
	if herdrResultError(HerdrRunCLI(herdrHome, []string{"do", "overlay.close", "--id", herdrModOverlayID}, herdrCLITimeout)) != "" {
		return false
	}
	st3, ok := queryHerdrStatus(herdrHome)
	return ok && !slices.Contains(st3.Overlays, herdrModName)
}

func installHerdrMod(a store.App, explicit bool) (string, error) {
	if !explicit && !HerdrDetected(a) {
		return "skipped: herdr-app not detected", nil
	}
	verb, _, err := herdrMod.install(a, false)
	if err != nil {
		return "", err
	}
	return herdrInstallMessage(a, verb), nil
}

func refreshHerdrMod(a store.App) (string, bool, error) {
	verb, managed, err := herdrMod.install(a, true)
	if err != nil || !managed {
		return "", false, err
	}
	return herdrInstallMessage(a, verb), true, nil
}

func herdrInstallMessage(a store.App, verb string) string {
	note := herdrManualEnableHint
	switch ensureHerdrFloatingCardOpen(HerdrAppHome(a)) {
	case herdrCardOpened:
		note = "floating card opened in running Herdr"
	case herdrCardAlreadyOpen:
		note = "floating card already open in running Herdr"
	}
	return verb + ": " + HerdrModDir(a) + " (" + note + ")"
}

func uninstallHerdrMod(a store.App) (string, error) { return herdrMod.uninstall(a) }

// InspectHerdrMod inspects HerdrModDir(a) strictly read-only for status and doctor.
func InspectHerdrMod(a store.App) (HerdrModInfo, error) { return herdrMod.inspect(a) }
