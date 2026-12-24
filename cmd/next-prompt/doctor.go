package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type doctorDelivery struct {
	handed, shadow, undelivered int
}

func stringSlice(v any) []string {
	switch xs := v.(type) {
	case []string:
		return xs
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s := store.Str(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// doctor runs strictly read-only health diagnostics over config, host integrations, and recent
// delivery telemetry. Exit code contract: 0 = healthy or advisory warnings only; 1 = actionable
// hard errors (invalid config.json, no model configured, invalid model config, broken Paseo path,
// or failed --probe).
func doctor(a store.App, days float64, runProbe bool) (int, error) {
	if err := eval.ValidatePositiveDays(days); err != nil {
		return 1, err
	}
	var hardErrors, warnings []string

	if paused, viaFile, envVar := pauseDetail(a); paused {
		switch {
		case viaFile && envVar != "":
			warnings = append(warnings, fmt.Sprintf("next-prompt is disabled (run 'next-prompt on' and unset %s to resume)", envVar))
		case envVar != "":
			warnings = append(warnings, fmt.Sprintf("next-prompt is disabled via %s (unset %s to resume)", envVar, envVar))
		default:
			warnings = append(warnings, "next-prompt is disabled (run 'next-prompt on' to resume)")
		}
	}

	cfg, cfgErr := a.LoadConfig()
	if cfgErr != nil {
		hardErrors = append(hardErrors, cfgErr.Error())
		cfg = make(store.Configuration)
	}
	models := engine.ModelChain(cfg)
	modelsValid := true
	if cfgErr == nil {
		if len(models) == 0 {
			hardErrors = append(hardErrors, "no model configured (run 'next-prompt setup')")
			modelsValid = false
		} else {
			for _, id := range models {
				if err := engine.ValidateConfiguredModel(id, cfg); err != nil {
					hardErrors = append(hardErrors, fmt.Sprintf("invalid model %q: %v", id, err))
					modelsValid = false
				}
			}
		}
	}
	if err := store.ValidateNativeSuggestions(cfg); err != nil {
		hardErrors = append(hardErrors, err.Error())
	}
	claudePolicy, _ := store.ResolveNativePolicy(cfg, store.EntryInspect, "claude", nil)

	paseo, paseoErr := paseoPluginState(a)
	if paseoErr != nil {
		hardErrors = append(hardErrors, fmt.Sprintf("paseo config invalid: %v", paseoErr))
	} else if paseo.present {
		switch {
		case paseo.broken:
			hardErrors = append(hardErrors, fmt.Sprintf("paseo plugin %s (%s)", paseo.label, paseo.display))
		case strings.HasPrefix(paseo.label, "disabled"):
			warnings = append(warnings, fmt.Sprintf("paseo plugin %s (%s)", paseo.label, paseo.display))
		case paseo.label == "configured" && paseo.legacyPath != "":
			if paseo.legacyManaged {
				warnings = append(warnings, fmt.Sprintf("paseo plugin points to legacy path %s instead of managed %s (run 'next-prompt install --only paseo')", paseo.legacyPath, install.PaseoManagedPluginPath(a)))
			} else {
				warnings = append(warnings, fmt.Sprintf("paseo plugin points to unmanaged path %s instead of managed %s (update %s manually if you want to migrate)", paseo.legacyPath, install.PaseoManagedPluginPath(a), install.PaseoConfigPath(a)))
			}
		}
	}

	rtInfo, rtErr := install.InspectRuntime(a)
	if rtErr != nil {
		warnings = append(warnings, fmt.Sprintf("runtime assets inspection failed: %v", rtErr))
	} else {
		switch rtInfo.Status {
		case install.RuntimeOutdated:
			warnings = append(warnings, fmt.Sprintf("runtime assets are outdated (%s); run 'next-prompt install --refresh' and reload Paseo / restart T3", rtInfo.Path))
		case install.RuntimeExeMismatch:
			warnings = append(warnings, fmt.Sprintf("runtime launchers point to a different executable path (%s); run 'next-prompt install --refresh'", rtInfo.Path))
		case install.RuntimeModified:
			warnings = append(warnings, fmt.Sprintf("runtime assets have local modifications (%s); move or remove modified files before running 'next-prompt install --refresh'", rtInfo.Path))
		case install.RuntimeIncomplete:
			warnings = append(warnings, fmt.Sprintf("runtime assets are incomplete (%s); run 'next-prompt install --refresh' to repair", rtInfo.Path))
		case install.RuntimeUnmanaged:
			warnings = append(warnings, fmt.Sprintf("runtime directory is unmanaged (%s); move or remove it if you want next-prompt to manage it", rtInfo.Path))
		}
	}

	herdr, herdrErr := install.InspectHerdrMod(a)
	if herdrErr != nil {
		hardErrors = append(hardErrors, fmt.Sprintf("herdr mod invalid: %v", herdrErr))
	} else {
		warnings = append(warnings, modWarnings("herdr mod", "herdr", "Herdr", herdr)...)
	}
	if alma, almaErr := install.InspectAlmaPlugin(a); almaErr != nil {
		hardErrors = append(hardErrors, fmt.Sprintf("alma plugin invalid: %v", almaErr))
	} else {
		warnings = append(warnings, modWarnings("alma plugin", "alma", "Alma", alma)...)
	}

	if state := t3PatchState(a); strings.HasPrefix(state, "NOT APPLIED") || strings.HasPrefix(state, "ERROR") {
		warnings = append(warnings, "T3 Code patch "+state)
	}

	if install.LodyEnabled(cfg) {
		rt, reg := install.LodyRoots(a)
		for _, entry := range install.LodyEntries(rt, reg) {
			if !install.IsLodyWrapped(entry.Path) {
				warnings = append(warnings, fmt.Sprintf("Lody %s %s is NOT WRAPPED (%s; run 'next-prompt install --only lody')", entry.Source, entry.Version, entry.Path))
			}
		}
	}

	events, err := a.Events(0)
	if err != nil {
		return 1, err
	}
	since := store.Timestamp(time.Now()) - days*86400
	stops := make(map[string]store.Record)
	for _, e := range events {
		if e["kind"] == "stop" {
			stops[store.Str(e["stop_id"])] = e
		}
	}
	ignored, err := a.ReadIgnoredReadOnly(events)
	if err != nil {
		return 1, err
	}
	byBucket := make(map[string]*doctorDelivery)
	var bucketNames []string
	var totalPreds, apiErrors, dailyCapHits, shadowCapHits int
	// claudeNotified and claudeAccepted intentionally span all Claude hosts (conservative: avoids
	// false-positive missing-shim warnings for deliberate hook-only notify/paste users).
	var claudeLodySDKShadow, claudeNotified, claudeAccepted int
	// Hook events from harnesses that may reach next-prompt through ~/.claude/settings.json.
	compatSeen := make(map[string]bool)

	for _, e := range events {
		if store.Number(e["ts"], 0) < since {
			continue
		}
		if src := store.Str(e["source"]); slices.Contains([]string{"grok", "devin", "codex"}, src) {
			if host := store.Object(e["host"]); !store.Truthy(host["shim"]) && !store.Truthy(host["adapter"]) {
				compatSeen[src] = true
			}
		}
		switch e["kind"] {
		case "accepted":
			src := store.Str(e["source"])
			if src == "" {
				src = store.Str(stops[store.Str(e["stop_id"])]["source"])
			}
			if src == "claude" {
				claudeAccepted++
			}
		case "prediction":
			if ignored[store.Str(e["sid"])] {
				continue
			}
			st := stops[store.Str(e["stop_id"])]
			host := store.Object(st["host"])
			if st != nil && store.IsOrchestrated(host) {
				continue
			}
			totalPreds++
			outcome := predictionDeliveryOutcome(e)
			src := store.StringOr(e["source"], "?")
			if src == "claude" {
				if notified, _ := e["notified"].(bool); notified {
					claudeNotified++
				}
			}
			switch outcome {
			case "api_error":
				apiErrors++
			case "daily_cap":
				dailyCapHits++
			case "shadow_cap":
				shadowCapHits++
			case "handed", "shadow", "undelivered":
				bucket := src + "@" + store.StringOr(host["host"], "?")
				row := byBucket[bucket]
				if row == nil {
					row = &doctorDelivery{}
					byBucket[bucket] = row
					bucketNames = append(bucketNames, bucket)
				}
				switch outcome {
				case "handed":
					row.handed++
				case "shadow":
					row.shadow++
				case "undelivered":
					row.undelivered++
				}
				if outcome == "shadow" && src == "claude" && st != nil && !store.Truthy(host["shim"]) &&
					store.Str(host["host"]) == "lody" &&
					store.Object(host["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-ts" {
					claudeLodySDKShadow++
				}
			}
		}
	}

	if claudePolicy == store.NativeOverride && claudeLodySDKShadow >= 3 && claudeNotified == 0 && !platform.Exists(a.Path("notify")) && claudeAccepted == 0 {
		warnings = append(warnings, fmt.Sprintf("claude@lody had %d shadow predictions via sdk-ts without claude-np shim (configure Lody Claude Code override to claude-np)", claudeLodySDKShadow))
	}
	if claudePolicy == store.NativeRespect && install.HasOwnedHook(filepath.Join(a.Home, ".claude", "settings.json")) && !claudeHookCompat(a, compatSeen) {
		warnings = append(warnings, "claude hook is installed in ~/.claude/settings.json while native policy is 'respect' (adds a no-op spawn per Claude turn; if you do not use Grok/Devin/Codex compat via this file, run 'next-prompt uninstall --only claude')")
	}
	if apiErrors > 0 && (apiErrors >= 3 || apiErrors*10 >= totalPreds) {
		warnings = append(warnings, fmt.Sprintf("api_error: %d/%d predictions failed in last %.6g day(s)", apiErrors, totalPreds, days))
	}
	if dailyCapHits > 0 {
		warnings = append(warnings, fmt.Sprintf("daily_cap hit %d time(s) in last %.6g day(s)", dailyCapHits, days))
	}
	if shadowCapHits > 0 {
		warnings = append(warnings, fmt.Sprintf("shadow_cap hit %d time(s) in last %.6g day(s)", shadowCapHits, days))
	}

	probeSummary := ""
	if runProbe && cfgErr == nil && len(models) > 0 && modelsValid {
		rec := engine.Predict(context.Background(), engine.ProbePrompt, "", models, cfg, 45*time.Second, 2)
		if reason := engine.ProbeFailureReason(rec); reason != "" {
			hardErrors = append(hardErrors, fmt.Sprintf("probe failed (%s): %s", strings.Join(models, ", "), store.RunePrefix(reason, 160)))
		} else {
			served := store.StringOr(rec["model_id"], models[0])
			probeSummary = fmt.Sprintf("probe: ok (%s, %vms)", served, rec["ms"])
			if fallbacks := stringSlice(rec["fallback_from"]); len(fallbacks) > 0 {
				warnings = append(warnings, fmt.Sprintf("probe fell back to %s (primary failed: %s)", served, store.RunePrefix(strings.Join(fallbacks, "; "), 160)))
			}
		}
	}

	fmt.Printf("next-prompt doctor (last %.6g day(s))\n", days)
	if len(models) > 0 {
		fmt.Printf("  model: %s\n", strings.Join(models, ", "))
	}
	if probeSummary != "" {
		fmt.Println("  " + probeSummary)
	}
	if len(bucketNames) > 0 {
		slices.Sort(bucketNames)
		fmt.Printf("\n  %-22s %7s %7s %11s\n", "bucket", "handed", "shadow", "undelivered")
		for _, name := range bucketNames {
			row := byBucket[name]
			fmt.Printf("  %-22s %7d %7d %11d\n", store.RunePrefix(name, 22), row.handed, row.shadow, row.undelivered)
		}
	}
	if len(hardErrors) > 0 {
		fmt.Println("\nerrors:")
		for _, item := range hardErrors {
			fmt.Println("  - " + item)
		}
	}
	if len(warnings) > 0 {
		fmt.Println("\nwarnings:")
		for _, item := range warnings {
			fmt.Println("  - " + item)
		}
	}
	switch {
	case len(hardErrors) > 0:
		fmt.Printf("\nstatus: FAIL (%d error(s), %d warning(s))\n", len(hardErrors), len(warnings))
		return 1, nil
	case len(warnings) > 0:
		fmt.Printf("\nstatus: OK (%d warning(s))\n", len(warnings))
		return 0, nil
	default:
		fmt.Println("\nstatus: OK")
		return 0, nil
	}
}

// claudeHookCompat reports signs that harnesses other than Claude rely on ~/.claude/settings.json:
// a local Grok, recent Grok events, or recent Devin/Codex hook events while their own hook files
// lack next-prompt.
func claudeHookCompat(a store.App, seen map[string]bool) bool {
	if seen["grok"] || store.GrokDetected(a.Home) {
		return true
	}
	for _, target := range install.HostHooks(a) {
		if (target.Source == "devin" || target.Source == "codex") && seen[target.Source] && !install.HasOwnedHook(target.Path) {
			return true
		}
	}
	return false
}

// modWarnings describes a managed plugin directory that needs attention; app is the host to restart.
func modWarnings(label, target, app string, info install.ModInfo) []string {
	switch info.Status {
	case install.ModOutdated:
		return []string{fmt.Sprintf("%s is outdated (%s); run 'next-prompt install --refresh' and restart %s", label, info.Path, app)}
	case install.ModModified:
		return []string{fmt.Sprintf("%s has local modifications (%s); move or remove modified files before running 'next-prompt install --only %s'", label, info.Path, target)}
	case install.ModIncomplete:
		return []string{fmt.Sprintf("%s is incomplete (%s); run 'next-prompt install --only %s' to repair", label, info.Path, target)}
	case install.ModUnmanaged:
		return []string{fmt.Sprintf("%s directory is unmanaged (%s); move or remove it if you want next-prompt to manage it", label, info.Path)}
	default:
		return nil
	}
}
