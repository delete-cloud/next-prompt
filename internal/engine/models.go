package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const ProbePrompt = "<turn>\nUSER: 帮我把 README 里的安装步骤改成 pnpm\n" +
	"AGENT: 已把 README 的安装步骤从 npm 改成 pnpm（3 处）。CI 里还在用 `npm ci`，要不要我顺便也改成 pnpm？\n</turn>\n\n" +
	"Reply with <next>…</next> only."

func modelEndpoint(id string, cfg store.Configuration) (llm.Target, string, error) {
	if id == "" {
		target, err := modelTarget("_")
		target.Model = ""
		return target, "", err
	}
	target, err := ConfiguredTarget(id, cfg)
	if err != nil {
		return target, "", err
	}
	model := strings.TrimSuffix(target.Model, ":nothink")
	if target.Provider == "" {
		target.Provider, model, _ = strings.Cut(model, ":")
	}
	if model == "" {
		return target, "", fmt.Errorf("invalid model ID %q: missing model name", id)
	}
	target.Model = ""
	return target, model, nil
}

// ProbeFailureReason returns a non-empty failure reason when a live probe prediction did not
// produce a usable response (missing/empty text or empty/truncated/error_text filter).
func ProbeFailureReason(rec store.Record) string {
	filter := store.Str(rec["filter"])
	if rec["text"] == nil {
		if msg := store.Str(rec["error"]); msg != "" {
			return msg
		}
		if filter != "" {
			return filter
		}
		return "no response text"
	}
	switch filter {
	case "empty", "truncated", "error_text":
		return "model returned " + filter + " response"
	}
	if store.Str(rec["text"]) == "" {
		if filter != "" {
			return "model returned empty response (" + filter + ")"
		}
		return "model returned empty response"
	}
	return ""
}

func listModels(target llm.Target) ([]llm.Model, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	target.ConnectTimeout = 5 * time.Second
	return llm.Models(ctx, target)
}

func Model(a store.App, key string, options []string) error {
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	if len(options) != 0 {
		value := options[0]
		var ids []string
		if !slices.Contains([]string{"default", "off", "none", ""}, strings.ToLower(store.Trim(value))) {
			ids = store.CommaList(value)
		}
		if err := checkModelIDs(cfg, ids); err != nil {
			return err
		}
		var stored any
		if len(ids) > 0 {
			stored = ids
		}
		if err := a.UpdateConfig(key, stored); err != nil {
			return err
		}
		cfg, err = a.LoadConfig()
		if err != nil {
			return err
		}
	}
	chain := ModelChain(cfg)
	if len(chain) == 0 {
		fmt.Println("model: none")
	} else if len(chain) == 1 {
		fmt.Println("model: " + chain[0])
	} else {
		fmt.Printf("model: %s  (fallbacks: %s)\n", chain[0], strings.Join(chain[1:], ", "))
	}
	var explicitJudge []string
	if value := store.Env("JUDGE"); value != "" {
		explicitJudge = store.CommaList(value)
	} else {
		explicitJudge = configList(cfg["judge"])
	}
	follows := ""
	if len(explicitJudge) == 0 {
		follows = "  (follows the prediction model)"
	}
	fmt.Printf("judge (standard v2): %s%s\n", store.StringOr(strings.Join(JudgeChain(cfg), ", "), "none"), follows)
	return nil
}

func checkModelIDs(cfg store.Configuration, ids []string) error {
	known := make(map[llm.Target][]llm.Model)
	var bad []string
	for _, id := range ids {
		if err := ValidateConfiguredModel(id, cfg); err != nil {
			return err
		}
		target, model, err := modelEndpoint(id, cfg)
		if err != nil {
			return err
		}
		items, checked := known[target]
		if !checked {
			items, err = listModels(target)
			known[target] = items
			if err != nil {
				fmt.Printf("could not list the endpoint's models (%s); ids not checked\n", store.RunePrefix(err.Error(), 120))
				continue
			}
		}
		if items != nil && !slices.ContainsFunc(items, func(item llm.Model) bool { return item.ID == model }) {
			bad = append(bad, id)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("not offered by the endpoint: %s\nrun `next-prompt models` to see what is", strings.Join(bad, ", "))
	}
	return nil
}

func isBareEnvModel(id string) bool {
	if id == "" {
		return true
	}
	name := strings.TrimSuffix(id, ":nothink")
	prefix, _, qualified := strings.Cut(name, ":")
	_, known := llm.Providers[prefix]
	return !qualified || !known
}

func ResolveModelsTarget(provider, primary string, cfg store.Configuration) (llm.Target, error) {
	if provider = strings.ToLower(store.Trim(provider)); provider != "" {
		return ProviderTarget(provider, cfg)
	}
	if primary != "" {
		target, _, err := modelEndpoint(primary, cfg)
		return target, err
	}
	if store.Env("BASE_URL") != "" && store.Env("TOKEN") != "" {
		target, _, err := modelEndpoint("", cfg)
		return target, err
	}
	if target, err := ProviderTarget("custom", cfg); err == nil {
		return target, nil
	}
	if providers, err := LoadRawProviderConfigs(cfg); err == nil && len(providers) == 1 {
		for name := range providers {
			return ProviderTarget(name, cfg)
		}
	}
	if _, items := ProbeMagpieQuick(cfg); len(items) > 0 {
		return ProviderTarget("magpie", cfg)
	}
	return llm.Target{}, fmt.Errorf("no model configured; run `next-prompt setup` or pass `--provider <name>`")
}

// minRedactSecretLen matches internal/llm/redaction_fuzz_test.go's leakWindow so
// short dummy keys (e.g. "k" in tests or "magpie") do not mangle legitimate model IDs.
const minRedactSecretLen = 8

func resolvedSecretForTarget(target llm.Target) string {
	resolved, _, _, err := llm.Resolve(target)
	if err != nil {
		return ""
	}
	key := strings.TrimSpace(resolved.APIKey)
	if len(key) < minRedactSecretLen {
		return ""
	}
	if def, ok := llm.Providers[resolved.Provider]; ok && def.DefaultAPIKey != "" && key == def.DefaultAPIKey {
		return ""
	}
	return key
}

func redactSecretValue(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

func Models(a store.App, options []string, provider string, all bool) error {
	return ModelsWithJSON(a, options, provider, all, false)
}

func ModelsWithJSON(a store.App, options []string, provider string, all, jsonOut bool) error {
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	chain := ModelChain(cfg)
	var primary string
	if len(chain) > 0 {
		primary = chain[0]
	}
	target, err := ResolveModelsTarget(provider, primary, cfg)
	if err != nil {
		return err
	}
	items, err := listModels(target)
	if err != nil {
		return err
	}
	secret := resolvedSecretForTarget(target)
	marks := make(map[string]string)
	for i := len(chain) - 1; i >= 0; i-- {
		t, name, err := modelEndpoint(chain[i], cfg)
		if err == nil && t == target {
			marks[name] = "f"
			if i == 0 {
				marks[name] = "*"
			}
		}
	}
	trimmedProvider := strings.ToLower(store.Trim(provider))
	bareEnv := trimmedProvider == "" && ((primary != "" && isBareEnvModel(primary)) ||
		(primary == "" && store.Env("BASE_URL") != "" && store.Env("TOKEN") != ""))
	displayPrefix := target.Provider
	if bareEnv {
		displayPrefix = ""
	}
	formatDisplayID := func(id string) string {
		if displayPrefix != "" {
			return displayPrefix + ":" + id
		}
		return id
	}
	hasFilter := len(options) > 0 && options[0] != ""
	shown := items
	if hasFilter {
		shown = nil
		search := strings.ToLower(options[0])
		for _, item := range items {
			displayID := formatDisplayID(item.ID)
			if strings.Contains(strings.ToLower(item.ID), search) ||
				strings.Contains(strings.ToLower(displayID), search) ||
				strings.Contains(strings.ToLower(item.DisplayName), search) {
				shown = append(shown, item)
			}
		}
	} else if !all {
		var groups []llm.Model
		for _, item := range items {
			if strings.HasPrefix(item.ID, "auto/") {
				groups = append(groups, item)
			}
		}
		if len(groups) != 0 {
			shown = groups
		}
	}
	if jsonOut {
		type modelItemJSON struct {
			ID          string `json:"id"`
			DisplayID   string `json:"display_id"`
			DisplayName string `json:"display_name"`
			Role        string `json:"role,omitempty"`
		}
		outItems := make([]modelItemJSON, 0, len(shown))
		for _, item := range shown {
			role := ""
			switch marks[item.ID] {
			case "*":
				role = "primary"
			case "f":
				role = "fallback"
			}
			outItems = append(outItems, modelItemJSON{
				ID:          redactSecretValue(item.ID, secret),
				DisplayID:   redactSecretValue(formatDisplayID(item.ID), secret),
				DisplayName: redactSecretValue(item.DisplayName, secret),
				Role:        role,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		return enc.Encode(map[string]any{
			"provider": target.Provider,
			"total":    len(items),
			"models":   outItems,
		})
	}
	for _, item := range shown {
		fmt.Printf("%s %-58s %s\n", store.StringOr(marks[item.ID], " "),
			redactSecretValue(formatDisplayID(item.ID), secret),
			redactSecretValue(item.DisplayName, secret))
	}
	hint := ""
	if !hasFilter && len(shown) < len(items) {
		hint = "  (pass --all to list all models)"
	}
	fmt.Printf("\n%d of %d models.%s  * primary   f fallback\n", len(shown), len(items), hint)
	fmt.Println("`next-prompt probe <id> ...` sends one test prediction to each and times it.")
	fmt.Println("`<id>:nothink` anywhere an id goes asks that model without its reasoning step (faster where it has one).")
	return nil
}

func Probe(a store.App, ids []string, runs int) error {
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		ids = ModelChain(cfg)
	}
	if len(ids) == 0 {
		return errors.New("no model configured; run `next-prompt setup` or pass model IDs")
	}
	if runs <= 0 {
		return fmt.Errorf("--runs must be a positive integer, got %d", runs)
	}
	fmt.Printf("%-52s %7s %8s  %s\n", "model", "ms", "out-tok", "answer")
	succeeded := 0
	for _, id := range ids {
		secret := ""
		if target, _, err := modelEndpoint(id, cfg); err == nil {
			secret = resolvedSecretForTarget(target)
		}
		for i := 0; i < runs; i++ {
			rec := Predict(context.Background(), ProbePrompt, "", []string{id}, cfg, 45*time.Second, 2)
			idDisplay := store.RunePrefix(id, 52)
			if rec["text"] == nil {
				errMsg := redactSecretValue(strings.TrimPrefix(store.Str(rec["error"]), id+": "), secret)
				fmt.Printf("%-52s %7s %8s  FAILED %s\n", idDisplay, "-", "-",
					store.RunePrefix(errMsg, 110))
				break
			}
			filtered := ""
			if reason := store.Str(rec["filter"]); reason != "" {
				filtered = " [filtered: " + reason + "]"
			}
			usage, _ := rec["usage"].(llm.Usage)
			text := redactSecretValue(store.Str(rec["text"]), secret)
			fmt.Printf("%-52s %7d %8d  %s%s\n", idDisplay, rec["ms"], usage.OutputTokens,
				store.PythonRepr(store.RunePrefix(text, 60)), filtered)
			if ProbeFailureReason(rec) == "" {
				succeeded++
			}
		}
	}
	if succeeded == 0 {
		return errors.New("all probes failed")
	}
	return nil
}
