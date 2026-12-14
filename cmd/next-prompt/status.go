package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func t3PatchState(a app) string {
	stateDir := stringOr(env("T3_STATE"), a.path("t3"))
	data, err := os.ReadFile(filepath.Join(stateDir, "hook.log"))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if line == "" {
		return ""
	}
	parts := strings.SplitN(line, " ", 3)
	when, what := parts[0], ""
	if len(parts) == 3 {
		what = parts[2]
	}
	if fields := strings.Fields(what); len(fields) >= 2 && fields[0] == "patched" {
		return fmt.Sprintf("applied (%s, server started %s)", fields[1], when)
	}
	if strings.HasPrefix(what, "NOT patched") {
		return fmt.Sprintf("NOT APPLIED since %s: %s. T3 Code shows no suggestions until t3-adapter/patch.mjs matches this build",
			when, strings.TrimPrefix(what, "NOT patched "))
	}
	return fmt.Sprintf("ERROR at %s: %s", when, runePrefix(what, 200))
}

func (a app) pauseDetail() (paused, viaFile bool, envVar string) {
	viaFile = exists(a.path("disabled"))
	switch {
	case os.Getenv("NEXT_PROMPT_DISABLE") != "":
		envVar = "NEXT_PROMPT_DISABLE"
	case os.Getenv("NP_SHADOW_DISABLE") != "":
		envVar = "NP_SHADOW_DISABLE"
	}
	return viaFile || envVar != "", viaFile, envVar
}

type paseoState struct {
	present       bool
	label         string
	display       string
	broken        bool
	legacyPath    string
	legacyManaged bool
}

func (a app) paseoPluginState() (paseoState, error) {
	paseoPath := a.paseoConfigPath()
	data, err := os.ReadFile(paseoPath)
	if errors.Is(err, os.ErrNotExist) {
		return paseoState{}, nil
	}
	if err != nil {
		return paseoState{}, err
	}
	paseoCfg, plugins, err := decodePaseoConfig(paseoPath, data)
	if err != nil {
		return paseoState{}, err
	}
	raw, ok := plugins["next-prompt"]
	if !ok {
		return paseoState{present: true, label: "MISSING", display: paseoPath}, nil
	}
	entry := object(raw)
	pluginDir := str(entry["path"])
	display := stringOr(pluginDir, paseoPath)
	globalEnabled, _ := paseoCfg["pluginsEnabled"].(bool)
	entryEnabled, hasEnabled := entry["enabled"].(bool)
	switch {
	case !globalEnabled:
		return paseoState{present: true, label: "disabled (pluginsEnabled=false)", display: display}, nil
	case hasEnabled && !entryEnabled:
		return paseoState{present: true, label: "disabled", display: display}, nil
	case str(entry["source"]) == "directory" && pluginDir != "" && !exists(pluginDir):
		return paseoState{present: true, label: "BROKEN (missing path)", display: display, broken: true}, nil
	default:
		st := paseoState{present: true, label: "configured", display: display}
		if str(entry["source"]) == "directory" && pluginDir != "" && exists(pluginDir) && !sameResolvedPath(pluginDir, a.paseoManagedPluginPath()) {
			st.legacyPath = pluginDir
			st.legacyManaged = a.isOwnedPaseoEntry(entry)
		}
		return st, nil
	}
}

// predictionDeliveryOutcome classifies a prediction event for status and doctor.
// Live report's shadow column equals status's shadow + undelivered.
func predictionDeliveryOutcome(e record) string {
	outcome := str(e["filter"])
	if outcome == "" && truthy(e["stale"]) {
		outcome = "stale"
	}
	if outcome == "" {
		switch {
		case predictionHanded(e):
			return "handed"
		case hasDeliveryChannel(e):
			return "undelivered"
		default:
			return "shadow"
		}
	}
	return outcome
}

func (a app) status() error {
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	state := "enabled"
	if paused, viaFile, envVar := a.pauseDetail(); paused {
		switch {
		case viaFile && envVar != "":
			state = "DISABLED (file + " + envVar + ")"
		case envVar != "":
			state = "DISABLED (via " + envVar + ")"
		default:
			state = "DISABLED"
		}
	}
	fmt.Printf("data dir: %s   %s\n", a.data, state)
	for _, target := range a.hostHooks() {
		policy, _ := resolveNativePolicy(cfg, entryInspect, target.source, nil)
		fmt.Printf("  hook %-7s %s  (%s)\n", target.source, hookStatusLabel(hasOwnedHook(target.path), target.source, policy), target.path)
	}
	fmt.Println(nativePolicySummary(cfg))
	if state := t3PatchState(a); state != "" {
		fmt.Printf("  T3 Code patch  %s\n", state)
	}
	type launcherDisplay struct {
		role, name, host string
	}
	adapters := []launcherDisplay{
		{"ACP adapter", "devin", "Lody"},
		{"ACP adapter", "agy", "Lody"},
		{"ACP adapter", "t3-devin", "T3 Code"},
		{"ACP adapter", "t3/agy", "T3 Code"},
		{"Claude shim", "claude-np", "Lody"},
		{"ACP adapter", "np-acp", "Lody"},
	}
	if runtime.GOOS == "windows" {
		adapters = []launcherDisplay{
			{"ACP adapter", "devin.cmd", "Lody"},
			{"ACP adapter", "agy.cmd", "Lody"},
			{"Claude shim", "claude-np.cmd", "Lody"},
			{"ACP adapter", "np-acp.cmd", "Lody"},
		}
	}
	for _, adapter := range adapters {
		path := a.path(filepath.Join("runtime", "launchers", adapter.name))
		if exists(path) {
			fmt.Printf("  %-11s %-8s %s  (the agent's command path in %s)\n", adapter.role, adapter.name, path, adapter.host)
		}
	}
	exe, err := installExecutablePath()
	if err != nil {
		exe, err = os.Executable()
	}
	if err == nil {
		fmt.Printf("  ACP adapter %-8s %s np-acp  (any agent: Custom ACP command)\n", "np-acp", exe)
		fmt.Printf("  Claude Code %s claude-shim  (Lody executable override via claude-np)\n", exe)
	}
	paseo, err := a.paseoPluginState()
	if err != nil {
		return err
	}
	if paseo.present {
		fmt.Printf("  paseo plugin   %s  (%s)\n", paseo.label, paseo.display)
	}
	if lodyEnabled(cfg) {
		rt, reg := a.lodyRoots()
		for _, entry := range lodyEntries(rt, reg) {
			label := "NOT WRAPPED"
			if isLodyWrapped(entry.path) {
				label = "launcher"
			}
			fmt.Printf("  Lody %-6s %-14s %s  (%s)\n", entry.source, entry.version, entry.path, label)
		}
	}
	history := ""
	_, recallErr := exec.LookPath("recall")
	for _, provider := range historyOrder(cfg) {
		history += provider
		if recallErr != nil && !exists(filepath.Join(a.home, ".local", "bin", "recall")) {
			history += " [not installed]"
		}
		history += ", then "
	}
	fmt.Println("session history: " + history + "the hooks' own log of this session")
	models := modelChain(cfg)
	if len(models) == 0 {
		fmt.Println("model: none  (run 'next-prompt setup' to configure)")
	} else {
		model, fallback := models[0], ""
		if len(models) > 1 {
			fallback = " (fallbacks: " + strings.Join(models[1:], ", ") + ")"
		}
		fmt.Printf("model: %s%s\n", model, fallback)
		if prefix, _, qualified := strings.Cut(strings.TrimSuffix(model, ":nothink"), ":"); qualified {
			if _, known := llm.Providers[prefix]; known {
				fmt.Printf("provider: %s\n", describeProviderTarget(prefix, cfg))
			}
		}
	}

	_, events, err := a.eventsWithEval()
	if err != nil {
		return err
	}
	type key struct{ kind, source string }
	counts := make(map[key][2]int)
	filters := make(map[string]int)
	var in, out int
	var allCache, dayCache cacheTotals
	day := timestamp(time.Now().Add(-24 * time.Hour))
	for _, e := range events {
		k := key{str(e["kind"]), stringOr(e["source"], "-")}
		count := counts[k]
		count[0]++
		if number(e["ts"], 0) >= day {
			count[1]++
		}
		counts[k] = count
		if k.kind == "prediction" {
			filters[predictionDeliveryOutcome(e)]++
			usage := recordUsage(e["usage"])
			in += usage.InputTokens
			out += usage.OutputTokens
			allCache.add(usage)
			if number(e["ts"], 0) >= day {
				dayCache.add(usage)
			}
		}
	}
	keys := make([]key, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		if a.kind != b.kind {
			return strings.Compare(a.kind, b.kind)
		}
		return strings.Compare(a.source, b.source)
	})
	fmt.Printf("events: %d total\n", len(events))
	for _, k := range keys {
		n := counts[k]
		fmt.Printf("  %-11s %-7s total %-5d last24h %d\n", k.kind, k.source, n[0], n[1])
	}
	if len(filters) > 0 {
		names := make([]string, 0, len(filters))
		for name := range filters {
			names = append(names, name)
		}
		slices.SortFunc(names, func(a, b string) int {
			if filters[a] != filters[b] {
				return filters[b] - filters[a]
			}
			return strings.Compare(a, b)
		})
		var outcomes []string
		for _, name := range names {
			outcomes = append(outcomes, fmt.Sprintf("%s=%d", name, filters[name]))
		}
		fmt.Println("predictions by outcome: " + strings.Join(outcomes, ", "))
		if rate, ok := allCache.hitRate(); ok && (allCache.cacheRead > 0 || allCache.cacheWrite > 0) {
			extra := ""
			if allCache.cacheWrite > 0 {
				extra = fmt.Sprintf(", write %d", allCache.cacheWrite)
			}
			fmt.Printf("tokens spent on predictions: %d uncached in / %d out (cached %d%s, %.1f%% hit)\n",
				in, out, allCache.cacheRead, extra, rate)
		} else {
			fmt.Printf("tokens spent on predictions: %d in / %d out\n", in, out)
		}
		if dayCache.totalInput() > 0 {
			fmt.Printf("prompt cache (last 24h): %s\n", dayCache.summary("pred"))
		}
	}
	if f, err := os.Open(a.path("errors.log")); err == nil {
		data, readErr := readTail(f, 64*1024)
		_ = f.Close()
		if readErr == nil {
			trimmed := strings.TrimRight(string(data), "\r\n")
			if trimmed != "" {
				lines := strings.Split(trimmed, "\n")
				fmt.Println("recent errors:\n  " + strings.Join(lines[max(0, len(lines)-5):], "\n  "))
			}
		}
	}
	return nil
}

func hookStatusLabel(owned bool, source string, policy nativePolicy) string {
	switch {
	case owned && policy == nativeRespect:
		return "installed (native=respect; idle for " + source + ")"
	case owned && policy == nativeShadow:
		return "installed (native=shadow)"
	case owned:
		return "installed"
	case policy == nativeRespect:
		return "native (respect)"
	default:
		return "MISSING"
	}
}

// nativePolicySummary is status's one-line view of the native suggestion policy per source.
func nativePolicySummary(cfg configuration) string {
	var parts []string
	for _, source := range nativePolicySources(cfg) {
		policy, origin := resolveNativePolicy(cfg, entryInspect, source, nil)
		parts = append(parts, fmt.Sprintf("%s=%s (%s)", source, policy, origin))
		if source == "claude" {
			policy, origin = resolveNativePolicy(cfg, entryClaudeShim, source, nil)
			parts = append(parts, fmt.Sprintf("claude-np=%s (%s)", policy, origin))
		}
	}
	return "native policy: " + strings.Join(parts, ", ") +
		"; adapters/ACP: override unless configured or the host/agent signals native suggestions"
}
