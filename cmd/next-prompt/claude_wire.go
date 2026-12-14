package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type claudeTurn struct {
	prompt, sid, uuid, loggedSID, seenSID string
	started                               float64
	cancelled                             bool
	oversized                             bool
}

type claudeSeenTurn struct {
	uuid       string
	prompt     string
	promptHash string
	started    float64
}

const claudeMaxTrackedSeenTurns = contextMaxTurns

type claudeShim struct {
	app    app
	output io.Writer
	outMu  sync.Mutex
	state  sync.Mutex

	sid, cwd, assistant string
	host                record
	pending             []*claudeTurn
	latest, nativeTurn  *claudeTurn
	nativeStop          record
	seenTurns           map[string][]claudeSeenTurn
	seenDone            map[string]bool
	seenTruncated       map[string]bool
	inject, boundary    bool
	onOutputErr         func(error)
	ctx                 context.Context
	cancel              context.CancelFunc
	workers             sync.WaitGroup

	// transcriptMu guards one-time per-session transcript prefix recovery in predict().
	// Lock order: transcriptMu -> state (state never acquires transcriptMu; outMu never acquires transcriptMu).
	transcriptMu     sync.Mutex
	transcriptLoaded map[string]bool
	transcriptPrefix map[string][]string

	// policy and predictors own their mutexes and never take state or outMu, so they are safe to
	// use with or without those locks held.
	policy     policyCache
	predictors predictorSet
}

func newClaudeShim(a app, sid string, out io.Writer, host record) *claudeShim {
	ctx, cancel := context.WithCancel(context.Background())
	if host == nil {
		_, host = hostInfo("claude")
	} else {
		host = copyRecord(host)
	}
	host["shim"] = true
	cwd, _ := os.Getwd()
	return &claudeShim{app: a, output: out, sid: sid, cwd: cwd, host: host,
		seenTurns:        make(map[string][]claudeSeenTurn),
		seenDone:         make(map[string]bool),
		seenTruncated:    make(map[string]bool),
		transcriptLoaded: make(map[string]bool), transcriptPrefix: make(map[string][]string),
		inject: true, boundary: true, ctx: ctx, cancel: cancel}
}

// currentPolicy is the claude-np policy, re-read only when config.json changes. A switch to respect
// cancels in-flight predictions and a switch to shadow cancels override ones.
func (s *claudeShim) currentPolicy() nativePolicy {
	if s.app.paused() {
		s.predictors.settle(nativeRespect)
		return nativeRespect
	}
	policy, _ := resolveNativePolicy(s.policy.config(s.app), entryClaudeShim, "claude", nil)
	s.predictors.settle(policy)
	return policy
}

func claudeText(frame record) string {
	content := object(frame["message"])["content"]
	if text, ok := content.(string); ok {
		return text
	}
	return blockText(list(content), false)
}

func (s *claudeShim) base(sid string) record {
	return record{"source": "claude", "sid": sid, "cwd": s.cwd, "host": s.host}
}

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

func (s *claudeShim) start(turn *claudeTurn, sid string) {
	if sid == "" || turn.loggedSID == sid || turn.oversized {
		return
	}
	s.recordSeenTurn(turn, sid)
	rec := s.base(sid)
	rec["prompt"], rec["ts"] = turn.prompt, turn.started
	_, err := s.app.turnStarted(rec)
	if err != nil {
		s.app.logError("claude_shim.start", err)
		return
	}
	turn.loggedSID = sid
}

func (s *claudeShim) readInput(line []byte) {
	if len(line) > acpMaxInspectBytes {
		meta := inspectOversizedJSON(line)
		s.state.Lock()
		defer s.state.Unlock()
		switch {
		case !meta.valid || meta.msgType == "" || meta.msgType == "user":
			if s.latest != nil {
				s.latest.cancelled = true
			}
			turn := &claudeTurn{sid: meta.sessionID, uuid: meta.uuid, cancelled: true, oversized: true}
			if meta.valid && meta.msgType == "user" {
				// Enqueue a non-logging placeholder so a subsequent normal turn cannot be consumed
				// when this oversized turn's result arrives before or without matching UUIDs.
				s.pending = append(s.pending, turn)
			}
			s.latest = turn
			s.nativeStop, s.nativeTurn = nil, nil
		case meta.msgType == "control_request" && (meta.requestSubtype == "" || meta.requestSubtype == "interrupt"):
			for _, turn := range s.pending {
				turn.cancelled = true
			}
			if s.latest != nil {
				s.latest.cancelled = true
			}
		}
		return
	}
	msg := decodeACP(line)
	switch msg["type"] {
	case "user":
		policy := s.currentPolicy()
		s.state.Lock()
		defer s.state.Unlock()
		// Turns are tracked in memory under every policy so staleness stays exact across a switch.
		turn := &claudeTurn{prompt: claudeText(msg), sid: str(msg["session_id"]),
			uuid: str(msg["uuid"]), started: timestamp(time.Now())}
		s.pending = append(s.pending, turn)
		s.latest = turn
		resolvedSID := stringOr(s.sid, turn.sid)
		s.recordSeenTurn(turn, resolvedSID)
		if policy != nativeRespect {
			s.start(turn, resolvedSID)
		}
	case "control_request":
		if object(msg["request"])["subtype"] != "interrupt" {
			return
		}
		s.state.Lock()
		defer s.state.Unlock()
		for _, turn := range s.pending {
			turn.cancelled = true
		}
		if s.latest != nil {
			s.latest.cancelled = true
		}
	}
}

// Called with state held. Under respect the turn is only retired in memory.
func (s *claudeShim) finishTurn(msg record, policy nativePolicy) (*claudeTurn, record) {
	s.nativeStop, s.nativeTurn = nil, nil
	assistant := s.assistant
	s.assistant = ""
	if len(s.pending) == 0 {
		return nil, nil
	}
	answered := list(msg["user_message_uuids"])
	if answered == nil {
		answered = []any{msg["user_message_uuid"]}
	}
	index := 0
	for i, turn := range s.pending {
		for _, id := range answered {
			if turn.uuid != "" && turn.uuid == str(id) {
				index = i
			}
		}
	}
	turn := s.pending[index]
	for i := 0; i <= index; i++ {
		s.pending[i] = nil
	}
	s.pending = s.pending[index+1:]
	if turn.oversized {
		return nil, nil
	}
	sid := stringOr(msg["session_id"], stringOr(s.sid, turn.sid))
	if sid == "" {
		return nil, nil
	}

	s.sid = sid
	s.recordSeenTurn(turn, sid)
	if policy == nativeRespect {
		return nil, nil
	}
	s.start(turn, sid)
	subtype := str(msg["subtype"])
	cancelled := []string{"interrupt", "interrupted", "cancelled", "canceled"}
	outcome := "failed"
	switch {
	case turn.cancelled || includes(cancelled, subtype) || includes(cancelled, str(msg["stop_reason"])):
		outcome = "cancelled"
	case subtype == "success" && !truthy(msg["is_error"]):
		outcome = "completed"
	}
	end := s.base(sid)
	end["outcome"], end["reason"], end["ts"], end["assistant"] = outcome, optional(subtype), timestamp(time.Now()), stringOr(msg["result"], assistant)
	return turn, end
}

// Called with state held. It reports whether Claude's own suggestion is forwarded: always under
// respect (unlogged), for the current turn under shadow, and never under override.
func (s *claudeShim) recordNative(msg record, policy nativePolicy) bool {
	if policy == nativeRespect {
		s.nativeStop, s.nativeTurn = nil, nil
		return true
	}
	stop, turn := s.nativeStop, s.nativeTurn
	text, ok := msg["suggestion"].(string)
	if stop == nil || !ok || msg["session_id"] != stop["sid"] {
		return false
	}
	s.nativeStop, s.nativeTurn = nil, nil
	err := s.app.append(record{"v": 1, "kind": "prediction_alt", "source": "claude", "sid": stop["sid"],
		"stop_id": stop["stop_id"], "ts": timestamp(time.Now()), "model_id": nativeClaudeModel,
		"text": text, "filter": optional(filterReason(text, str(stop["assistant"])))})
	s.app.logError("claude_shim.native", err)
	return policy == nativeShadow && s.latest == turn && !turn.cancelled
}

func (s *claudeShim) writeOutput(line []byte) error {
	if len(line) > acpMaxInspectBytes {
		meta := inspectOversizedJSON(line)
		s.outMu.Lock()
		defer s.outMu.Unlock()
		if !meta.valid || meta.msgType == "" || meta.msgType == "result" {
			s.state.Lock()
			s.nativeStop, s.nativeTurn = nil, nil
			s.assistant = ""
			if meta.valid && meta.msgType == "result" && len(s.pending) > 0 {
				index := 0
				for i, turn := range s.pending {
					for _, id := range meta.userMessageUUIDs {
						if turn.uuid != "" && turn.uuid == id {
							index = i
						}
					}
				}
				for i := 0; i <= index; i++ {
					s.pending[i] = nil
				}
				s.pending = s.pending[index+1:]
			}
			s.state.Unlock()
		}
		return s.write(line)
	}
	msg := decodeACP(line)
	var policy nativePolicy
	switch msg["type"] {
	case "system", "result", "prompt_suggestion":
		policy = s.currentPolicy()
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.state.Lock()
	var turn *claudeTurn
	var ended record
	drop := false
	switch msg["type"] {
	case "system":
		if msg["subtype"] == "init" {
			s.sid, s.cwd = stringOr(msg["session_id"], s.sid), stringOr(msg["cwd"], s.cwd)
			for _, pending := range s.pending {
				resolved := stringOr(s.sid, pending.sid)
				s.recordSeenTurn(pending, resolved)
				if policy != nativeRespect {
					s.start(pending, resolved)
				}
			}
		}
	case "assistant":
		if !truthy(msg["parent_tool_use_id"]) {
			s.assistant = claudeText(msg)
		}
	case "result":
		turn, ended = s.finishTurn(msg, policy)
	case "prompt_suggestion":
		drop = !s.recordNative(msg, policy)
	}
	s.state.Unlock()
	if drop {
		return nil
	}
	if err := s.write(line); err != nil {
		return err
	}
	if ended == nil {
		return nil
	}
	cfg := s.app.config()
	stop, err := s.app.recordTurnEnd(ended, cfg)
	if err != nil {
		s.app.logError("claude_shim.end", err)
		return nil
	}
	s.state.Lock()
	s.nativeStop, s.nativeTurn = stop, turn
	s.state.Unlock()
	if stop["skip"] == nil {
		ctx, done := s.predictors.add(s.ctx, policy)
		s.workers.Add(1)
		go s.predict(ctx, done, turn, stop, cfg, policy)
	}
	return nil
}

// claudeTranscriptEntries is a test seam over transcriptEntries for claudeShim.
var claudeTranscriptEntries = transcriptEntries

func (s *claudeShim) write(line []byte) error {
	_, err := s.output.Write(line)
	s.boundary = len(line) > 0 && line[len(line)-1] == '\n'
	return err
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

// predict runs one prediction admitted under policy (override or shadow).
func (s *claudeShim) predict(parent context.Context, done func(), turn *claudeTurn, stop record, cfg configuration, policy nativePolicy) {
	defer s.workers.Done()
	defer done()
	ctx, cancel := context.WithTimeout(parent, acpPredictionLimit)
	defer cancel()
	aborted := predictionAbort(policy, s.currentPolicy)
	if aborted() {
		return
	}
	sid := str(stop["sid"])
	prior := s.sessionTranscriptPrefix(sid, turn, aborted)
	mode := deliveryUI
	if policy == nativeShadow {
		mode = deliveryShadow
	}
	err := s.app.suggestWithPrior(ctx, stop, cfg, prior, nil, nil, mode, func(message record) (bool, error) {
		if message["type"] != "suggestion" {
			return false, nil
		}
		return s.deliver(turn, sid, str(message["text"]))
	}, aborted)
	if !quietPredictionError(err, aborted) {
		s.app.logError("claude_shim.predict", err)
	}
}

func (s *claudeShim) deliver(turn *claudeTurn, sid, text string) (bool, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return false, err
	}
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	uuid := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	data, err := jsonLine(record{"type": "prompt_suggestion", "session_id": sid, "uuid": uuid, "suggestion": text})
	if err != nil {
		return false, err
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.state.Lock()
	defer s.state.Unlock()
	// Re-checked under the output lock so a switch away from override never lets an in-flight
	// prediction overwrite Claude's resumed native suggestion.
	if s.currentPolicy() != nativeOverride {
		return false, errPolicySuppressed
	}
	if !s.inject || !s.boundary {
		return false, nil
	}
	if s.latest != turn || turn.cancelled {
		return false, errStaleDelivery
	}
	err = s.write(data)
	if err != nil {
		s.inject, s.boundary = false, false
		if s.onOutputErr != nil {
			s.onOutputErr(err)
		}
	}
	return err == nil, err
}

func (s *claudeShim) closeOutput() {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.inject = false
}

func (s *claudeShim) drain() {
	done := make(chan struct{})
	go func() {
		s.workers.Wait()
		close(done)
	}()
	defer s.cancel()
	timer := time.NewTimer(acpDrainLimit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
