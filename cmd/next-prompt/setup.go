package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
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

func validProtocol(proto llm.Protocol) bool {
	switch proto {
	case llm.Chat, llm.Messages, llm.Responses, llm.Gemini:
		return true
	default:
		return false
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("invalid base URL (expected http:// or https:// without embedded credentials, query string, or fragment)")
	}
	return nil
}

func sanitizeBaseURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func normalizedOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else if scheme == "http" {
			port = "80"
		}
	}
	return scheme + "://" + host + ":" + port
}

func sameOrigin(a, b string) bool {
	oa, ob := normalizedOrigin(a), normalizedOrigin(b)
	return oa != "" && oa == ob
}

func effectiveBaseURL(provider string, entry providerConfig) string {
	if entry.BaseURL != "" {
		return entry.BaseURL
	}
	def := llm.Providers[provider]
	if def.BaseURLEnv != "" {
		if v := os.Getenv(def.BaseURLEnv); v != "" {
			if provider == "ollama" && !strings.Contains(v, "://") {
				return "http://" + v
			}
			return v
		}
	}
	return def.BaseURL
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

func qualifySetupModels(provider, raw string) ([]string, error) {
	items := commaList(raw)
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

func detectEnvAPIKey(provider string) (envName, value string) {
	def, ok := llm.Providers[provider]
	if !ok {
		return "", ""
	}
	for _, name := range def.APIKeyEnv {
		if v := os.Getenv(name); v != "" {
			return name, v
		}
	}
	return "", ""
}

func probeMagpieQuick(cfg configuration) (string, []llm.Model) {
	target, err := providerTarget("magpie", cfg)
	if err != nil {
		return "", nil
	}
	defURL := llm.Providers["magpie"].BaseURL
	baseURL := target.BaseURL
	if baseURL == "" {
		baseURL = stringOr(os.Getenv("MAGPIE_BASE_URL"), defURL)
	}
	if err := validateBaseURL(baseURL); err != nil {
		return sanitizeBaseURL(baseURL), nil
	}
	// Never auto-probe a foreign origin when URL came from env or when MAGPIE_API_KEY would be forwarded.
	if !sameOrigin(baseURL, defURL) {
		if target.BaseURL == "" {
			return sanitizeBaseURL(baseURL), nil
		}
		if target.APIKey == "" {
			if envName, _ := detectEnvAPIKey("magpie"); envName != "" {
				return sanitizeBaseURL(baseURL), nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	target.ConnectTimeout = 800 * time.Millisecond
	items, err := llm.Models(ctx, target)
	if err != nil {
		return sanitizeBaseURL(baseURL), nil
	}
	return sanitizeBaseURL(baseURL), items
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

func (a app) setup(opts setupOptions) error {
	interactive := isTerminal(os.Stdin) && !opts.apiKeyStdin
	return a.runSetup(opts, os.Stdin, os.Stdout, interactive)
}

func (a app) runSetup(opts setupOptions, in io.Reader, out io.Writer, interactive bool) error {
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
		return errors.New("specify at most one of --api-key, --api-key-env, --api-key-stdin, or --clear-api-key")
	}

	reader := bufio.NewReader(in)
	explicitCredChoice := keySources == 1
	if opts.apiKeyStdin {
		key, err := readBoundedLine(reader, maxSetupSecretBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("--api-key-stdin received empty input")
			}
			return fmt.Errorf("read --api-key-stdin: %w", err)
		}
		if key == "" {
			return errors.New("--api-key-stdin received empty input")
		}
		opts.apiKey = key
		interactive = false
	} else if opts.apiKeyEnv != "" {
		key := strings.TrimSpace(os.Getenv(opts.apiKeyEnv))
		if key == "" {
			return fmt.Errorf("environment variable %s is empty or unset", opts.apiKeyEnv)
		}
		opts.apiKey = key
	}

	cfg, err := a.loadConfig()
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
	provider := strings.ToLower(trim(opts.provider))
	var preloadedMagpie []llm.Model
	if provider == "" {
		if !interactive {
			return errors.New("--provider is required in non-interactive mode (e.g. --provider magpie or --provider custom)")
		}
		magpieURL, magpieModels := probeMagpieQuick(cfg)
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
				if envName, _ := detectEnvAPIKey(name); envName != "" {
					note = envName + " detected"
				} else {
					note = llm.Providers[name].BaseURL
				}
			}
			fmt.Fprintf(out, "  %2d) %-11s %s\n", i+1, name, note)
		}
		choice, err := promptLine("Provider number or name", defaultIdx)
		if err != nil {
			return err
		}
		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(setupProviderOrder) {
			provider = setupProviderOrder[idx-1]
		} else {
			provider = strings.ToLower(choice)
		}
	}
	providerDef, ok := llm.Providers[provider]
	if !ok {
		return fmt.Errorf("unknown provider %q (supported: %s)", provider, strings.Join(setupProviderOrder, ", "))
	}

	// Snapshot the selected provider's existing config for CAS conflict detection on save.
	initialEntry, initialPresent, err := loadProviderEntry(provider, cfg)
	if err != nil {
		return err
	}
	prevEffectiveURL := effectiveBaseURL(provider, initialEntry)
	entry := initialEntry

	// 2. Resolve endpoint and protocol first so origin changes are detected before credentials.
	if opts.baseURL != "" {
		entry.BaseURL = trim(opts.baseURL)
	}
	if opts.protocol != "" {
		entry.Protocol = llm.Protocol(strings.ToLower(trim(opts.protocol)))
	}
	if opts.dualAuthSet {
		entry.DualAuth = opts.dualAuth
	}

	if provider == "custom" {
		if entry.BaseURL == "" {
			if !interactive {
				return errors.New("--base-url is required for --provider custom")
			}
			val, err := promptLine("Base URL (e.g. https://api.example.com/v1)", "")
			if err != nil {
				return err
			}
			entry.BaseURL = val
		}
		if err := validateBaseURL(entry.BaseURL); err != nil {
			return err
		}
		if entry.Protocol == "" {
			if !interactive {
				return errors.New("--protocol is required for --provider custom (chat, messages, responses, or gemini)")
			}
			val, err := promptLine("Protocol (chat / messages / responses / gemini)", string(llm.Chat))
			if err != nil {
				return err
			}
			entry.Protocol = llm.Protocol(strings.ToLower(val))
		}
		if !validProtocol(entry.Protocol) {
			return fmt.Errorf("invalid protocol %q (expected chat, messages, responses, or gemini)", entry.Protocol)
		}
	} else {
		if entry.Protocol != "" && !validProtocol(entry.Protocol) {
			return fmt.Errorf("invalid protocol %q (expected chat, messages, responses, or gemini)", entry.Protocol)
		}
		if entry.BaseURL != "" {
			if err := validateBaseURL(entry.BaseURL); err != nil {
				return err
			}
		}
		if interactive && opts.baseURL == "" {
			defURL := prevEffectiveURL
			val, err := promptLine("Base URL", sanitizeBaseURL(defURL))
			if err != nil {
				return err
			}
			if val != "" && val != sanitizeBaseURL(defURL) {
				if err := validateBaseURL(val); err != nil {
					return err
				}
				if val == providerDef.BaseURL {
					entry.BaseURL = ""
				} else {
					entry.BaseURL = val
				}
			}
		}
	}

	// Validate the effective base URL (including environment-provided overrides) before any request.
	newEffectiveURL := effectiveBaseURL(provider, entry)
	if newEffectiveURL != "" {
		if err := validateBaseURL(newEffectiveURL); err != nil {
			return err
		}
	}

	// Detect origin changes to avoid silently forwarding a saved or ambient key to a new host.
	originChanged := prevEffectiveURL != "" && newEffectiveURL != "" && !sameOrigin(prevEffectiveURL, newEffectiveURL)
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
		if originChanged {
			// Require explicit credential choice when switching to a different origin interactively.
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
				defDual := "n"
				if entry.DualAuth {
					defDual = "y"
				}
				ans, err := promptLine("Send both Authorization and x-api-key headers? (y/n)", defDual)
				if err != nil {
					return err
				}
				entry.DualAuth = strings.HasPrefix(strings.ToLower(ans), "y")
			}
		} else if provider == "custom" {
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
				defDual := "n"
				if entry.DualAuth {
					defDual = "y"
				}
				val, err := promptLine("Send both Authorization and x-api-key headers? (y/n)", defDual)
				if err != nil {
					return err
				}
				entry.DualAuth = strings.HasPrefix(strings.ToLower(val), "y")
			}
		} else if provider != "ollama" {
			envName, envVal := detectEnvAPIKey(provider)
			if provider == "magpie" {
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
			} else {
				hint := "Enter to skip"
				switch {
				case entry.APIKey != "":
					hint = "Enter to keep existing, 'clear' to remove"
				case envName != "" && sameOrigin(newEffectiveURL, providerDef.BaseURL):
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
				case entry.APIKey == "" && envName != "" && envVal != "" && sameOrigin(newEffectiveURL, providerDef.BaseURL):
					entry.APIKey = envVal
				}
			}
		}
	}

	// Refuse to silently forward any built-in provider's ambient env key (including OLLAMA_API_KEY)
	// to a foreign origin.
	if provider != "custom" && entry.APIKey == "" &&
		providerDef.BaseURL != "" && newEffectiveURL != "" && !sameOrigin(newEffectiveURL, providerDef.BaseURL) {
		if envName, _ := detectEnvAPIKey(provider); envName != "" {
			return fmt.Errorf("refusing to send ambient %s to a different origin (%s); pass --api-key-stdin, --api-key-env, or use --provider custom",
				envName, sanitizeBaseURL(newEffectiveURL))
		}
	}

	// Build candidate configuration in memory without touching disk yet.
	candidateCfg := make(configuration, len(cfg)+2)
	for k, v := range cfg {
		candidateCfg[k] = v
	}
	candidateProviders, err := loadRawProviderConfigs(cfg)
	if err != nil {
		// Unrelated corrupt providers map shouldn't block legacy custom setup.
		if provider != "custom" {
			return err
		}
		candidateProviders = nil
	}
	mergedProviders := make(map[string]json.RawMessage, len(candidateProviders)+1)
	for k, v := range candidateProviders {
		mergedProviders[k] = v
	}
	if provider == "custom" {
		rawCustom, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		candidateCfg["custom"] = rawCustom
		delete(mergedProviders, "custom")
	} else if entry.empty() {
		delete(mergedProviders, provider)
	} else {
		rawEntry, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		mergedProviders[provider] = rawEntry
	}
	if len(mergedProviders) > 0 {
		rawProviders, err := json.Marshal(mergedProviders)
		if err != nil {
			return err
		}
		candidateCfg["providers"] = rawProviders
	} else {
		delete(candidateCfg, "providers")
	}

	// 3. Choose model(s).
	modelSpec := trim(opts.model)
	if modelSpec == "" {
		if !interactive {
			return errors.New("--model is required in non-interactive mode (e.g. --model deepseek/deepseek-flash:nothink)")
		}
		var offered []llm.Model
		if provider == "magpie" && entry.empty() && len(preloadedMagpie) > 0 {
			offered = preloadedMagpie
		} else {
			target, err := providerTarget(provider, candidateCfg)
			if err != nil {
				return err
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
			return err
		}
		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(shown) {
			modelSpec = shown[idx-1].ID
		} else {
			modelSpec = choice
		}
	}
	models, err := qualifySetupModels(provider, modelSpec)
	if err != nil {
		return err
	}
	rawModel, err := json.Marshal(models)
	if err != nil {
		return err
	}
	candidateCfg["model"] = rawModel

	for _, id := range models {
		target, err := configuredTarget(id, candidateCfg)
		if err != nil {
			return err
		}
		mp := target.Provider
		mpEntry, _, err := loadProviderEntry(mp, candidateCfg)
		if err != nil {
			return err
		}
		effURL := effectiveBaseURL(mp, mpEntry)
		if effURL != "" {
			if err := validateBaseURL(effURL); err != nil {
				return err
			}
		}
		if mpDef, ok := llm.Providers[mp]; ok && mp != "custom" && target.APIKey == "" &&
			mpDef.BaseURL != "" && effURL != "" && !sameOrigin(effURL, mpDef.BaseURL) {
			if envName, _ := detectEnvAPIKey(mp); envName != "" {
				return fmt.Errorf("refusing to send ambient %s to a different origin (%s); pass --api-key-stdin, --api-key-env, or use --provider custom",
					envName, sanitizeBaseURL(effURL))
			}
		}
	}

	// 4. Optional live 1-shot test prediction before persisting.
	if !opts.noProbe {
		fmt.Fprintf(out, "Probing %s...\n", models[0])
		rec := predict(context.Background(), probePrompt, "", []string{models[0]}, candidateCfg, 25*time.Second, 1)
		if rec["text"] == nil {
			errMsg := summarizeProbeFailure(strings.TrimPrefix(str(rec["error"]), models[0]+": "))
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
				return fmt.Errorf("probe failed for %s: %s (pass --no-probe to skip or --force to save anyway)", models[0], errMsg)
			}
		} else {
			usage, _ := rec["usage"].(llm.Usage)
			fmt.Fprintf(out, "Probe OK (%dms, %d out-tok)\n", rec["ms"], usage.OutputTokens)
		}
	}

	// 5. Merge only the selected provider into the latest config.json under lock with CAS.
	err = a.mutateConfig(func(latest configuration) error {
		curEntry, curPresent, err := loadProviderEntry(provider, latest)
		if err != nil {
			return err
		}
		if curPresent != initialPresent || curEntry != initialEntry {
			return fmt.Errorf("concurrent edit to provider %q detected; rerun setup", provider)
		}
		rawModels, err := json.Marshal(models)
		if err != nil {
			return err
		}
		latest["model"] = rawModels

		latestProviders, provErr := loadRawProviderConfigs(latest)
		if provErr != nil && provider != "custom" {
			return provErr
		}
		if latestProviders == nil {
			latestProviders = make(map[string]json.RawMessage)
		}
		if provider == "custom" {
			rawCustom, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			latest["custom"] = rawCustom
			if provErr == nil {
				delete(latestProviders, "custom")
				if len(latestProviders) > 0 {
					rawMap, err := json.Marshal(latestProviders)
					if err != nil {
						return err
					}
					latest["providers"] = rawMap
				} else {
					delete(latest, "providers")
				}
			}
		} else {
			if entry.empty() {
				delete(latestProviders, provider)
			} else {
				rawEntry, err := json.Marshal(entry)
				if err != nil {
					return err
				}
				latestProviders[provider] = rawEntry
			}
			if len(latestProviders) > 0 {
				rawMap, err := json.Marshal(latestProviders)
				if err != nil {
					return err
				}
				latest["providers"] = rawMap
			} else {
				delete(latest, "providers")
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "Saved configuration to %s\n", a.path("config.json"))
	fmt.Fprintf(out, "  provider: %s\n", describeProviderTarget(provider, candidateCfg))
	fmt.Fprintf(out, "  model:    %s\n", strings.Join(models, ", "))

	if opts.install {
		return a.install("", false)
	}
	if interactive {
		ans, err := promptLine("Install host hooks and runtime adapters now? (y/n)", "y")
		if err == nil && strings.HasPrefix(strings.ToLower(ans), "y") {
			return a.install("", false)
		}
	}
	return nil
}

func describeProviderTarget(provider string, cfg configuration) string {
	target, err := providerTarget(provider, cfg)
	if err != nil {
		return provider + " (incomplete: " + err.Error() + ")"
	}
	def := llm.Providers[provider]
	proto := target.Protocol
	if proto == "" {
		proto = def.Protocol
	}
	baseURL := target.BaseURL
	if baseURL == "" {
		baseURL = stringOr(os.Getenv(def.BaseURLEnv), def.BaseURL)
	}
	keyState := "none"
	switch {
	case target.APIKey != "":
		keyState = "config"
	default:
		if envName, _ := detectEnvAPIKey(provider); envName != "" {
			keyState = "env:" + envName
		} else if def.DefaultAPIKey != "" {
			keyState = "default"
		}
	}
	parts := []string{string(proto)}
	if baseURL != "" {
		parts = append(parts, sanitizeBaseURL(baseURL))
	}
	parts = append(parts, "key="+keyState)
	if target.DualAuth {
		parts = append(parts, "dual-auth")
	}
	return fmt.Sprintf("%s (%s)", provider, strings.Join(parts, ", "))
}
