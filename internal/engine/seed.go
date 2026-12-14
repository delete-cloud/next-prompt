package engine

import (
	"bytes"
	"encoding/json"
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

func Seed(a store.App, days float64) error {
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(a.Home, ".claude", "projects", "*", "*.jsonl"))
	if err != nil {
		return err
	}
	cutoff := store.Timestamp(time.Now()) - days*86400
	counts := make(map[string]int)
	scanned := 0
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || store.Timestamp(info.ModTime()) < cutoff {
			continue
		}
		scanned++
		prompts, _, err := transcriptHistory(path, "claude")
		if err != nil {
			continue
		}
		seen := make(map[string]bool)
		for _, prompt := range prompts {
			if seen[prompt] {
				continue
			}
			seen[prompt] = true
			if PromptClass(prompt) != "short" {
				continue
			}
			cleaned := CleanPrompt(prompt)
			if utf8.RuneCountInString(cleaned) >= 2 && !strings.Contains(cleaned, "\n") && !strings.ContainsAny(cleaned[:1], "[<{") &&
				!strings.Contains(cleaned, "Caveat:") && !isEmptyWait(cleaned) {
				counts[cleaned]++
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
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetIndent("", " ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(top); err != nil {
		return err
	}
	path := a.Path("style_seed.json")
	if err := platform.AtomicFile(path, bytes.TrimSuffix(data.Bytes(), []byte("\n")), 0600); err != nil {
		return err
	}
	fmt.Printf("scanned %d transcripts, %d distinct short prompts, kept %d in %s\n", scanned, len(counts), len(top), path)
	return nil
}
