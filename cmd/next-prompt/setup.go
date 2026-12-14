package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"golang.org/x/term"
)

const maxSetupSecretBytes = 8192

type setupOptions struct {
	provider    string
	protocol    string
	baseURL     string
	apiKey      string
	apiKeyEnv   string
	apiKeyStdin bool
	clearAPIKey bool
	dualAuth    bool
	dualAuthSet bool
	model       string
	noProbe     bool
	force       bool
	install     bool
}

var setupProviderOrder = []string{
	"magpie",
	"custom",
	"openai",
	"anthropic",
	"deepseek",
	"openrouter",
	"google",
	"moonshot",
	"zai",
	"ollama",
}

func effectiveBaseURL(provider string, entry engine.ProviderConfig) string {
	return engine.EffectiveTargetBaseURL(provider, entry.BaseURL)
}

func checkAmbientKeyOrigin(provider, apiKey, effectiveURL string) error {
	if provider == "custom" || apiKey != "" || effectiveURL == "" {
		return nil
	}
	def, ok := llm.Providers[provider]
	if !ok || def.BaseURL == "" || engine.SameOrigin(effectiveURL, def.BaseURL) {
		return nil
	}
	if envName, _ := engine.DetectEnvAPIKey(provider); envName != "" {
		return fmt.Errorf("refusing to send ambient %s to a different origin (%s); pass --api-key-stdin, --api-key-env, or use --provider custom",
			envName, engine.SanitizeBaseURL(effectiveURL))
	}
	return nil
}

func applyProviderToConfig(dst store.Configuration, provider string, entry engine.ProviderConfig) error {
	rawProviders, provErr := engine.LoadRawProviderConfigs(dst)
	if provErr != nil && provider != "custom" {
		return provErr
	}
	merged := make(map[string]json.RawMessage, len(rawProviders)+1)
	for k, v := range rawProviders {
		merged[k] = v
	}
	if provider == "custom" {
		rawCustom, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		dst["custom"] = rawCustom
		// Unrelated corrupt providers map shouldn't block legacy custom setup.
		if provErr != nil {
			return nil
		}
		delete(merged, "custom")
	} else if entry.Empty() {
		delete(merged, provider)
	} else {
		rawEntry, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		merged[provider] = rawEntry
	}
	if len(merged) > 0 {
		rawMap, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		dst["providers"] = rawMap
	} else {
		delete(dst, "providers")
	}
	return nil
}

// readBoundedLine reads a single newline-terminated (or EOF-terminated) line up to limit bytes
// without waiting for EOF after '\n' and without silently truncating oversized input.
func readBoundedLine(r *bufio.Reader, limit int) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(chunk) > 0 {
			if len(buf)+len(chunk) > limit {
				return "", fmt.Errorf("input exceeds maximum length (%d bytes)", limit)
			}
			buf = append(buf, chunk...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return strings.TrimSpace(string(buf)), nil
			}
			return "", err
		}
		if !isPrefix {
			return strings.TrimSpace(string(buf)), nil
		}
	}
}

func readSecretPrompt(in io.Reader, reader *bufio.Reader, out io.Writer, label, hint string) (string, error) {
	if hint != "" {
		fmt.Fprintf(out, "%s [%s]: ", label, hint)
	} else {
		fmt.Fprintf(out, "%s: ", label)
	}
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		raw, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		if len(raw) > maxSetupSecretBytes {
			return "", fmt.Errorf("input exceeds maximum length (%d bytes)", maxSetupSecretBytes)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	val, err := readBoundedLine(reader, maxSetupSecretBytes)
	if err != nil {
		return "", err
	}
	return val, nil
}

func sameRawJSON(a json.RawMessage, aPresent bool, b json.RawMessage, bPresent bool) bool {
	if aPresent != bPresent {
		return false
	}
	if !aPresent {
		return true
	}
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) == nil && json.Compact(&cb, b) == nil {
		return bytes.Equal(ca.Bytes(), cb.Bytes())
	}
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

func resolveSetupModelSelection(provider, choice string, shown []llm.Model) ([]string, error) {
	items := store.CommaList(choice)
	if len(items) == 0 {
		return nil, errors.New("model ID is required")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if len(shown) > 0 {
			base, noThink := strings.CutSuffix(item, ":nothink")
			if idx, convErr := strconv.Atoi(base); convErr == nil && idx >= 1 && idx <= len(shown) {
				id := provider + ":" + shown[idx-1].ID
				if noThink && !strings.HasSuffix(id, ":nothink") {
					id += ":nothink"
				}
				out = append(out, id)
				continue
			}
		}
		qualified, err := qualifySetupModels(provider, item)
		if err != nil {
			return nil, err
		}
		out = append(out, qualified...)
	}
	return out, nil
}

func qualifySetupModels(provider, raw string) ([]string, error) {
	items := store.CommaList(raw)
	if len(items) == 0 {
		return nil, errors.New("model ID is required")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		base := strings.TrimSuffix(item, ":nothink")
		if prefix, rest, ok := strings.Cut(base, ":"); ok {
			if _, known := llm.Providers[prefix]; known {
				if rest == "" {
					return nil, fmt.Errorf("invalid model ID %q: missing model name after %s:", item, prefix)
				}
				out = append(out, item)
				continue
			}
		}
		out = append(out, provider+":"+item)
	}
	return out, nil
}

var llmHTTPStatusPattern = regexp.MustCompile(`^llm [a-z0-9_-]+ HTTP ([1-5][0-9]{2}):`)

func summarizeProbeFailure(raw string) string {
	// Never echo upstream response bodies or URL query/credentials in setup output.
	msg := strings.TrimSpace(raw)
	if m := llmHTTPStatusPattern.FindStringSubmatch(msg); m != nil {
		return "HTTP " + m[1]
	}
	if strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "timeout") {
		return "request timed out"
	}
	if strings.Contains(msg, "connection refused") {
		return "connection refused"
	}
	return "endpoint request failed (run `next-prompt probe` for diagnostics)"
}

func prioritizeSetupModels(items []llm.Model, limit int) []llm.Model {
	if len(items) == 0 {
		return nil
	}
	score := func(m llm.Model) int {
		id := strings.ToLower(m.ID)
		switch {
		case strings.HasPrefix(id, "auto/"):
			return 0
		case strings.Contains(id, "flash") || strings.Contains(id, "haiku") || strings.Contains(id, "mini") || strings.Contains(id, "fast"):
			return 1
		default:
			return 2
		}
	}
	ranked := slices.Clone(items)
	slices.SortStableFunc(ranked, func(a, b llm.Model) int {
		if sa, sb := score(a), score(b); sa != sb {
			return sa - sb
		}
		return strings.Compare(a.ID, b.ID)
	})
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked
}

func setup(a store.App, opts setupOptions) error {
	interactive := platform.IsTerminal(os.Stdin) && !opts.apiKeyStdin
	return runSetup(a, opts, os.Stdin, os.Stdout, interactive)
}

func summarizeSetupProbeFailure(model string, rec store.Record) string {
	reason := engine.ProbeFailureReason(rec)
	if reason == "" {
		return ""
	}
	if rec["text"] == nil {
		if rawErr := store.Str(rec["error"]); rawErr != "" {
			return summarizeProbeFailure(strings.TrimPrefix(rawErr, model+": "))
		}
	}
	return reason
}

func resolveSetupCredentialFlags(opts *setupOptions, reader *bufio.Reader) (explicitChoice bool, forceNonInteractive bool, err error) {
	keySources := 0
	if opts.apiKey != "" {
		keySources++
	}
	if opts.apiKeyEnv != "" {
		keySources++
	}
	if opts.apiKeyStdin {
		keySources++
	}
	if opts.clearAPIKey {
		keySources++
	}
	if keySources > 1 {
		return false, false, errors.New("specify at most one of --api-key, --api-key-env, --api-key-stdin, or --clear-api-key")
	}
	explicitChoice = keySources == 1
	if opts.apiKeyStdin {
		key, err := readBoundedLine(reader, maxSetupSecretBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return false, false, errors.New("--api-key-stdin received empty input")
			}
			return false, false, fmt.Errorf("read --api-key-stdin: %w", err)
		}
		if key == "" {
			return false, false, errors.New("--api-key-stdin received empty input")
		}
		opts.apiKey = key
		forceNonInteractive = true
	} else if opts.apiKeyEnv != "" {
		key := strings.TrimSpace(os.Getenv(opts.apiKeyEnv))
		if key == "" {
			return false, false, fmt.Errorf("environment variable %s is empty or unset", opts.apiKeyEnv)
		}
		opts.apiKey = key
	}
	return explicitChoice, forceNonInteractive, nil
}

func selectSetupProvider(opts setupOptions, cfg store.Configuration, out io.Writer, promptLine func(string, string) (string, error), interactive bool) (string, llm.Provider, []llm.Model, error) {
	provider := strings.ToLower(store.Trim(opts.provider))
	var preloadedMagpie []llm.Model
	if provider == "" {
		if !interactive {
			return "", llm.Provider{}, nil, errors.New("--provider is required in non-interactive mode (e.g. --provider magpie or --provider custom)")
		}
		magpieURL, magpieModels := engine.ProbeMagpieQuick(cfg)
		preloadedMagpie = magpieModels
		fmt.Fprintln(out, "Select a model provider:")
		defaultIdx := "2"
		if len(magpieModels) > 0 {
			defaultIdx = "1"
		}
		for i, name := range setupProviderOrder {
			note := ""
			switch name {
			case "magpie":
				if len(magpieModels) > 0 {
					note = fmt.Sprintf("detected: %d models at %s", len(magpieModels), magpieURL)
				} else {
					note = fmt.Sprintf("local gateway, default %s", magpieURL)
				}
			case "custom":
				note = "any OpenAI / Anthropic / Gemini-compatible endpoint"
			case "ollama":
				note = "local Ollama (" + llm.Providers["ollama"].BaseURL + ")"
			default:
				if envName, _ := engine.DetectEnvAPIKey(name); envName != "" {
					note = envName + " detected"
				} else {
					note = llm.Providers[name].BaseURL
				}
			}
			fmt.Fprintf(out, "  %2d) %-11s %s\n", i+1, name, note)
		}
		choice, err := promptLine("Provider number or name", defaultIdx)
		if err != nil {
			return "", llm.Provider{}, nil, err
		}
		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(setupProviderOrder) {
			provider = setupProviderOrder[idx-1]
		} else {
			provider = strings.ToLower(choice)
		}
	}
	providerDef, ok := llm.Providers[provider]
	if !ok {
		return "", llm.Provider{}, nil, fmt.Errorf("unknown provider %q (supported: %s)", provider, strings.Join(setupProviderOrder, ", "))
	}
	return provider, providerDef, preloadedMagpie, nil
}

func configureSetupEndpoint(provider string, providerDef llm.Provider, opts setupOptions, entry *engine.ProviderConfig, prevEffectiveURL string, promptLine func(string, string) (string, error), interactive bool) (string, error) {
	if opts.baseURL != "" {
		entry.BaseURL = store.Trim(opts.baseURL)
	}
	if opts.protocol != "" {
		entry.Protocol = llm.Protocol(strings.ToLower(store.Trim(opts.protocol)))
	}
	if opts.dualAuthSet {
		entry.DualAuth = opts.dualAuth
	}

	if provider == "custom" {
		if entry.BaseURL == "" {
			if !interactive {
				return "", errors.New("--base-url is required for --provider custom")
			}
			val, err := promptLine("Base URL (e.g. https://api.example.com/v1)", "")
			if err != nil {
				return "", err
			}
			entry.BaseURL = val
		}
		if err := engine.ValidateBaseURL(entry.BaseURL); err != nil {
			return "", err
		}
		if entry.Protocol == "" {
			if !interactive {
				return "", errors.New("--protocol is required for --provider custom (chat, messages, responses, or gemini)")
			}
			val, err := promptLine("Protocol (chat / messages / responses / gemini)", string(llm.Chat))
			if err != nil {
				return "", err
			}
			entry.Protocol = llm.Protocol(strings.ToLower(val))
		}
		if !engine.ValidProtocol(entry.Protocol) {
			return "", fmt.Errorf("invalid protocol %q (expected chat, messages, responses, or gemini)", entry.Protocol)
		}
	} else {
		if entry.Protocol != "" && !engine.ValidProtocol(entry.Protocol) {
			return "", fmt.Errorf("invalid protocol %q (expected chat, messages, responses, or gemini)", entry.Protocol)
		}
		if entry.BaseURL != "" {
			if err := engine.ValidateBaseURL(entry.BaseURL); err != nil {
				return "", err
			}
		}
		if interactive && opts.baseURL == "" {
			defURL := prevEffectiveURL
			val, err := promptLine("Base URL", engine.SanitizeBaseURL(defURL))
			if err != nil {
				return "", err
			}
			if val != "" && val != engine.SanitizeBaseURL(defURL) {
				if err := engine.ValidateBaseURL(val); err != nil {
					return "", err
				}
				if val == providerDef.BaseURL && (providerDef.BaseURLEnv == "" || os.Getenv(providerDef.BaseURLEnv) == "") {
					entry.BaseURL = ""
				} else {
					entry.BaseURL = val
				}
			}
		}
	}

	// Validate the effective base URL (including environment-provided overrides) before any request.
	newEffectiveURL := effectiveBaseURL(provider, *entry)
	if newEffectiveURL != "" {
		if err := engine.ValidateBaseURL(newEffectiveURL); err != nil {
			return "", err
		}
	}
	return newEffectiveURL, nil
}

func promptDualAuth(entry *engine.ProviderConfig, promptLine func(string, string) (string, error)) error {
	defDual := "n"
	if entry.DualAuth {
		defDual = "y"
	}
	ans, err := promptLine("Send both Authorization and x-api-key headers? (y/n)", defDual)
	if err != nil {
		return err
	}
	entry.DualAuth = strings.HasPrefix(strings.ToLower(ans), "y")
	return nil
}

func configureSetupCredentials(provider string, providerDef llm.Provider, opts setupOptions, entry *engine.ProviderConfig, originChanged, explicitCredChoice, interactive bool, newEffectiveURL string, in io.Reader, reader *bufio.Reader, out io.Writer, promptLine func(string, string) (string, error)) error {
	if originChanged {
		entry.APIKey = ""
	}
	if opts.clearAPIKey {
		entry.APIKey = ""
	} else if opts.apiKey != "" {
		entry.APIKey = opts.apiKey
	}

	// Enforce explicit credential selection when the origin changed.
	if originChanged && !explicitCredChoice && !interactive {
		return errors.New("base URL origin changed; specify --api-key-stdin, --api-key-env, --api-key, or --clear-api-key")
	}

	if interactive && !explicitCredChoice {
		switch {
		case originChanged:
			val, err := readSecretPrompt(in, reader, out, "Origin changed — enter API key for new host, or type 'none'", "")
			if err != nil {
				return err
			}
			switch {
			case val == "":
				return errors.New("base URL origin changed; enter an API key or type 'none' to proceed without a saved key")
			case strings.EqualFold(val, "none") || strings.EqualFold(val, "clear"):
				entry.APIKey = ""
			default:
				entry.APIKey = val
			}
			if provider == "custom" && !opts.dualAuthSet {
				if err := promptDualAuth(entry, promptLine); err != nil {
					return err
				}
			}
		case provider == "custom":
			hint := "blank for none"
			if entry.APIKey != "" {
				hint = "Enter to keep existing, 'clear' to remove"
			}
			val, err := readSecretPrompt(in, reader, out, "API key", hint)
			if err != nil {
				return err
			}
			switch {
			case strings.EqualFold(val, "clear"):
				entry.APIKey = ""
			case val != "":
				entry.APIKey = val
			}
			if !opts.dualAuthSet {
				if err := promptDualAuth(entry, promptLine); err != nil {
					return err
				}
			}
		case provider == "magpie":
			hint := "Enter for default"
			if entry.APIKey != "" {
				hint = "Enter to keep existing, 'clear' to reset default"
			}
			val, err := readSecretPrompt(in, reader, out, "API key", hint)
			if err != nil {
				return err
			}
			switch {
			case strings.EqualFold(val, "clear"):
				entry.APIKey = ""
			case val != "":
				entry.APIKey = val
			}
		case provider != "ollama":
			envName, envVal := engine.DetectEnvAPIKey(provider)
			hint := "Enter to skip"
			switch {
			case entry.APIKey != "":
				hint = "Enter to keep existing, 'clear' to remove"
			case envName != "" && engine.SameOrigin(newEffectiveURL, providerDef.BaseURL):
				hint = "Enter to import " + envName
			}
			val, err := readSecretPrompt(in, reader, out, "API key (saved to owner-only config.json)", hint)
			if err != nil {
				return err
			}
			switch {
			case strings.EqualFold(val, "clear"):
				entry.APIKey = ""
			case val != "":
				entry.APIKey = val
			case entry.APIKey == "" && envName != "" && envVal != "" && engine.SameOrigin(newEffectiveURL, providerDef.BaseURL):
				entry.APIKey = envVal
			}
		}
	}

	// Bind saved credentials for built-in providers to the approved endpoint URL so a later
	// *_BASE_URL override cannot redirect the saved key across origins (and a key approved
	// for an env-overridden origin is not sent to the built-in default when env is unset).
	if provider != "custom" && entry.APIKey != "" && entry.BaseURL == "" && newEffectiveURL != "" {
		entry.BaseURL = newEffectiveURL
	}

	// Refuse to silently forward any built-in provider's ambient env key (including OLLAMA_API_KEY)
	// to a foreign origin.
	return checkAmbientKeyOrigin(provider, entry.APIKey, newEffectiveURL)
}

func selectSetupModels(provider string, opts setupOptions, entry engine.ProviderConfig, candidateCfg store.Configuration, preloadedMagpie []llm.Model, out io.Writer, promptLine func(string, string) (string, error), interactive bool) ([]string, error) {
	modelSpec := store.Trim(opts.model)
	var models []string
	if modelSpec == "" {
		if !interactive {
			return nil, errors.New("--model is required in non-interactive mode (e.g. --model deepseek/deepseek-flash:nothink)")
		}
		var offered []llm.Model
		if provider == "magpie" && entry.Empty() && len(preloadedMagpie) > 0 {
			offered = preloadedMagpie
		} else {
			target, err := engine.ProviderTarget(provider, candidateCfg)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			target.ConnectTimeout = 5 * time.Second
			items, listErr := llm.Models(ctx, target)
			cancel()
			if listErr != nil {
				fmt.Fprintf(out, "Could not list models from endpoint (%s); enter a model ID manually.\n", summarizeProbeFailure(listErr.Error()))
			} else {
				offered = items
			}
		}
		shown := prioritizeSetupModels(offered, 15)
		defaultChoice := ""
		if len(shown) > 0 {
			fmt.Fprintf(out, "\nAvailable models (%d shown of %d):\n", len(shown), len(offered))
			for i, m := range shown {
				label := m.ID
				if m.DisplayName != "" && m.DisplayName != m.ID {
					label += "  (" + m.DisplayName + ")"
				}
				fmt.Fprintf(out, "  %2d) %s\n", i+1, label)
			}
			defaultChoice = "1"
			fmt.Fprintln(out, "Tip: append :nothink to skip reasoning for lower latency, or separate fallbacks with commas.")
		}
		choice, err := promptLine("Model number or ID", defaultChoice)
		if err != nil {
			return nil, err
		}
		var selErr error
		models, selErr = resolveSetupModelSelection(provider, choice, shown)
		if selErr != nil {
			return nil, selErr
		}
	} else {
		var qualErr error
		models, qualErr = qualifySetupModels(provider, modelSpec)
		if qualErr != nil {
			return nil, qualErr
		}
	}
	for _, id := range models {
		target, err := engine.ConfiguredTarget(id, candidateCfg)
		if err != nil {
			return nil, err
		}
		mp := target.Provider
		mpEntry, _, err := engine.LoadProviderEntry(mp, candidateCfg)
		if err != nil {
			return nil, err
		}
		effURL := effectiveBaseURL(mp, mpEntry)
		if effURL != "" {
			if err := engine.ValidateBaseURL(effURL); err != nil {
				return nil, err
			}
		}
		if err := checkAmbientKeyOrigin(mp, target.APIKey, effURL); err != nil {
			return nil, err
		}
		if _, _, _, err := llm.Resolve(target); err != nil {
			return nil, err
		}
	}
	return models, nil
}

func runSetupProbe(model string, candidateCfg store.Configuration, opts setupOptions, out io.Writer, promptLine func(string, string) (string, error), interactive bool) error {
	if opts.noProbe {
		return nil
	}
	fmt.Fprintf(out, "Probing %s...\n", model)
	rec := engine.Predict(context.Background(), engine.ProbePrompt, "", []string{model}, candidateCfg, 25*time.Second, 1)
	if errMsg := summarizeSetupProbeFailure(model, rec); errMsg != "" {
		if opts.force {
			fmt.Fprintf(out, "Probe failed (%s); saving anyway because --force is set.\n", errMsg)
		} else if interactive {
			fmt.Fprintf(out, "Probe failed: %s\n", errMsg)
			ans, pErr := promptLine("Save configuration anyway? (y/n)", "n")
			if pErr != nil {
				return pErr
			}
			if !strings.HasPrefix(strings.ToLower(ans), "y") {
				return fmt.Errorf("setup cancelled after failed probe: %s", errMsg)
			}
		} else {
			return fmt.Errorf("probe failed for %s: %s (pass --no-probe to skip or --force to save anyway)", model, errMsg)
		}
		return nil
	}
	usage, _ := rec["usage"].(llm.Usage)
	fmt.Fprintf(out, "Probe OK (%dms, %d out-tok)\n", rec["ms"], usage.OutputTokens)
	return nil
}

func runSetup(a store.App, opts setupOptions, in io.Reader, out io.Writer, interactive bool) error {
	reader := bufio.NewReader(in)
	explicitCredChoice, forceNonInteractive, err := resolveSetupCredentialFlags(&opts, reader)
	if err != nil {
		return err
	}
	if forceNonInteractive {
		interactive = false
	}

	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}

	promptLine := func(label, fallback string) (string, error) {
		if fallback != "" {
			fmt.Fprintf(out, "%s [%s]: ", label, fallback)
		} else {
			fmt.Fprintf(out, "%s: ", label)
		}
		val, err := readBoundedLine(reader, maxSetupSecretBytes)
		if err != nil {
			return "", err
		}
		if val == "" {
			return fallback, nil
		}
		return val, nil
	}

	// 1. Choose provider.
	provider, providerDef, preloadedMagpie, err := selectSetupProvider(opts, cfg, out, promptLine, interactive)
	if err != nil {
		return err
	}

	// Snapshot the selected provider and model config for CAS conflict detection on save.
	initialEntry, initialPresent, err := engine.LoadProviderEntry(provider, cfg)
	if err != nil {
		return err
	}
	initialModelRaw, initialModelPresent := cfg["model"]
	initialModelRaw = bytes.Clone(initialModelRaw)
	prevEffectiveURL := effectiveBaseURL(provider, initialEntry)
	prevKeyOriginURL := initialEntry.BaseURL
	if prevKeyOriginURL == "" {
		prevKeyOriginURL = providerDef.BaseURL
	}
	entry := initialEntry

	// 2. Resolve endpoint/protocol first so origin changes are detected before credentials.
	newEffectiveURL, err := configureSetupEndpoint(provider, providerDef, opts, &entry, prevEffectiveURL, promptLine, interactive)
	if err != nil {
		return err
	}
	keyOriginChanged := initialEntry.APIKey != "" && prevKeyOriginURL != "" && newEffectiveURL != "" && !engine.SameOrigin(prevKeyOriginURL, newEffectiveURL)
	originChanged := (prevEffectiveURL != "" && newEffectiveURL != "" && !engine.SameOrigin(prevEffectiveURL, newEffectiveURL)) || keyOriginChanged
	if err := configureSetupCredentials(provider, providerDef, opts, &entry, originChanged, explicitCredChoice, interactive, newEffectiveURL, in, reader, out, promptLine); err != nil {
		return err
	}

	// Build candidate configuration in memory without touching disk yet.
	candidateCfg := make(store.Configuration, len(cfg)+2)
	for k, v := range cfg {
		candidateCfg[k] = v
	}
	if err := applyProviderToConfig(candidateCfg, provider, entry); err != nil {
		return err
	}

	// 3. Choose and validate model(s).
	models, err := selectSetupModels(provider, opts, entry, candidateCfg, preloadedMagpie, out, promptLine, interactive)
	if err != nil {
		return err
	}
	rawModel, err := json.Marshal(models)
	if err != nil {
		return err
	}
	candidateCfg["model"] = rawModel

	// 4. Optional live 1-shot test prediction before persisting.
	if err := runSetupProbe(models[0], candidateCfg, opts, out, promptLine, interactive); err != nil {
		return err
	}

	// 5. Merge only the selected provider into the latest config.json under lock with CAS.
	err = a.MutateConfig(func(latest store.Configuration) error {
		curEntry, curPresent, err := engine.LoadProviderEntry(provider, latest)
		if err != nil {
			return err
		}
		if curPresent != initialPresent || curEntry != initialEntry {
			return fmt.Errorf("concurrent edit to provider %q detected; rerun setup", provider)
		}
		curModelRaw, curModelPresent := latest["model"]
		if !sameRawJSON(initialModelRaw, initialModelPresent, curModelRaw, curModelPresent) {
			return errors.New("concurrent edit to model configuration detected; rerun setup")
		}
		rawModels, err := json.Marshal(models)
		if err != nil {
			return err
		}
		latest["model"] = rawModels
		return applyProviderToConfig(latest, provider, entry)
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "Saved configuration to %s\n", a.Path("config.json"))
	fmt.Fprintf(out, "  provider: %s\n", describeProviderTarget(provider, candidateCfg))
	fmt.Fprintf(out, "  model:    %s\n", strings.Join(models, ", "))

	if opts.install {
		return install.Install(a, "", false)
	}
	if interactive {
		ans, err := promptLine("Install host hooks and runtime adapters now? (y/n)", "y")
		if err == nil && strings.HasPrefix(strings.ToLower(ans), "y") {
			return install.Install(a, "", false)
		}
	}
	return nil
}

func describeProviderTarget(provider string, cfg store.Configuration) string {
	target, err := engine.ProviderTarget(provider, cfg)
	if err != nil {
		return provider + " (incomplete: " + err.Error() + ")"
	}
	def := llm.Providers[provider]
	proto := target.Protocol
	if proto == "" {
		proto = def.Protocol
	}
	baseURL := engine.EffectiveTargetBaseURL(provider, target.BaseURL)
	keyState := "none"
	switch {
	case target.APIKey != "":
		keyState = "config"
	default:
		if envName, _ := engine.DetectEnvAPIKey(provider); envName != "" && (target.BaseURL == "" || engine.SameOrigin(baseURL, def.BaseURL)) {
			keyState = "env:" + envName
		} else if def.DefaultAPIKey != "" {
			keyState = "default"
		}
	}
	parts := []string{string(proto)}
	if baseURL != "" {
		parts = append(parts, engine.SanitizeBaseURL(baseURL))
	}
	parts = append(parts, "key="+keyState)
	if target.DualAuth {
		parts = append(parts, "dual-auth")
	}
	return fmt.Sprintf("%s (%s)", provider, strings.Join(parts, ", "))
}
