package main

import (
	"path/filepath"
)

type claudeSeenTurn struct {
	uuid       string
	prompt     string
	promptHash string
	started    float64
}

const claudeMaxTrackedSeenTurns = contextMaxTurns

func promptFingerprint(raw string) string {
	norm := normTurnPrompt(raw)
	if norm == "" {
		return ""
	}
	return sha256Hex([]byte(norm))
}

func matchesSeenTurn(entryText string, seen claudeSeenTurn) bool {
	if seen.promptHash != "" {
		return promptFingerprint(entryText) == seen.promptHash
	}
	return sameTurnPrompt(entryText, seen.prompt)
}

// Called with state held. Bounds pre-scan tracking to claudeMaxTrackedSeenTurns and stops
// recording once the session's transcript prefix has been cached.
func (s *claudeShim) recordSeenTurn(turn *claudeTurn, sid string) {
	if sid == "" || turn == nil || turn.oversized || turn.seenSID == sid || s.seenDone[sid] {
		return
	}
	if s.seenTurns == nil {
		s.seenTurns = make(map[string][]claudeSeenTurn)
	}
	norm := normTurnPrompt(turn.prompt)
	entry := claudeSeenTurn{
		uuid:       turn.uuid,
		prompt:     clip(norm, 3000, 1000),
		promptHash: promptFingerprint(turn.prompt),
		started:    turn.started,
	}
	cur := s.seenTurns[sid]
	if len(cur) < claudeMaxTrackedSeenTurns {
		s.seenTurns[sid] = append(cur, entry)
	} else {
		// Retain seen[0] (Turn 1 anchor) plus the most recent entries so long native=respect
		// sessions stay strictly bounded in memory.
		copy(cur[1:], cur[2:])
		cur[len(cur)-1] = entry
		s.seenTurns[sid] = cur
		if s.seenTruncated == nil {
			s.seenTruncated = make(map[string]bool)
		}
		s.seenTruncated[sid] = true
	}
	turn.seenSID = sid
}

// claudeTranscriptEntries is a test seam over transcriptEntries for claudeShim.
var claudeTranscriptEntries = transcriptEntries

func promptIsSubslice(haystack, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return false
	}
	for start := 0; start <= len(haystack)-len(needle); start++ {
		match := true
		for i := range needle {
			if !sameTurnPrompt(needle[i], haystack[start+i]) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// extractPreSessionPrefix splits out strictly pre-session prompts from transcript entries,
// anchoring to this shim's observed turn UUIDs (or observed local prompt sequence when entries
// have no UUIDs) so overlapping future turns or truncated 600 KB transcript tails cannot leak
// into Turn 1 or cached history, and stripping prompts already in local events.jsonl.
func extractPreSessionPrefix(entries []transcriptPrompt, seen []claudeSeenTurn, seenTruncated bool, priorInEvents []string) []string {
	if len(entries) == 0 {
		return nil
	}
	cut := len(entries)
	matchedByUUID := false
	if len(seen) > 0 {
		seenUUIDIdx := make(map[string]int, len(seen))
		for idx, t := range seen {
			if t.uuid != "" {
				if _, exists := seenUUIDIdx[t.uuid]; !exists {
					seenUUIDIdx[t.uuid] = idx
				}
			}
		}
		if len(seenUUIDIdx) > 0 {
			for i, e := range entries {
				if e.uuid == "" {
					continue
				}
				if seenIdx, ok := seenUUIDIdx[e.uuid]; ok {
					// If only a later observed turn (seenIdx > 0) appears in the 600 KB tail,
					// Turn 1 was truncated away and the pre-session boundary is lost; discard.
					if seenIdx > 0 {
						return nil
					}
					cut = i
					matchedByUUID = true
					break
				}
			}
		}
		if !matchedByUUID {
			if seenTruncated {
				return nil
			}
			// Fallback when transcript entries carry no UUIDs: find the longest prefix seen[0:bestM]
			// matching a suffix of entries.
			bestM := 0
			maxLen := min(len(seen), len(entries))
			for m := maxLen; m >= 1; m-- {
				match := true
				for i := 0; i < m; i++ {
					if !matchesSeenTurn(entries[len(entries)-m+i].text, seen[i]) {
						match = false
						break
					}
				}
				if match {
					bestM = m
					break
				}
			}
			// Guard against truncated 600 KB tails where a later subsequence seen[k:k+l] (k >= 1)
			// forms a strictly longer suffix alignment (e.g. seen=[C,D,C], entries=[D,C]: [D,C]
			// beats [C]), or where an unmatched later turn seen[k] (k >= bestM) appears inside
			// the candidate pre-session prefix.
			for k := 1; k < len(seen); k++ {
				maxLater := min(len(seen)-k, len(entries))
				for l := maxLater; l > bestM; l-- {
					match := true
					for i := 0; i < l; i++ {
						if !matchesSeenTurn(entries[len(entries)-l+i].text, seen[k+i]) {
							match = false
							break
						}
					}
					if match {
						return nil
					}
				}
			}
			cut = len(entries) - bestM
			if bestM < len(seen) {
				for _, later := range seen[max(1, bestM):] {
					if trim(later.prompt) == "" && later.promptHash == "" {
						continue
					}
					for _, e := range entries[:cut] {
						if matchesSeenTurn(e.text, later) {
							return nil
						}
					}
				}
			}
		}
	}
	before := make([]string, 0, cut)
	for _, e := range entries[:cut] {
		if trim(e.text) != "" {
			before = append(before, e.text)
		}
	}
	if len(before) == 0 {
		return nil
	}
	// Strip prompts already present in local events.jsonl from an earlier process on this sid.
	if len(priorInEvents) > 0 {
		if promptIsSubslice(priorInEvents, before) {
			return nil
		}
		maxOv := min(len(before), len(priorInEvents))
		for ov := maxOv; ov >= 1; ov-- {
			match := true
			for i := 0; i < ov; i++ {
				if !sameTurnPrompt(before[len(before)-ov+i], priorInEvents[i]) {
					match = false
					break
				}
			}
			if match {
				before = before[:len(before)-ov]
				break
			}
		}
	}
	if len(before) == 0 {
		return nil
	}
	if maxPrior := contextMinTurns - 1; len(before) > maxPrior {
		before = before[len(before)-maxPrior:]
	}
	return append([]string(nil), before...)
}

// sessionTranscriptPrefix scans ~/.claude/projects/*/<sid>.jsonl at most once per session in a
// single UUID-bearing pass and caches only the strictly pre-session prompt prefix, releasing
// pre-scan seenTurns tracking once cached.
func (s *claudeShim) sessionTranscriptPrefix(sid string, turn *claudeTurn, aborted func() bool) []string {
	if sid == "" || filepath.Base(sid) != sid || sid == "." || sid == ".." {
		return nil
	}
	s.transcriptMu.Lock()
	defer s.transcriptMu.Unlock()
	if s.transcriptLoaded[sid] {
		return append([]string(nil), s.transcriptPrefix[sid]...)
	}
	if aborted() {
		return nil
	}
	var entries []transcriptPrompt
	for _, dir := range globPaths(filepath.Join(s.app.home, ".claude", "projects", "*")) {
		candidate := filepath.Join(dir, sid+".jsonl")
		if isRegularACP(candidate, false) {
			var err error
			entries, _, err = claudeTranscriptEntries(candidate, "claude")
			if err != nil && !aborted() {
				s.app.logError("claude_shim.transcript", err)
			}
			break
		}
	}
	if aborted() {
		return nil
	}
	// Snapshot observed turns for this shim after reading the transcript so any Turn 2 that
	// entered stdin before/during the scan is included when locating the pre-session boundary,
	// then mark tracking done and release seenTurns for this sid.
	s.state.Lock()
	seen := append([]claudeSeenTurn(nil), s.seenTurns[sid]...)
	seenTruncated := s.seenTruncated[sid]
	if s.seenDone == nil {
		s.seenDone = make(map[string]bool)
	}
	s.seenDone[sid] = true
	delete(s.seenTurns, sid)
	delete(s.seenTruncated, sid)
	s.state.Unlock()
	if len(seen) == 0 && turn != nil && !turn.oversized {
		seen = []claudeSeenTurn{{
			uuid:       turn.uuid,
			prompt:     clip(normTurnPrompt(turn.prompt), 3000, 1000),
			promptHash: promptFingerprint(turn.prompt),
			started:    turn.started,
		}}
	}
	var priorInEvents []string
	if len(entries) > 0 && len(seen) > 0 && seen[0].started > 0 {
		if evs, err := s.app.events(eventTail); err == nil {
			for _, e := range evs {
				if e["kind"] == "prompt" && str(e["sid"]) == sid && number(e["ts"], 0) < seen[0].started {
					if p := str(e["prompt"]); trim(p) != "" {
						priorInEvents = append(priorInEvents, p)
					}
				}
			}
		}
	}
	cached := extractPreSessionPrefix(entries, seen, seenTruncated, priorInEvents)
	if s.transcriptLoaded == nil {
		s.transcriptLoaded = make(map[string]bool)
	}
	if s.transcriptPrefix == nil {
		s.transcriptPrefix = make(map[string][]string)
	}
	s.transcriptLoaded[sid] = true
	s.transcriptPrefix[sid] = cached
	return append([]string(nil), cached...)
}
