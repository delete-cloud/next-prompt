package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func configList(raw json.RawMessage) []string {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return store.CommaList(value)
	}
	var values []any
	if json.Unmarshal(raw, &values) != nil {
		return nil
	}
	var ids []string
	for _, item := range values {
		if id := store.Str(item); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func ModelChain(cfg store.Configuration) []string {
	if models := store.Env("MODEL"); models != "" {
		return store.CommaList(models)
	}
	return configList(cfg["model"])
}

func JudgeChain(cfg store.Configuration) []string {
	var judges []string
	if value := store.Env("JUDGE"); value != "" {
		judges = store.CommaList(value)
	} else {
		judges = configList(cfg["judge"])
	}
	if len(judges) == 0 {
		return ModelChain(cfg)
	}
	return judges
}

type ProviderConfig struct {
	BaseURL  string       `json:"base_url,omitempty"`
	APIKey   string       `json:"api_key,omitempty"`
	Protocol llm.Protocol `json:"protocol,omitempty"`
	DualAuth bool         `json:"dual_auth,omitempty"`
}

func (p ProviderConfig) Empty() bool {
	return p.BaseURL == "" && p.APIKey == "" && p.Protocol == "" && !p.DualAuth
}

func LoadRawProviderConfigs(cfg store.Configuration) (map[string]json.RawMessage, error) {
	if len(cfg["providers"]) == 0 {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(cfg["providers"], &raw); err != nil {
		return nil, fmt.Errorf("config.json providers: %w", err)
	}
	return raw, nil
}

func LoadProviderEntry(provider string, cfg store.Configuration) (ProviderConfig, bool, error) {
	if provider == "custom" {
		if len(cfg["custom"]) > 0 {
			var custom ProviderConfig
			if err := json.Unmarshal(cfg["custom"], &custom); err != nil {
				return ProviderConfig{}, false, errors.New("configure custom.base_url and custom.protocol for custom models")
			}
			return custom, true, nil
		}
	}
	raw, err := LoadRawProviderConfigs(cfg)
	if err != nil {
		return ProviderConfig{}, false, err
	}
	entryRaw, ok := raw[provider]
	if !ok || len(entryRaw) == 0 {
		return ProviderConfig{}, false, nil
	}
	var entry ProviderConfig
	if err := json.Unmarshal(entryRaw, &entry); err != nil {
		return ProviderConfig{}, false, fmt.Errorf("config.json providers.%s: %w", provider, err)
	}
	return entry, true, nil
}

func applyProviderConfig(target *llm.Target, p ProviderConfig) {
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

func ProviderTarget(provider string, cfg store.Configuration) (llm.Target, error) {
	if _, ok := llm.Providers[provider]; !ok {
		return llm.Target{}, fmt.Errorf("unknown provider %q", provider)
	}
	target := llm.Target{Provider: provider}
	entry, ok, err := LoadProviderEntry(provider, cfg)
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

func ConfiguredTarget(model string, cfg store.Configuration) (llm.Target, error) {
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
	resolved, err := ProviderTarget(provider, cfg)
	if err != nil {
		return target, err
	}
	// Strip the provider prefix when Provider is set explicitly on Target.
	_, modelID, _ := strings.Cut(target.Model, ":")
	resolved.Model = modelID
	return resolved, nil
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

func AskModel(parent context.Context, model string, cfg store.Configuration, request llm.Request, timeout time.Duration, attempts int) (llm.Response, error) {
	return askModelAbort(parent, model, cfg, request, timeout, attempts, nil)
}

func askModelAbort(parent context.Context, model string, cfg store.Configuration, request llm.Request, timeout time.Duration, attempts int, shouldAbort func() bool) (llm.Response, error) {
	target, err := ConfiguredTarget(model, cfg)
	var result llm.Response
	if err != nil {
		return result, err
	}
	target.ConnectTimeout = min(5*time.Second, timeout)
	for attempt := 0; attempt < attempts; attempt++ {
		if shouldAbort != nil && shouldAbort() {
			return result, store.ErrPolicySuppressed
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

func SessionCacheKey(sid string) string {
	return SessionCacheKeyFor("", sid)
}

func SessionCacheKeyFor(source, sid string) string {
	sid = store.Trim(sid)
	if sid == "" || strings.EqualFold(sid, "unknown") {
		return "next-prompt:global"
	}
	if src := NormalizeSource(source); src != "" {
		return "next-prompt:" + src + ":" + sid
	}
	return "next-prompt:" + sid
}

func Predict(parent context.Context, user, assistant string, models []string, cfg store.Configuration, timeout time.Duration, attempts int) store.Record {
	return PredictWithCache(parent, contextParts{Dynamic: user}, "", assistant, models, cfg, timeout, attempts)
}

func PredictWithCache(parent context.Context, parts contextParts, cacheKey, assistant string, models []string, cfg store.Configuration, timeout time.Duration, attempts int) store.Record {
	return predictWithCacheAbort(parent, parts, cacheKey, assistant, models, cfg, timeout, attempts, nil)
}

func predictWithCacheAbort(parent context.Context, parts contextParts, cacheKey, assistant string, models []string, cfg store.Configuration, timeout time.Duration, attempts int, shouldAbort func() bool) store.Record {
	if len(models) == 0 {
		return store.Record{"text": nil, "filter": "no_model"}
	}
	var failures []string
	chainStart := time.Now()
	for i, model := range models {
		if shouldAbort != nil && shouldAbort() {
			return store.Record{"text": nil, "filter": "policy_suppressed"}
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
		if errors.Is(err, store.ErrPolicySuppressed) || (shouldAbort != nil && shouldAbort()) {
			return store.Record{"text": nil, "filter": "policy_suppressed"}
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %s", model, store.RunePrefix(err.Error(), 200)))
			continue
		}
		text := cleanModelText(result.Text)
		reason := FilterReason(text, assistant)
		if reason == "" && isStyleSampleCopy(text, parts.StyleSamples, parts.groundingText(assistant)) {
			reason = "style_copy"
		}
		if result.Truncated && (text == "" || !nextTag.MatchString(result.Text)) {
			reason = "truncated"
		}
		var raw any
		if !strings.Contains(result.Text, "<next>") {
			raw = store.RunePrefix(result.Text, 400)
		}
		rec := store.Record{"text": text, "filter": store.Optional(reason), "ms": time.Since(start).Milliseconds(),
			"total_ms": time.Since(chainStart).Milliseconds(),
			"model_id": model, "model": store.StringOr(result.Model, model), "raw": raw,
			"usage": result.Usage, "truncated": result.Truncated}
		if len(failures) > 0 {
			rec["fallback_from"] = failures
		}
		return rec
	}
	return store.Record{"text": nil, "filter": "api_error", "model_id": models[0],
		"total_ms": time.Since(chainStart).Milliseconds(),
		"error":    store.RunePrefix(strings.Join(failures, "; "), 600)}
}
