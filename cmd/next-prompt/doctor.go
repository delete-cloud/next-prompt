package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type doctorDelivery struct {
	handed, shadow, undelivered int
}

func validateConfiguredModel(id string, cfg configuration) error {
	target, err := configuredTarget(id, cfg)
	if err != nil {
		return err
	}
	if strings.TrimSuffix(target.Model, ":nothink") == "" {
		return fmt.Errorf("missing model name in %q", id)
	}
	if target.Protocol != "" && !validProtocol(target.Protocol) {
		return fmt.Errorf("invalid protocol %q", target.Protocol)
	}
	if baseURL := effectiveTargetBaseURL(target.Provider, target.BaseURL); baseURL != "" {
		if err := validateBaseURL(baseURL); err != nil {
			return err
		}
	}
	return nil
}

func stringSlice(v any) []string {
	switch xs := v.(type) {
	case []string:
		return xs
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s := str(item); s != "" {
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
func (a app) doctor(days float64, runProbe bool) (int, error) {
	if err := validatePositiveDays(days); err != nil {
		return 1, err
	}
	var hardErrors, warnings []string

	if paused, viaFile, envVar := a.pauseDetail(); paused {
		switch {
		case viaFile && envVar != "":
			warnings = append(warnings, fmt.Sprintf("next-prompt is disabled (run 'next-prompt on' and unset %s to resume)", envVar))
		case envVar != "":
			warnings = append(warnings, fmt.Sprintf("next-prompt is disabled via %s (unset %s to resume)", envVar, envVar))
		default:
			warnings = append(warnings, "next-prompt is disabled (run 'next-prompt on' to resume)")
		}
	}

	cfg, cfgErr := a.loadConfig()
	if cfgErr != nil {
		hardErrors = append(hardErrors, cfgErr.Error())
		cfg = make(configuration)
	}
	models := modelChain(cfg)
	modelsValid := true
	if cfgErr == nil {
		if len(models) == 0 {
			hardErrors = append(hardErrors, "no model configured (run 'next-prompt setup')")
			modelsValid = false
		} else {
			for _, id := range models {
				if err := validateConfiguredModel(id, cfg); err != nil {
					hardErrors = append(hardErrors, fmt.Sprintf("invalid model %q: %v", id, err))
					modelsValid = false
				}
			}
		}
	}
	if err := validateNativeSuggestions(cfg); err != nil {
		hardErrors = append(hardErrors, err.Error())
	}
	claudePolicy, _ := resolveNativePolicy(cfg, entryInspect, "claude", nil)

	paseo, paseoErr := a.paseoPluginState()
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
				warnings = append(warnings, fmt.Sprintf("paseo plugin points to legacy path %s instead of managed %s (run 'next-prompt install --only paseo')", paseo.legacyPath, a.paseoManagedPluginPath()))
			} else {
				warnings = append(warnings, fmt.Sprintf("paseo plugin points to unmanaged path %s instead of managed %s (update %s manually if you want to migrate)", paseo.legacyPath, a.paseoManagedPluginPath(), a.paseoConfigPath()))
			}
		}
	}

	if state := t3PatchState(a); strings.HasPrefix(state, "NOT APPLIED") || strings.HasPrefix(state, "ERROR") {
		warnings = append(warnings, "T3 Code patch "+state)
	}

	if lodyEnabled(cfg) {
		rt, reg := a.lodyRoots()
		for _, entry := range lodyEntries(rt, reg) {
			if !isLodyWrapped(entry.path) {
				warnings = append(warnings, fmt.Sprintf("Lody %s %s is NOT WRAPPED (%s; run 'next-prompt install --only lody')", entry.source, entry.version, entry.path))
			}
		}
	}

	events, err := a.events(0)
	if err != nil {
		return 1, err
	}
	since := timestamp(time.Now()) - days*86400
	stops := make(map[string]record)
	for _, e := range events {
		if e["kind"] == "stop" {
			stops[str(e["stop_id"])] = e
		}
	}
	ignored, err := a.readIgnoredReadOnly(events)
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
		if number(e["ts"], 0) < since {
			continue
		}
		if src := str(e["source"]); includes([]string{"grok", "devin", "codex"}, src) {
			if host := object(e["host"]); !truthy(host["shim"]) && !truthy(host["adapter"]) {
				compatSeen[src] = true
			}
		}
		switch e["kind"] {
		case "accepted":
			src := str(e["source"])
			if src == "" {
				src = str(stops[str(e["stop_id"])]["source"])
			}
			if src == "claude" {
				claudeAccepted++
			}
		case "prediction":
			if ignored[str(e["sid"])] {
				continue
			}
			st := stops[str(e["stop_id"])]
			host := object(st["host"])
			if st != nil && isOrchestrated(host) {
				continue
			}
			totalPreds++
			outcome := predictionDeliveryOutcome(e)
			src := stringOr(e["source"], "?")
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
				bucket := src + "@" + stringOr(host["host"], "?")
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
				if outcome == "shadow" && src == "claude" && st != nil && !truthy(host["shim"]) &&
					str(host["host"]) == "lody" &&
					object(host["env"])["CLAUDE_CODE_ENTRYPOINT"] == "sdk-ts" {
					claudeLodySDKShadow++
				}
			}
		}
	}

	if claudePolicy == nativeOverride && claudeLodySDKShadow >= 3 && claudeNotified == 0 && !exists(a.path("notify")) && claudeAccepted == 0 {
		warnings = append(warnings, fmt.Sprintf("claude@lody had %d shadow predictions via sdk-ts without claude-np shim (configure Lody Claude Code override to claude-np)", claudeLodySDKShadow))
	}
	if claudePolicy == nativeRespect && hasOwnedHook(filepath.Join(a.home, ".claude", "settings.json")) && !a.claudeHookCompat(compatSeen) {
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
		rec := predict(context.Background(), probePrompt, "", models, cfg, 45*time.Second, 2)
		if reason := probeFailureReason(rec); reason != "" {
			hardErrors = append(hardErrors, fmt.Sprintf("probe failed (%s): %s", strings.Join(models, ", "), runePrefix(reason, 160)))
		} else {
			served := stringOr(rec["model_id"], models[0])
			probeSummary = fmt.Sprintf("probe: ok (%s, %vms)", served, rec["ms"])
			if fallbacks := stringSlice(rec["fallback_from"]); len(fallbacks) > 0 {
				warnings = append(warnings, fmt.Sprintf("probe fell back to %s (primary failed: %s)", served, runePrefix(strings.Join(fallbacks, "; "), 160)))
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
			fmt.Printf("  %-22s %7d %7d %11d\n", runePrefix(name, 22), row.handed, row.shadow, row.undelivered)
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
func (a app) claudeHookCompat(seen map[string]bool) bool {
	if seen["grok"] || grokDetected(a.home) {
		return true
	}
	for _, target := range a.hostHooks() {
		if (target.source == "devin" || target.source == "codex") && seen[target.source] && !hasOwnedHook(target.path) {
			return true
		}
	}
	return false
}
