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
	stateDir := stringOr(os.Getenv("NEXT_PROMPT_T3_STATE"), a.path("t3"))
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

func (a app) status() error {
	state := "enabled"
	if exists(a.path("disabled")) {
		state = "DISABLED"
	}
	fmt.Printf("data dir: %s   %s\n", a.data, state)
	for _, target := range a.hostHooks() {
		label := "MISSING"
		if data, err := os.ReadFile(target.path); err == nil && ownedHook(string(data)) {
			label = "installed"
		}
		fmt.Printf("  hook %-7s %s  (%s)\n", target.source, label, target.path)
	}
	if state := t3PatchState(a); state != "" {
		fmt.Printf("  T3 Code patch  %s\n", state)
	}
	adapters := [][2]string{
		{"devin", "Lody"}, {"agy", "Lody"}, {"t3-devin", "T3 Code"}, {"t3/agy", "T3 Code"},
		{"claude-np", "Lody"}, {"np-acp", "Lody"},
	}
	if runtime.GOOS == "windows" {
		adapters = [][2]string{
			{"devin.cmd", "Lody"}, {"agy.cmd", "Lody"}, {"claude-np.cmd", "Lody"}, {"np-acp.cmd", "Lody"},
		}
	}
	for _, adapter := range adapters {
		path := a.path(filepath.Join("runtime", "launchers", adapter[0]))
		if exists(path) {
			fmt.Printf("  ACP adapter %-8s %s  (the agent's command path in %s)\n", adapter[0], path, adapter[1])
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
	paseoPath := a.paseoConfigPath()
	if data, err := os.ReadFile(paseoPath); err == nil {
		paseoCfg, plugins, err := decodePaseoConfig(paseoPath, data)
		if err != nil {
			return err
		}
		if raw, ok := plugins["next-prompt"]; ok {
			entry := object(raw)
			pluginDir := str(entry["path"])
			display := stringOr(pluginDir, paseoPath)
			globalEnabled, _ := paseoCfg["pluginsEnabled"].(bool)
			entryEnabled, hasEnabled := entry["enabled"].(bool)
			switch {
			case !globalEnabled:
				fmt.Printf("  paseo plugin   disabled (pluginsEnabled=false)  (%s)\n", display)
			case hasEnabled && !entryEnabled:
				fmt.Printf("  paseo plugin   disabled  (%s)\n", display)
			case str(entry["source"]) == "directory" && pluginDir != "" && !exists(pluginDir):
				fmt.Printf("  paseo plugin   BROKEN (missing path)  (%s)\n", display)
			default:
				fmt.Printf("  paseo plugin   configured  (%s)\n", display)
			}
		} else {
			fmt.Printf("  paseo plugin   MISSING  (%s)\n", paseoPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg := a.config()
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

	events, err := a.events(0)
	if err != nil {
		return err
	}
	type key struct{ kind, source string }
	counts := make(map[key][2]int)
	filters := make(map[string]int)
	var in, out int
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
			outcome := str(e["filter"])
			if outcome == "" && truthy(e["stale"]) {
				outcome = "stale"
			}
			// Live report's shadow column equals status's shadow + undelivered.
			if outcome == "" {
				switch {
				case predictionHanded(e):
					outcome = "handed"
				case hasDeliveryChannel(e):
					outcome = "undelivered"
				default:
					outcome = "shadow"
				}
			}
			filters[outcome]++
			usage := object(e["usage"])
			in += int(number(usage["input_tokens"], 0))
			out += int(number(usage["output_tokens"], 0))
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
		fmt.Printf("tokens spent on predictions: %d in / %d out\n", in, out)
	}
	if data, err := os.ReadFile(a.path("errors.log")); err == nil {
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		fmt.Println("recent errors:\n  " + strings.Join(lines[max(0, len(lines)-5):], "\n  "))
	}
	return nil
}
