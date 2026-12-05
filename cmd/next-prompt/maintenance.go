package main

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
)

func (a app) ignore(sessions []string, reason string) error {
	if err := a.ensureDirs(); err != nil {
		return err
	}
	f, err := a.openEvents(os.O_RDWR|os.O_APPEND|os.O_CREATE, lockExclusive)
	if err != nil {
		return err
	}
	defer f.Close()
	events, err := readRecords(f, 0)
	if err != nil {
		return err
	}
	known := make(map[string]bool)
	for _, e := range events {
		sid := str(e["sid"])
		if sid != "" && (e["kind"] == "prompt" || e["kind"] == "stop") {
			known[sid] = true
		}
	}
	ignored := ignoredSessions(events)
	for _, want := range sessions {
		id, hits := "", 0
		if known[want] {
			id, hits = want, 1
		} else {
			for sid := range known {
				if strings.HasPrefix(sid, want) {
					id, hits = sid, hits+1
				}
			}
		}
		switch {
		case hits == 0:
			fmt.Printf("%s: no such session\n", want)
		case hits > 1:
			fmt.Printf("%s: matches %d sessions, give more of the id\n", want, hits)
		case ignored[id]:
			fmt.Printf("%s: already ignored\n", id)
		default:
			if err := writeEvents(f, record{"v": 1, "kind": "ignore", "ts": timestamp(time.Now()), "sid": id, "reason": reason}); err != nil {
				return err
			}
			ignored[id] = true
			fmt.Printf("%s: ignored\n", id)
		}
	}
	return nil
}

func (a app) seed(days float64) error {
	if err := a.ensureDirs(); err != nil {
		return err
	}
	paths, err := filepath.Glob(filepath.Join(a.home, ".claude", "projects", "*", "*.jsonl"))
	if err != nil {
		return err
	}
	cutoff := timestamp(time.Now()) - days*86400
	counts := make(map[string]int)
	scanned := 0
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || timestamp(info.ModTime()) < cutoff {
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
			if promptClass(prompt) != "short" {
				continue
			}
			cleaned := cleanPrompt(prompt)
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
	path := a.path("style_seed.json")
	if err := atomicFile(path, bytes.TrimSuffix(data.Bytes(), []byte("\n")), 0600); err != nil {
		return err
	}
	fmt.Printf("scanned %d transcripts, %d distinct short prompts, kept %d in %s\n", scanned, len(counts), len(top), path)
	return nil
}
