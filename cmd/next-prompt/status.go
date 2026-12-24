package main

import (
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

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func t3PatchState(a store.App) string {
	stateDir := store.StringOr(store.Env("T3_STATE"), a.Path("t3"))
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
	return fmt.Sprintf("ERROR at %s: %s", when, store.RunePrefix(what, 200))
}

func pauseDetail(a store.App) (paused, viaFile bool, envVar string) {
	viaFile = platform.Exists(a.Path("disabled"))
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

func paseoPluginState(a store.App) (paseoState, error) {
	paseoPath := install.PaseoConfigPath(a)
	data, err := os.ReadFile(paseoPath)
	if errors.Is(err, os.ErrNotExist) {
		return paseoState{}, nil
	}
	if err != nil {
		return paseoState{}, err
	}
	paseoCfg, plugins, err := install.DecodePaseoConfig(paseoPath, data)
	if err != nil {
		return paseoState{}, err
	}
	raw, ok := plugins["next-prompt"]
	if !ok {
		return paseoState{present: true, label: "MISSING", display: paseoPath}, nil
	}
	entry := store.Object(raw)
	pluginDir := store.Str(entry["path"])
	display := store.StringOr(pluginDir, paseoPath)
	globalEnabled, _ := paseoCfg["pluginsEnabled"].(bool)
	entryEnabled, hasEnabled := entry["enabled"].(bool)
	switch {
	case !globalEnabled:
		return paseoState{present: true, label: "disabled (pluginsEnabled=false)", display: display}, nil
	case hasEnabled && !entryEnabled:
		return paseoState{present: true, label: "disabled", display: display}, nil
	case store.Str(entry["source"]) == "directory" && pluginDir != "" && !platform.Exists(pluginDir):
		return paseoState{present: true, label: "BROKEN (missing path)", display: display, broken: true}, nil
	default:
		st := paseoState{present: true, label: "configured", display: display}
		if store.Str(entry["source"]) == "directory" && pluginDir != "" && platform.Exists(pluginDir) && !platform.SameResolvedPath(pluginDir, install.PaseoManagedPluginPath(a)) {
			st.legacyPath = pluginDir
			st.legacyManaged = install.IsOwnedPaseoEntry(a, entry)
		}
		return st, nil
	}
}

// predictionDeliveryOutcome classifies a prediction event for status and doctor.
// Live report's shadow column equals status's shadow + undelivered.
func predictionDeliveryOutcome(e store.Record) string {
	outcome := store.Str(e["filter"])
	if outcome == "" && store.Truthy(e["stale"]) {
		outcome = "stale"
	}
	if outcome == "" {
		switch {
		case eval.PredictionHanded(e):
			return "handed"
		case eval.HasDeliveryChannel(e):
			return "undelivered"
		default:
			return "shadow"
		}
	}
	return outcome
}

func status(a store.App) error {
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	state := "enabled"
	if paused, viaFile, envVar := pauseDetail(a); paused {
		switch {
		case viaFile && envVar != "":
			state = "DISABLED (file + " + envVar + ")"
		case envVar != "":
			state = "DISABLED (via " + envVar + ")"
		default:
			state = "DISABLED"
		}
	}
	fmt.Printf("data dir: %s   %s\n", a.Data, state)
	for _, target := range install.HostHooks(a) {
		policy, _ := store.ResolveNativePolicy(cfg, store.EntryInspect, target.Source, nil)
		fmt.Printf("  hook %-7s %s  (%s)\n", target.Source, hookStatusLabel(install.HasOwnedHook(target.Path), target.Source, policy), target.Path)
	}
	fmt.Println(nativePolicySummary(cfg))
	if state := t3PatchState(a); state != "" {
		fmt.Printf("  T3 Code patch  %s\n", state)
	}
	for _, spec := range install.StatusLaunchersForOS(runtime.GOOS) {
		path := a.Path(filepath.Join("runtime", filepath.FromSlash(spec.Rel)))
		if platform.Exists(path) {
			fmt.Printf("  %-11s %-13s %s  (the agent's command path in %s)\n", spec.Role, spec.Label, path, spec.Host)
		}
	}
	exe, err := install.InstallExecutablePath()
	if err != nil {
		exe, err = os.Executable()
	}
	if err == nil {
		fmt.Printf("  ACP adapter %-13s %s np-acp  (any agent: Custom ACP command)\n", "np-acp", exe)
		fmt.Printf("  Claude Code %s claude-shim  (Lody executable override via np-claude)\n", exe)
	}
	paseo, err := paseoPluginState(a)
	if err != nil {
		return err
	}
	if paseo.present {
		fmt.Printf("  paseo plugin   %s  (%s)\n", paseo.label, paseo.display)
	}
	herdr, err := install.InspectHerdrMod(a)
	if err != nil {
		return err
	}
	if rtInfo, rtErr := install.InspectRuntime(a); rtErr == nil && rtInfo.Status != install.RuntimeNotInstalled && rtInfo.Status != install.RuntimeCurrent {
		fmt.Printf("  runtime assets %s  (%s)\n", runtimeStatusLabel(rtInfo.Status), rtInfo.Path)
	}
	if herdr.Status != install.HerdrModNotInstalled || install.HerdrDetected(a) {
		fmt.Printf("  herdr mod      %s  (%s)\n", modStatusLabel(herdr.Status), herdr.Path)
	}
	alma, err := install.InspectAlmaPlugin(a)
	if err != nil {
		return err
	}
	if alma.Status != install.ModNotInstalled || install.AlmaDetected(a) {
		fmt.Printf("  alma plugin    %s  (%s)\n", modStatusLabel(alma.Status), alma.Path)
	}
	if install.LodyEnabled(cfg) {
		rt, reg := install.LodyRoots(a)
		for _, entry := range install.LodyEntries(rt, reg) {
			label := "NOT WRAPPED"
			if install.IsLodyWrapped(entry.Path) {
				label = "launcher"
			}
			fmt.Printf("  Lody %-6s %-14s %s  (%s)\n", entry.Source, entry.Version, entry.Path, label)
		}
	}
	history := ""
	_, recallErr := exec.LookPath("recall")
	for _, provider := range engine.HistoryOrder(cfg) {
		history += provider
		if recallErr != nil && !platform.Exists(filepath.Join(a.Home, ".local", "bin", "recall")) {
			history += " [not installed]"
		}
		history += ", then "
	}
	fmt.Println("session history: " + history + "the hooks' own log of this session")
	models := engine.ModelChain(cfg)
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

	_, events, err := a.EventsWithEval()
	if err != nil {
		return err
	}
	type key struct{ kind, source string }
	counts := make(map[key][2]int)
	filters := make(map[string]int)
	var in, out int
	var allCache, dayCache eval.CacheTotals
	day := store.Timestamp(time.Now().Add(-24 * time.Hour))
	for _, e := range events {
		k := key{store.Str(e["kind"]), store.StringOr(e["source"], "-")}
		count := counts[k]
		count[0]++
		if store.Number(e["ts"], 0) >= day {
			count[1]++
		}
		counts[k] = count
		if k.kind == "prediction" {
			filters[predictionDeliveryOutcome(e)]++
			usage := eval.RecordUsage(e["usage"])
			in += usage.InputTokens
			out += usage.OutputTokens
			allCache.Add(usage)
			if store.Number(e["ts"], 0) >= day {
				dayCache.Add(usage)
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
		if rate, ok := allCache.HitRate(); ok && (allCache.CacheRead > 0 || allCache.CacheWrite > 0) {
			extra := ""
			if allCache.CacheWrite > 0 {
				extra = fmt.Sprintf(", write %d", allCache.CacheWrite)
			}
			fmt.Printf("tokens spent on predictions: %d uncached in / %d out (cached %d%s, %.1f%% hit)\n",
				in, out, allCache.CacheRead, extra, rate)
		} else {
			fmt.Printf("tokens spent on predictions: %d in / %d out\n", in, out)
		}
		if dayCache.TotalInput() > 0 {
			fmt.Printf("prompt cache (last 24h): %s\n", dayCache.Summary("pred"))
		}
	}
	// Best-effort read of recent errors; on Windows a transient exclusive write lock from logError may skip this block.
	if f, err := os.Open(a.Path("errors.log")); err == nil {
		data, readErr := store.ReadTail(f, 64*1024)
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

type statusProviderJSON struct {
	ID               string   `json:"id"`
	Protocol         string   `json:"protocol"`
	DefaultProtocol  string   `json:"default_protocol"`
	SavedProtocol    string   `json:"saved_protocol"`
	DefaultBaseURL   string   `json:"default_base_url"`
	SavedBaseURL     string   `json:"saved_base_url"`
	EffectiveBaseURL string   `json:"effective_base_url"`
	KeySource        string   `json:"key_source"`
	HasSavedKey      bool     `json:"has_saved_key"`
	DualAuth         bool     `json:"dual_auth"`
	APIKeyEnvs       []string `json:"api_key_envs"`
}

type statusCache24hJSON struct {
	HitRate float64 `json:"hit_rate"`
	Summary string  `json:"summary"`
}

type statusPayloadJSON struct {
	Version        string               `json:"version"`
	DataDir        string               `json:"data_dir"`
	Enabled        bool                 `json:"enabled"`
	Paused         bool                 `json:"paused"`
	PauseViaFile   bool                 `json:"pause_via_file"`
	PauseEnv       string               `json:"pause_env"`
	Configured     bool                 `json:"configured"`
	ConfigError    string               `json:"config_error"`
	Models         []string             `json:"models"`
	ModelsEnv      string               `json:"models_env"`
	ActiveProvider string               `json:"active_provider"`
	Providers      []statusProviderJSON `json:"providers"`
	NativeClaude   string               `json:"native_claude"`
	NativeClaudeBy string               `json:"native_claude_origin"`
	RuntimeStatus  string               `json:"runtime_status,omitempty"`
	HerdrStatus    string               `json:"herdr_status,omitempty"`
	AlmaStatus     string               `json:"alma_status,omitempty"`
	Cache24h       *statusCache24hJSON  `json:"cache_24h,omitempty"`
}

func sanitizeOptionalBaseURL(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return engine.SanitizeBaseURL(raw)
}

func modelsEnvVar() string {
	switch {
	case os.Getenv("NEXT_PROMPT_MODEL") != "":
		return "NEXT_PROMPT_MODEL"
	case os.Getenv("NP_SHADOW_MODEL") != "":
		return "NP_SHADOW_MODEL"
	default:
		return ""
	}
}

func providerStatusJSON(provider string, cfg store.Configuration) statusProviderJSON {
	def := llm.Providers[provider]
	entry, _, loadErr := engine.LoadProviderEntry(provider, cfg)
	// Preserve a valid empty entry when an individual provider block is unreadable;
	// config_error on the active model will surface the configuration failure.
	if loadErr != nil {
		entry = engine.ProviderConfig{}
	}
	proto := entry.Protocol
	if proto == "" {
		proto = def.Protocol
	}
	effURL := engine.EffectiveTargetBaseURL(provider, entry.BaseURL)
	keySource := "none"
	switch {
	case entry.APIKey != "":
		keySource = "config"
	default:
		// Matches internal/llm/providers.go resolve(): built-in providers use ambient env keys
		// when either the effective URL shares the default origin or no base_url is explicitly saved.
		if envName, _ := engine.DetectEnvAPIKey(provider); envName != "" && (entry.BaseURL == "" || engine.SameOrigin(effURL, def.BaseURL)) {
			keySource = "env:" + envName
		} else if def.DefaultAPIKey != "" {
			keySource = "default"
		}
	}
	envs := append([]string(nil), def.APIKeyEnv...)
	if envs == nil {
		envs = []string{}
	}
	return statusProviderJSON{
		ID:               provider,
		Protocol:         string(proto),
		DefaultProtocol:  string(def.Protocol),
		SavedProtocol:    string(entry.Protocol),
		DefaultBaseURL:   sanitizeOptionalBaseURL(def.BaseURL),
		SavedBaseURL:     sanitizeOptionalBaseURL(entry.BaseURL),
		EffectiveBaseURL: sanitizeOptionalBaseURL(effURL),
		KeySource:        keySource,
		HasSavedKey:      entry.APIKey != "",
		DualAuth:         entry.DualAuth,
		APIKeyEnvs:       envs,
	}
}

func statusJSON(a store.App) error {
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	paused, viaFile, pauseEnv := pauseDetail(a)
	models := engine.ModelChain(cfg)
	if models == nil {
		models = []string{}
	}
	activeProvider := ""
	configured := false
	configError := ""
	if len(models) > 0 {
		target, err := engine.ConfiguredTarget(models[0], cfg)
		if err != nil {
			configError = err.Error()
		} else {
			activeProvider = target.Provider
			if _, _, _, err := llm.Resolve(target); err != nil {
				configError = err.Error()
			} else {
				configured = true
			}
		}
	}
	providers := make([]statusProviderJSON, 0, len(setupProviderOrder))
	for _, p := range setupProviderOrder {
		providers = append(providers, providerStatusJSON(p, cfg))
	}
	claudePolicy, claudeOrigin := store.ResolveNativePolicy(cfg, store.EntryAdapter, "claude", nil)
	payload := statusPayloadJSON{
		Version:        resolveVersion(),
		DataDir:        a.Data,
		Enabled:        !paused,
		Paused:         paused,
		PauseViaFile:   viaFile,
		PauseEnv:       pauseEnv,
		Configured:     configured,
		ConfigError:    configError,
		Models:         models,
		ModelsEnv:      modelsEnvVar(),
		ActiveProvider: activeProvider,
		Providers:      providers,
		NativeClaude:   string(claudePolicy),
		NativeClaudeBy: claudeOrigin,
	}
	if rtInfo, rtErr := install.InspectRuntime(a); rtErr == nil && rtInfo.Status != install.RuntimeNotInstalled {
		payload.RuntimeStatus = string(rtInfo.Status)
	}
	if hInfo, hErr := install.InspectHerdrMod(a); hErr == nil && hInfo.Status != install.HerdrModNotInstalled {
		payload.HerdrStatus = string(hInfo.Status)
	}
	if info, err := install.InspectAlmaPlugin(a); err == nil && info.Status != install.ModNotInstalled {
		payload.AlmaStatus = string(info.Status)
	}
	if _, events, err := a.EventsWithEval(); err == nil {
		var dayCache eval.CacheTotals
		day := store.Timestamp(time.Now().Add(-24 * time.Hour))
		for _, e := range events {
			if store.Str(e["kind"]) == "prediction" && store.Number(e["ts"], 0) >= day {
				dayCache.Add(eval.RecordUsage(e["usage"]))
			}
		}
		if dayCache.TotalInput() > 0 {
			rate, _ := dayCache.HitRate()
			payload.Cache24h = &statusCache24hJSON{
				HitRate: rate,
				Summary: dayCache.Summary("pred"),
			}
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(payload)
}

func modStatusLabel(status install.ModStatus) string {
	switch status {
	case install.ModNotInstalled:
		return "not installed"
	case install.ModOutdated:
		return "outdated (run 'next-prompt install --refresh')"
	default:
		return string(status)
	}
}

func runtimeStatusLabel(status install.RuntimeStatus) string {
	switch status {
	case install.RuntimeOutdated:
		return "outdated (run 'next-prompt install --refresh')"
	case install.RuntimeExeMismatch:
		return "exe-mismatch (run 'next-prompt install --refresh')"
	case install.RuntimeModified:
		return "modified"
	case install.RuntimeIncomplete:
		return "incomplete (run 'next-prompt install --refresh')"
	case install.RuntimeUnmanaged:
		return "unmanaged"
	default:
		return string(status)
	}
}

func hookStatusLabel(owned bool, source string, policy store.NativePolicy) string {
	switch {
	case owned && policy == store.NativeRespect:
		return "installed (native=respect; idle for " + source + ")"
	case owned && policy == store.NativeShadow:
		return "installed (native=shadow)"
	case owned:
		return "installed"
	case policy == store.NativeRespect:
		return "native (respect)"
	default:
		return "MISSING"
	}
}

// nativePolicySummary is status's one-line view of the native suggestion policy per source.
func nativePolicySummary(cfg store.Configuration) string {
	var parts []string
	for _, source := range store.NativePolicySources(cfg) {
		policy, origin := store.ResolveNativePolicy(cfg, store.EntryInspect, source, nil)
		parts = append(parts, fmt.Sprintf("%s=%s (%s)", source, policy, origin))
		if source == "claude" {
			policy, origin = store.ResolveNativePolicy(cfg, store.EntryClaudeShim, source, nil)
			parts = append(parts, fmt.Sprintf("claude-np=%s (%s)", policy, origin))
		}
	}
	return "native policy: " + strings.Join(parts, ", ") +
		"; adapters/ACP: override unless configured or the host/agent signals native suggestions"
}
