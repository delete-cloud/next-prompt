package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

const probePrompt = "<user_message_that_started_this_turn>\n帮我把 README 里的安装步骤改成 pnpm\n</user_message_that_started_this_turn>\n\n" +
	"<agent_final_reply>\n已把 README 的安装步骤从 npm 改成 pnpm（3 处）。CI 里还在用 `npm ci`，要不要我顺便也改成 pnpm？\n</agent_final_reply>\n\n" +
	"Reply with <next>…</next> only."

func modelEndpoint(id string, cfg configuration) (llm.Target, string, error) {
	if id == "" {
		target, err := modelTarget("_")
		target.Model = ""
		return target, "", err
	}
	target, err := configuredTarget(id, cfg)
	if err != nil {
		return target, "", err
	}
	model := strings.TrimSuffix(target.Model, ":nothink")
	if target.Provider == "" {
		target.Provider, model, _ = strings.Cut(model, ":")
	}
	target.Model = ""
	return target, model, nil
}

func listModels(target llm.Target) ([]llm.Model, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	target.ConnectTimeout = 5 * time.Second
	return llm.Models(ctx, target)
}

func (a app) model(key string, options []string) error {
	cfg := a.config()
	if len(options) != 0 {
		value := options[0]
		var ids []string
		if !includes([]string{"default", "off", "none", ""}, strings.ToLower(trim(value))) {
			ids = commaList(value)
		}
		if err := checkModelIDs(cfg, ids); err != nil {
			return err
		}
		var stored any
		if len(ids) > 0 {
			stored = ids
		}
		if err := a.updateConfig(key, stored); err != nil {
			return err
		}
		cfg = a.config()
	}
	chain := modelChain(cfg)
	if len(chain) == 0 {
		fmt.Println("model: none")
	} else if len(chain) == 1 {
		fmt.Println("model: " + chain[0])
	} else {
		fmt.Printf("model: %s  (fallbacks: %s)\n", chain[0], strings.Join(chain[1:], ", "))
	}
	follows := ""
	var storedJudge any
	if json.Unmarshal(cfg["judge"], &storedJudge) != nil || !truthy(storedJudge) {
		follows = "  (follows the prediction model)"
	}
	fmt.Printf("judge (standard v2): %s%s\n", stringOr(strings.Join(judgeChain(cfg), ", "), "none"), follows)
	return nil
}

func checkModelIDs(cfg configuration, ids []string) error {
	known := make(map[llm.Target][]llm.Model)
	var bad []string
	for _, id := range ids {
		target, model, err := modelEndpoint(id, cfg)
		if err != nil {
			fmt.Printf("could not list the endpoint's models (%s); ids not checked\n", runePrefix(err.Error(), 120))
			continue
		}
		items, checked := known[target]
		if !checked {
			items, err = listModels(target)
			known[target] = items
			if err != nil {
				fmt.Printf("could not list the endpoint's models (%s); ids not checked\n", runePrefix(err.Error(), 120))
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

func resolveModelsTarget(provider, primary string, cfg configuration) (llm.Target, error) {
	if provider = strings.ToLower(trim(provider)); provider != "" {
		return providerTarget(provider, cfg)
	}
	if primary != "" {
		target, _, err := modelEndpoint(primary, cfg)
		return target, err
	}
	if env("BASE_URL") != "" && env("TOKEN") != "" {
		target, _, err := modelEndpoint("", cfg)
		return target, err
	}
	if target, err := providerTarget("custom", cfg); err == nil {
		return target, nil
	}
	if providers, err := loadRawProviderConfigs(cfg); err == nil && len(providers) == 1 {
		for name := range providers {
			return providerTarget(name, cfg)
		}
	}
	if _, items := probeMagpieQuick(cfg); len(items) > 0 {
		return providerTarget("magpie", cfg)
	}
	return llm.Target{}, fmt.Errorf("no model configured; run `next-prompt setup` or pass `--provider <name>`")
}

func (a app) models(options []string, provider string, all bool) error {
	cfg := a.config()
	chain := modelChain(cfg)
	var primary string
	if len(chain) > 0 {
		primary = chain[0]
	}
	target, err := resolveModelsTarget(provider, primary, cfg)
	if err != nil {
		return err
	}
	items, err := listModels(target)
	if err != nil {
		return err
	}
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
	shown := items
	if len(options) > 0 && options[0] != "" {
		shown = nil
		search := strings.ToLower(options[0])
		for _, item := range items {
			if strings.Contains(strings.ToLower(item.ID), search) || strings.Contains(strings.ToLower(item.DisplayName), search) {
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
	for _, item := range shown {
		fmt.Printf("%s %-58s %s\n", stringOr(marks[item.ID], " "), item.ID, item.DisplayName)
	}
	fmt.Printf("\n%d of %d models.  * primary   f fallback\n", len(shown), len(items))
	fmt.Println("`next-prompt probe <id> ...` sends one test prediction to each and times it.")
	fmt.Println("`<id>:nothink` anywhere an id goes asks that model without its reasoning step (faster where it has one).")
	return nil
}

func (a app) probe(ids []string, runs int) {
	cfg := a.config()
	if len(ids) == 0 {
		ids = modelChain(cfg)
	}
	fmt.Printf("%-52s %7s %8s  %s\n", "model", "ms", "out-tok", "answer")
	for _, id := range ids {
		for i := 0; i < runs; i++ {
			rec := predict(context.Background(), probePrompt, "", []string{id}, cfg, 45*time.Second, 2)
			idDisplay := runePrefix(id, 52)
			if rec["text"] == nil {
				fmt.Printf("%-52s %7s %8s  FAILED %s\n", idDisplay, "-", "-",
					runePrefix(strings.TrimPrefix(str(rec["error"]), id+": "), 110))
				break
			}
			filtered := ""
			if reason := str(rec["filter"]); reason != "" {
				filtered = " [filtered: " + reason + "]"
			}
			usage := rec["usage"].(llm.Usage)
			fmt.Printf("%-52s %7d %8d  %s%s\n", idDisplay, rec["ms"], usage.OutputTokens,
				pythonRepr(runePrefix(str(rec["text"]), 60)), filtered)
		}
	}
}
