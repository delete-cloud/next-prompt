package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

// StyleSeedEntry records a seeded style sample with optional session and timestamp provenance.
// Legacy string-only seeds carry empty SID and zero TS.
type StyleSeedEntry struct {
	Text string  `json:"text"`
	SID  string  `json:"sid,omitempty"`
	TS   float64 `json:"ts,omitempty"`
}

type styleSeedFile struct {
	Version int              `json:"v"`
	Entries []StyleSeedEntry `json:"entries"`
}

func parseTranscriptTimestamp(raw any, fallback float64) float64 {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return fallback
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			if ts := store.Timestamp(t); ts > 0 {
				return ts
			}
		}
	case float64:
		if v > 1e11 {
			v /= 1000
		}
		if v > 0 {
			return v
		}
	}
	return fallback
}

func claudeTranscriptSeedPrompts(path, fileSID string, fallbackTS float64, ignored map[string]bool) ([]StyleSeedEntry, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	rows, err := store.ReadRecords(f, 600_000)
	if err != nil {
		return nil, false, err
	}
	var out []StyleSeedEntry
	hasNonIgnored := false
	hasAnyRow := false
	for _, row := range rows {
		if store.Truthy(row["isSidechain"]) || store.Truthy(row["isMeta"]) {
			continue
		}
		rowSID := store.StringOr(store.Pick(row, "sessionId", "session_id"), fileSID)
		if rowSID != "" && ignored[rowSID] {
			hasAnyRow = true
			continue
		}
		hasAnyRow = true
		hasNonIgnored = true
		if row["type"] != "user" {
			continue
		}
		content := store.Object(row["message"])["content"]
		text, ok := content.(string)
		if !ok {
			text = BlockText(store.List(content), true)
		}
		if store.Trim(text) == "" {
			continue
		}
		ts := parseTranscriptTimestamp(store.Pick(row, "timestamp", "ts"), fallbackTS)
		out = append(out, StyleSeedEntry{Text: text, SID: rowSID, TS: ts})
	}
	if hasAnyRow && !hasNonIgnored {
		return nil, true, nil
	}
	return out, false, nil
}

func Seed(a store.App, days float64) error {
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	ignored, err := a.ReconcileAndLoadIgnored()
	if err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(a.Home, ".claude", "projects", "*", "*.jsonl"))
	if err != nil {
		return err
	}
	cutoff := store.Timestamp(time.Now()) - days*86400
	counts := make(map[string]int)
	provenance := make(map[string]StyleSeedEntry)
	scanned := 0
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || store.Timestamp(info.ModTime()) < cutoff {
			continue
		}
		fileSID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if fileSID != "" && ignored[fileSID] {
			continue
		}
		entries, allIgnored, err := claudeTranscriptSeedPrompts(path, fileSID, store.Timestamp(info.ModTime()), ignored)
		if err != nil || allIgnored {
			continue
		}
		scanned++
		seen := make(map[string]bool)
		for _, entry := range entries {
			if seen[entry.Text] {
				continue
			}
			seen[entry.Text] = true
			if PromptClass(entry.Text) != "short" {
				continue
			}
			cleaned := CleanPrompt(entry.Text)
			if utf8.RuneCountInString(cleaned) >= 2 && !strings.Contains(cleaned, "\n") && !strings.ContainsAny(cleaned[:1], "[<{") &&
				!strings.Contains(cleaned, "Caveat:") && !isEmptyWait(cleaned) {
				counts[cleaned]++
				cand := StyleSeedEntry{Text: cleaned, SID: entry.SID, TS: entry.TS}
				prev, exists := provenance[cleaned]
				if !exists || (cand.TS > 0 && (prev.TS <= 0 || cand.TS < prev.TS || (cand.TS == prev.TS && cand.SID < prev.SID))) {
					provenance[cleaned] = cand
				}
			}
		}
	}
	top := make([]string, 0, len(counts))
	for prompt := range counts {
		top = append(top, prompt)
	}
	slices.SortFunc(top, func(a, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		if an, bn := utf8.RuneCountInString(a), utf8.RuneCountInString(b); an != bn {
			return an - bn
		}
		return strings.Compare(a, b)
	})
	top = top[:min(40, len(top))]
	seedEntries := make([]StyleSeedEntry, len(top))
	for i, prompt := range top {
		seedEntries[i] = provenance[prompt]
	}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetIndent("", " ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(styleSeedFile{Version: 1, Entries: seedEntries}); err != nil {
		return err
	}
	path := a.Path("style_seed.json")
	if err := platform.AtomicFile(path, bytes.TrimSuffix(data.Bytes(), []byte("\n")), 0600); err != nil {
		return err
	}
	fmt.Printf("scanned %d transcripts, %d distinct short prompts, kept %d in %s\n", scanned, len(counts), len(top), path)
	return nil
}
