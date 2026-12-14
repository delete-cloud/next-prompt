package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

func commaList(value string) []string {
	var ids []string
	for _, item := range strings.Split(value, ",") {
		if item = trim(item); item != "" {
			ids = append(ids, item)
		}
	}
	return ids
}

func configList(raw json.RawMessage) []string {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return commaList(value)
	}
	var values []any
	if json.Unmarshal(raw, &values) != nil {
		return nil
	}
	var ids []string
	for _, item := range values {
		if id := str(item); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func modelChain(cfg configuration) []string {
	if models := env("MODEL"); models != "" {
		return commaList(models)
	}
	return configList(cfg["model"])
}

func judgeChain(cfg configuration) []string {
	var judges []string
	if value := env("JUDGE"); value != "" {
		judges = commaList(value)
	} else {
		judges = configList(cfg["judge"])
	}
	if len(judges) == 0 {
		return modelChain(cfg)
	}
	return judges
}

type providerConfig struct {
	BaseURL  string       `json:"base_url,omitempty"`
	APIKey   string       `json:"api_key,omitempty"`
	Protocol llm.Protocol `json:"protocol,omitempty"`
	DualAuth bool         `json:"dual_auth,omitempty"`
}

func (p providerConfig) empty() bool {
	return p.BaseURL == "" && p.APIKey == "" && p.Protocol == "" && !p.DualAuth
}

func loadRawProviderConfigs(cfg configuration) (map[string]json.RawMessage, error) {
	if len(cfg["providers"]) == 0 {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(cfg["providers"], &raw); err != nil {
		return nil, fmt.Errorf("config.json providers: %w", err)
	}
	return raw, nil
}

func loadProviderEntry(provider string, cfg configuration) (providerConfig, bool, error) {
	if provider == "custom" {
		if len(cfg["custom"]) > 0 {
			var custom providerConfig
			if err := json.Unmarshal(cfg["custom"], &custom); err != nil {
				return providerConfig{}, false, errors.New("configure custom.base_url and custom.protocol for custom models")
			}
			return custom, true, nil
		}
	}
	raw, err := loadRawProviderConfigs(cfg)
	if err != nil {
		return providerConfig{}, false, err
	}
	entryRaw, ok := raw[provider]
	if !ok || len(entryRaw) == 0 {
		return providerConfig{}, false, nil
	}
	var entry providerConfig
	if err := json.Unmarshal(entryRaw, &entry); err != nil {
		return providerConfig{}, false, fmt.Errorf("config.json providers.%s: %w", provider, err)
	}
	return entry, true, nil
}

func applyProviderConfig(target *llm.Target, p providerConfig) {
	if p.BaseURL != "" {
		target.BaseURL = p.BaseURL
	}
	if p.APIKey != "" {
		target.APIKey = p.APIKey
	}
	if p.Protocol != "" {
		target.Protocol = p.Protocol
	}
	if p.DualAuth {
		target.DualAuth = true
	}
}

func providerTarget(provider string, cfg configuration) (llm.Target, error) {
	if _, ok := llm.Providers[provider]; !ok {
		return llm.Target{}, fmt.Errorf("unknown provider %q", provider)
	}
	target := llm.Target{Provider: provider}
	entry, ok, err := loadProviderEntry(provider, cfg)
	if err != nil {
		return target, err
	}
	if provider == "custom" {
		if !ok || entry.BaseURL == "" || entry.Protocol == "" {
			return target, errors.New("configure custom.base_url and custom.protocol for custom models")
		}
		applyProviderConfig(&target, entry)
		return target, nil
	}
	if ok {
		applyProviderConfig(&target, entry)
	}
	return target, nil
}

func configuredTarget(model string, cfg configuration) (llm.Target, error) {
	target, err := modelTarget(model)
	if err != nil {
		return target, err
	}
	// Legacy bare model names already resolved to custom via NEXT_PROMPT_BASE_URL / NEXT_PROMPT_TOKEN.
	if target.Provider != "" {
		return target, nil
	}
	provider, _, qualified := strings.Cut(strings.TrimSuffix(target.Model, ":nothink"), ":")
	if !qualified {
		return target, nil
	}
	resolved, err := providerTarget(provider, cfg)
	if err != nil {
		return target, err
	}
	// Strip the provider prefix when Provider is set explicitly on Target.
	_, modelID, _ := strings.Cut(target.Model, ":")
	resolved.Model = modelID
	return resolved, nil
}

func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func modelTimeout(parent context.Context, fallback time.Duration, remainingModels int) time.Duration {
	budget := fallback
	if deadline, ok := parent.Deadline(); ok {
		rem := time.Until(deadline)
		if rem <= 0 {
			return 0
		}
		if remainingModels > 1 {
			if share := rem / time.Duration(remainingModels); share < budget {
				budget = share
			}
		} else if rem < budget {
			budget = rem
		}
	}
	return budget
}

func askModel(parent context.Context, model string, cfg configuration, request llm.Request, timeout time.Duration, attempts int) (llm.Response, error) {
	return askModelAbort(parent, model, cfg, request, timeout, attempts, nil)
}

func askModelAbort(parent context.Context, model string, cfg configuration, request llm.Request, timeout time.Duration, attempts int, shouldAbort func() bool) (llm.Response, error) {
	target, err := configuredTarget(model, cfg)
	var result llm.Response
	if err != nil {
		return result, err
	}
	target.ConnectTimeout = min(5*time.Second, timeout)
	for attempt := 0; attempt < attempts; attempt++ {
		if shouldAbort != nil && shouldAbort() {
			return result, errPolicySuppressed
		}
		if err = parent.Err(); err != nil {
			break
		}
		ctx, cancel := context.WithTimeout(parent, timeout)
		result, err = llm.Call(ctx, target, request)
		cancel()
		if err == nil {
			break
		}
	}
	return result, err
}

func sessionCacheKey(sid string) string {
	sid = trim(sid)
	if sid == "" || sid == "unknown" {
		return "next-prompt:global"
	}
	return "next-prompt:" + sid
}

func predict(parent context.Context, user, assistant string, models []string, cfg configuration, timeout time.Duration, attempts int) record {
	return predictWithCache(parent, contextParts{Dynamic: user}, "", assistant, models, cfg, timeout, attempts)
}

func predictWithCache(parent context.Context, parts contextParts, cacheKey, assistant string, models []string, cfg configuration, timeout time.Duration, attempts int) record {
	return predictWithCacheAbort(parent, parts, cacheKey, assistant, models, cfg, timeout, attempts, nil)
}

func predictWithCacheAbort(parent context.Context, parts contextParts, cacheKey, assistant string, models []string, cfg configuration, timeout time.Duration, attempts int, shouldAbort func() bool) record {
	if len(models) == 0 {
		return record{"text": nil, "filter": "no_model"}
	}
	var failures []string
	for i, model := range models {
		if shouldAbort != nil && shouldAbort() {
			return record{"text": nil, "filter": "policy_suppressed"}
		}
		if err := parent.Err(); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", model, err))
			break
		}
		budget := modelTimeout(parent, timeout, len(models)-i)
		if budget <= 0 {
			failures = append(failures, fmt.Sprintf("%s: %s", model, context.DeadlineExceeded))
			break
		}
		start := time.Now()
		result, err := askModelAbort(parent, model, cfg, llm.Request{
			System:      systemPrompt,
			CacheBlocks: parts.CacheBlocks,
			CachePrefix: parts.CachePrefix,
			User:        parts.Dynamic,
			CacheKey:    cacheKey,
			MaxTokens:   1024,
		}, budget, attempts, shouldAbort)
		if errors.Is(err, errPolicySuppressed) {
			return record{"text": nil, "filter": "policy_suppressed"}
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", model, runePrefix(err.Error(), 200)))
			continue
		}
		text := cleanModelText(result.Text)
		reason := filterReason(text, assistant)
		if result.Truncated && (text == "" || !nextTag.MatchString(result.Text)) {
			reason = "truncated"
		}
		var raw any
		if !strings.Contains(result.Text, "<next>") {
			raw = runePrefix(result.Text, 400)
		}
		rec := record{"text": text, "filter": optional(reason), "ms": time.Since(start).Milliseconds(),
			"model_id": model, "model": stringOr(result.Model, model), "raw": raw,
			"usage": result.Usage, "truncated": result.Truncated}
		if len(failures) > 0 {
			rec["fallback_from"] = failures
		}
		return rec
	}
	return record{"text": nil, "filter": "api_error", "model_id": models[0],
		"error": runePrefix(strings.Join(failures, "; "), 600)}
}
