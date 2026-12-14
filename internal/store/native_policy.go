package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
)

// NativePolicy decides how next-prompt coexists with an agent's or host's own next-prompt suggestions.
type NativePolicy string

const (
	// nativeRespect defers to native suggestions: no UI hijack, no model calls, no filesystem writes.
	NativeRespect NativePolicy = "respect"
	// nativeShadow keeps the native UI untouched and predicts silently for evaluation.
	NativeShadow NativePolicy = "shadow"
	// nativeOverride delivers next-prompt suggestions.
	NativeOverride NativePolicy = "override"
)

type policyEntry int

const (
	EntryHook policyEntry = iota
	EntryAdapter
	EntryACP
	EntryClaudeShim
	EntryInstall
	EntryInspect
)

// validSourcePattern is shared by 'next-prompt native' and doctor.
var validSourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

var ErrPolicySuppressed = errors.New("policy suppressed")

func validNativePolicy(value string) bool {
	switch NativePolicy(value) {
	case NativeRespect, NativeShadow, NativeOverride:
		return true
	}
	return false
}

// NativeSuggestionEntries decodes native_suggestions leniently: a missing or non-object value
// yields nil, and the caller validates each entry it reads.
func NativeSuggestionEntries(cfg Configuration) map[string]any {
	raw, ok := cfg["native_suggestions"]
	if !ok {
		return nil
	}
	var entries map[string]any
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	return entries
}

func configuredNativePolicy(cfg Configuration, src string) (NativePolicy, bool) {
	value, ok := NativeSuggestionEntries(cfg)[src].(string)
	if !ok || !validNativePolicy(value) {
		return "", false
	}
	return NativePolicy(value), true
}

func legacyClaudeNative(cfg Configuration) bool {
	var mode string
	return json.Unmarshal(cfg["claude_suggestion"], &mode) == nil && mode == "native"
}

func defaultNativePolicy(entry policyEntry, src string) NativePolicy {
	switch entry {
	case EntryHook, EntryInstall, EntryInspect:
		if src == "claude" {
			return NativeRespect
		}
	}
	return NativeOverride
}

// ResolveNativePolicy is the single, I/O-free precedence resolver used by every entry point.
// origin is one of "config", "legacy-shim", "shim-opt-in", "host-signal", or "default".
func ResolveNativePolicy(cfg Configuration, entry policyEntry, source string, host Record) (NativePolicy, string) {
	src := strings.ToLower(strings.TrimSpace(source))
	if policy, ok := configuredNativePolicy(cfg, src); ok {
		return policy, "config"
	}
	if entry == EntryClaudeShim {
		if src == "claude" && legacyClaudeNative(cfg) {
			return NativeShadow, "legacy-shim"
		}
		return NativeOverride, "shim-opt-in"
	}
	if entry == EntryAdapter || entry == EntryACP {
		if native, ok := host["native_suggestions"].(bool); ok {
			if native {
				return NativeRespect, "host-signal"
			}
			return NativeOverride, "host-signal"
		}
	}
	return defaultNativePolicy(entry, src), "default"
}

// ValidateNativeSuggestions reports a malformed native_suggestions value (doctor hard error).
func ValidateNativeSuggestions(cfg Configuration) error {
	raw, ok := cfg["native_suggestions"]
	if !ok {
		return nil
	}
	var entries map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return errors.New("config.json: native_suggestions must be an object mapping sources to respect, shadow, or override")
	}
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var problems []string
	for _, key := range keys {
		if !validSourcePattern.MatchString(key) {
			problems = append(problems, fmt.Sprintf("invalid source key %q (must match %s)", key, validSourcePattern))
			continue
		}
		value, isString := entries[key].(string)
		if !isString || !validNativePolicy(value) {
			problems = append(problems, fmt.Sprintf("%s: invalid policy %s (want respect, shadow, or override)", key, compactJSON(entries[key])))
		}
	}
	if len(problems) > 0 {
		return errors.New("config.json: native_suggestions " + strings.Join(problems, "; "))
	}
	return nil
}

func compactJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(data)
}

// GrokDetected reports a local Grok install, which reads the Claude and Codex hook files itself.
var GrokDetected = func(home string) bool {
	if platform.Exists(filepath.Join(home, ".grok")) {
		return true
	}
	_, err := exec.LookPath("grok")
	return err == nil
}

// nativePolicyLine renders one source's effective policy for 'next-prompt native' and status.
func nativePolicyLine(cfg Configuration, source string) string {
	policy, origin := ResolveNativePolicy(cfg, EntryInspect, source, nil)
	if origin == "config" {
		return fmt.Sprintf("%-7s %s  (configured)", source, policy)
	}
	const adapters = "adapters: override unless configured or host signals native"
	if source == "claude" {
		if _, shimOrigin := ResolveNativePolicy(cfg, EntryClaudeShim, source, nil); shimOrigin == "legacy-shim" {
			return fmt.Sprintf("%-7s %s (default hooks/install; claude-np shim: shadow via legacy claude_suggestion; %s)", source, policy, adapters)
		}
		return fmt.Sprintf("%-7s %s (default hooks/install; claude-np shim: override unless configured; %s)", source, policy, adapters)
	}
	return fmt.Sprintf("%-7s %s (default hooks/install; %s)", source, policy, adapters)
}

func NativePolicySources(cfg Configuration) []string {
	sources := []string{"claude", "codex"}
	var extra []string
	for key := range NativeSuggestionEntries(cfg) {
		if !slices.Contains(sources, key) && validSourcePattern.MatchString(key) {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	return append(sources, extra...)
}

func ValidNativeCommand(args []string) error {
	switch len(args) {
	case 0:
		return nil
	case 2:
		if !validSourcePattern.MatchString(args[0]) {
			return fmt.Errorf("invalid source %q (must match %s)", args[0], validSourcePattern)
		}
		if args[1] != "default" && !validNativePolicy(args[1]) {
			return fmt.Errorf("invalid mode %q (want respect, shadow, override, or default)", args[1])
		}
		return nil
	default:
		return errors.New("usage: next-prompt native [<source> <respect|shadow|override|default>]")
	}
}

// Native inspects or changes native_suggestions. Arguments are validated by validNativeCommand.
func (a App) Native(args []string) error {
	if len(args) == 2 {
		source, mode := args[0], args[1]
		err := a.MutateConfig(func(cfg Configuration) error {
			var entries map[string]any
			if raw, ok := cfg["native_suggestions"]; ok {
				if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
					return ValidateNativeSuggestions(cfg)
				}
			}
			if entries == nil {
				entries = map[string]any{}
			}
			if mode == "default" {
				delete(entries, source)
			} else {
				entries[source] = mode
			}
			if source == "claude" {
				delete(cfg, "claude_suggestion")
			}
			if len(entries) == 0 {
				delete(cfg, "native_suggestions")
				return nil
			}
			data, err := json.Marshal(entries)
			if err != nil {
				return err
			}
			cfg["native_suggestions"] = data
			return ValidateNativeSuggestions(cfg)
		})
		if err != nil {
			return err
		}
		cfg, err := a.LoadConfig()
		if err != nil {
			return err
		}
		fmt.Println(nativePolicyLine(cfg, source))
		return nil
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	if err := ValidateNativeSuggestions(cfg); err != nil {
		return err
	}
	for _, source := range NativePolicySources(cfg) {
		fmt.Println(nativePolicyLine(cfg, source))
	}
	return nil
}

// PolicyCache re-reads config.json only when its stat changes. It owns its mutex and never takes
// another lock, so callers may hold their own state or output locks around it.
type PolicyCache struct {
	policyMu sync.Mutex
	loaded   bool
	exists   bool
	mod      time.Time
	size     int64
	cfg      Configuration
}

func (c *PolicyCache) Config(a App) Configuration {
	c.policyMu.Lock()
	defer c.policyMu.Unlock()
	info, err := os.Stat(a.Path("config.json"))
	present := err == nil
	var mod time.Time
	var size int64
	if present {
		mod, size = info.ModTime(), info.Size()
	}
	if c.loaded && present == c.exists && mod.Equal(c.mod) && size == c.size {
		return c.cfg
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		cfg = nil
	}
	c.loaded, c.exists, c.mod, c.size, c.cfg = true, present, mod, size, cfg
	return cfg
}

// PredictorSet tracks cancelable in-flight predictions and the policy each was admitted under.
// It owns its mutex and never takes another lock.
type PredictorSet struct {
	mu   sync.Mutex
	next uint64
	live map[uint64]predictorEntry
}

type predictorEntry struct {
	cancel context.CancelFunc
	policy NativePolicy
}

func (p *PredictorSet) Add(parent context.Context, policy NativePolicy) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.live == nil {
		p.live = make(map[uint64]predictorEntry)
	}
	p.next++
	id := p.next
	p.live[id] = predictorEntry{cancel, policy}
	return ctx, func() {
		p.mu.Lock()
		delete(p.live, id)
		p.mu.Unlock()
		cancel()
	}
}

// Settle cancels predictions that the current policy no longer admits: every prediction under
// respect, and override predictions under shadow.
func (p *PredictorSet) Settle(policy NativePolicy) {
	if policy == NativeOverride {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, entry := range p.live {
		if policy == NativeRespect || entry.policy == NativeOverride {
			entry.cancel()
			delete(p.live, id)
		}
	}
}

// PredictionAbort returns the suggest() abort check for a prediction admitted under policy:
// override predictions stop once the policy leaves override, shadow ones once it becomes respect.
func PredictionAbort(admitted NativePolicy, current func() NativePolicy) func() bool {
	if admitted == NativeOverride {
		return func() bool { return current() != NativeOverride }
	}
	return func() bool { return current() == NativeRespect }
}

// QuietPredictionError reports errors that a policy change, rather than a fault, produced.
func QuietPredictionError(err error, aborted func() bool) bool {
	return errors.Is(err, ErrPolicySuppressed) || errors.Is(err, context.Canceled) && aborted != nil && aborted()
}
