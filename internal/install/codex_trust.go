package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

// CodexHookTrustStatus summarizes whether ~/.codex/config.toml has trusted_hash
// entries for the next-prompt hooks currently present in ~/.codex/hooks.json.
type CodexHookTrustStatus struct {
	HooksPath       string
	ConfigPath      string
	HasOwnedHooks   bool
	UntrustedEvents []string
}

type ownedCodexHookSlot struct {
	EventName    string
	EventKey     string
	GroupIndex   int
	HandlerIndex int
}

var codexHookEvents = []struct {
	Name string
	Key  string
}{
	{Name: "Stop", Key: "stop"},
	{Name: "UserPromptSubmit", Key: "user_prompt_submit"},
}

// InspectCodexHookTrust checks ~/.codex/hooks.json and ~/.codex/config.toml (read-only)
// and reports which installed next-prompt Codex hook events lack a trusted_hash entry.
func InspectCodexHookTrust(a store.App) CodexHookTrustStatus {
	hooksPath := filepath.Join(a.Home, ".codex", "hooks.json")
	configPath := filepath.Join(filepath.Dir(hooksPath), "config.toml")
	status := CodexHookTrustStatus{
		HooksPath:  hooksPath,
		ConfigPath: configPath,
	}
	slots, err := ownedCodexHookSlots(hooksPath)
	if err != nil || len(slots) == 0 {
		return status
	}
	status.HasOwnedHooks = true

	trustedKeys := map[string]bool{}
	if rawCfg, err := os.ReadFile(configPath); err == nil {
		trustedKeys = parseCodexTrustedHookKeys(rawCfg)
	}

	candidates := codexSourcePathCandidates(hooksPath)
	for _, slot := range slots {
		if !isCodexHookSlotTrusted(trustedKeys, candidates, slot, runtime.GOOS == "windows") {
			if !slices.Contains(status.UntrustedEvents, slot.EventName) {
				status.UntrustedEvents = append(status.UntrustedEvents, slot.EventName)
			}
		}
	}
	return status
}

func codexTrustNote(a store.App, changed bool) string {
	if changed {
		return "codex   note: Codex requires trusting new or changed hooks in ~/.codex/config.toml; open Codex and run /hooks to approve next-prompt (otherwise Codex skips it)"
	}
	st := InspectCodexHookTrust(a)
	if st.HasOwnedHooks && len(st.UntrustedEvents) > 0 {
		return fmt.Sprintf(
			"codex   note: next-prompt hook is not yet trusted in %s (missing trusted_hash for %s); open Codex and run /hooks to approve it",
			st.ConfigPath,
			strings.Join(st.UntrustedEvents, ", "),
		)
	}
	return ""
}

func ownedCodexHookSlots(hooksPath string) ([]ownedCodexHookSlot, error) {
	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		return nil, err
	}
	cfg, err := decodeInstallConfig(hooksPath, raw)
	if err != nil {
		return nil, err
	}
	hooksObj := store.Object(cfg["hooks"])
	if hooksObj == nil {
		return nil, nil
	}
	var slots []ownedCodexHookSlot
	for _, ev := range codexHookEvents {
		groups := store.List(hooksObj[ev.Name])
		for groupIdx, entry := range groups {
			group := store.Object(entry)
			if group == nil {
				continue
			}
			handlers := store.List(group["hooks"])
			for handlerIdx, h := range handlers {
				if OwnedHook(store.Object(h)["command"]) {
					slots = append(slots, ownedCodexHookSlot{
						EventName:    ev.Name,
						EventKey:     ev.Key,
						GroupIndex:   groupIdx,
						HandlerIndex: handlerIdx,
					})
				}
			}
		}
	}
	return slots, nil
}

func codexSourcePathCandidates(hooksPath string) []string {
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	add(filepath.Clean(hooksPath))
	if abs, err := filepath.Abs(hooksPath); err == nil {
		add(abs)
	}
	if resolved, err := filepath.EvalSymlinks(hooksPath); err == nil {
		add(resolved)
	}
	return out
}

func isCodexHookSlotTrusted(trustedKeys map[string]bool, candidates []string, slot ownedCodexHookSlot, caseInsensitive bool) bool {
	for _, base := range candidates {
		want := fmt.Sprintf("%s:%s:%d:%d", base, slot.EventKey, slot.GroupIndex, slot.HandlerIndex)
		if trustedKeys[want] {
			return true
		}
		if caseInsensitive {
			for key := range trustedKeys {
				if strings.EqualFold(key, want) {
					return true
				}
			}
		}
	}
	return false
}

// parseCodexTrustedHookKeys extracts hook state keys that have a non-empty trusted_hash
// in Codex's config.toml, supporting both [hooks.state."..."] / [hooks.state.'...'] tables
// and inline table entries under [hooks.state].
func parseCodexTrustedHookKeys(data []byte) map[string]bool {
	trusted := map[string]bool{}
	text := string(platform.StripUTF8BOM(data))
	inHooksStateRoot := false
	currentHookKey := ""

	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(stripTOMLComment(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inHooksStateRoot = false
			currentHookKey = ""
			if strings.HasPrefix(line, "[[") {
				continue
			}
			if !strings.HasSuffix(line, "]") {
				continue
			}
			header := strings.TrimSpace(line[1 : len(line)-1])
			segs, ok := splitTOMLKeyPath(header)
			if !ok {
				continue
			}
			if len(segs) == 2 && segs[0] == "hooks" && segs[1] == "state" {
				inHooksStateRoot = true
			} else if len(segs) == 3 && segs[0] == "hooks" && segs[1] == "state" && segs[2] != "" {
				currentHookKey = segs[2]
			}
			continue
		}

		if currentHookKey != "" {
			key, val, ok := splitTOMLKeyValue(line)
			if ok && key == "trusted_hash" {
				if s, ok := parseTOMLStringValue(val); ok && strings.TrimSpace(s) != "" {
					trusted[currentHookKey] = true
				}
			}
			continue
		}

		if inHooksStateRoot {
			key, val, ok := splitTOMLKeyValue(line)
			if !ok || key == "" {
				continue
			}
			if strings.HasPrefix(val, "{") && strings.HasSuffix(val, "}") {
				inner := strings.TrimSpace(val[1 : len(val)-1])
				for _, part := range splitTOMLInlineFields(inner) {
					fk, fv, fok := splitTOMLKeyValue(part)
					if fok && fk == "trusted_hash" {
						if s, ok := parseTOMLStringValue(fv); ok && strings.TrimSpace(s) != "" {
							trusted[key] = true
						}
					}
				}
			}
		}
	}
	return trusted
}

func stripTOMLComment(line string) string {
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inBasic {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if c == '\'' {
				inLiteral = false
			}
			continue
		}
		switch c {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case '#':
			return line[:i]
		}
	}
	return line
}

func splitTOMLKeyPath(path string) ([]string, bool) {
	var segs []string
	i := 0
	n := len(path)
	for i < n {
		for i < n && (path[i] == ' ' || path[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		var seg string
		switch path[i] {
		case '"':
			end, s, ok := scanTOMLBasicString(path, i)
			if !ok {
				return nil, false
			}
			seg = s
			i = end
		case '\'':
			end, s, ok := scanTOMLLiteralString(path, i)
			if !ok {
				return nil, false
			}
			seg = s
			i = end
		default:
			start := i
			for i < n && path[i] != '.' && path[i] != ' ' && path[i] != '\t' {
				i++
			}
			seg = path[start:i]
		}
		segs = append(segs, seg)
		for i < n && (path[i] == ' ' || path[i] == '\t') {
			i++
		}
		if i < n {
			if path[i] != '.' {
				return nil, false
			}
			i++
		}
	}
	return segs, len(segs) > 0
}

func splitTOMLKeyValue(line string) (string, string, bool) {
	inBasic := false
	inLiteral := false
	escaped := false
	eqIdx := -1
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inBasic {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if c == '\'' {
				inLiteral = false
			}
			continue
		}
		switch c {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case '=':
			eqIdx = i
		}
		if eqIdx >= 0 {
			break
		}
	}
	if eqIdx <= 0 {
		return "", "", false
	}
	lhs := strings.TrimSpace(line[:eqIdx])
	rhs := strings.TrimSpace(line[eqIdx+1:])
	segs, ok := splitTOMLKeyPath(lhs)
	if !ok || len(segs) != 1 {
		return "", "", false
	}
	return segs[0], rhs, true
}

func splitTOMLInlineFields(s string) []string {
	var fields []string
	inBasic := false
	inLiteral := false
	escaped := false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inBasic {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inBasic = false
			}
			continue
		}
		if inLiteral {
			if c == '\'' {
				inLiteral = false
			}
			continue
		}
		switch c {
		case '"':
			inBasic = true
		case '\'':
			inLiteral = true
		case ',':
			fields = append(fields, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		fields = append(fields, tail)
	}
	return fields
}

func parseTOMLStringValue(val string) (string, bool) {
	val = strings.TrimSpace(val)
	if len(val) < 2 {
		return "", false
	}
	switch val[0] {
	case '"':
		end, s, ok := scanTOMLBasicString(val, 0)
		return s, ok && end == len(val)
	case '\'':
		end, s, ok := scanTOMLLiteralString(val, 0)
		return s, ok && end == len(val)
	default:
		return "", false
	}
}

func scanTOMLBasicString(s string, start int) (int, string, bool) {
	if start >= len(s) || s[start] != '"' {
		return 0, "", false
	}
	escaped := false
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '"' {
			unquoted, err := strconv.Unquote(s[start : i+1])
			if err != nil {
				return 0, "", false
			}
			return i + 1, unquoted, true
		}
	}
	return 0, "", false
}

func scanTOMLLiteralString(s string, start int) (int, string, bool) {
	if start >= len(s) || s[start] != '\'' {
		return 0, "", false
	}
	end := strings.IndexByte(s[start+1:], '\'')
	if end < 0 {
		return 0, "", false
	}
	return start + 1 + end + 1, s[start+1 : start+1+end], true
}
