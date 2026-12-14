package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

type claudeTurn struct {
	prompt, sid, uuid, loggedSID, seenSID string
	started                               float64
	cancelled                             bool
	oversized                             bool
}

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
	outputClosed        bool
	outputErr           error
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

// Called with state held. It reports whether Claude's own suggestion is forwarded (always under
// respect unlogged, for the current turn under shadow, and never under override) and returns a
// prediction_alt record to persist only after the write outcome is known.
func (s *claudeShim) prepareNative(msg record, policy nativePolicy) (bool, record) {
	if policy == nativeRespect {
		s.nativeStop, s.nativeTurn = nil, nil
		return true, nil
	}
	stop, turn := s.nativeStop, s.nativeTurn
	text, ok := msg["suggestion"].(string)
	if stop == nil || !ok || msg["session_id"] != stop["sid"] {
		return false, nil
	}
	s.nativeStop, s.nativeTurn = nil, nil
	forwarded := policy == nativeShadow && s.latest == turn && !turn.cancelled
	rec := record{"v": 1, "kind": "prediction_alt", "source": "claude", "sid": stop["sid"],
		"stop_id": stop["stop_id"], "ts": timestamp(time.Now()), "model_id": nativeClaudeModel,
		"text": text, "filter": optional(filterReason(text, str(stop["assistant"]))),
		"delivered": false}
	return forwarded, rec
}

func (s *claudeShim) persistNative(rec record, delivered bool) {
	if rec == nil {
		return
	}
	rec["delivered"] = delivered
	err := s.app.append(rec)
	s.app.logError("claude_shim.native", err)
}

func (s *claudeShim) writeOutput(line []byte) error {
	if len(line) > acpMaxInspectBytes {
		meta := inspectOversizedJSON(line)
		s.outMu.Lock()
		defer s.outMu.Unlock()
		if s.outputClosed {
			return s.outputErr
		}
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
	if s.outputClosed {
		return s.outputErr
	}
	s.state.Lock()
	var turn *claudeTurn
	var ended record
	var nativeRec record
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
			if text := claudeText(msg); trim(text) != "" {
				s.assistant = text
			}
		}
	case "result":
		turn, ended = s.finishTurn(msg, policy)
	case "prompt_suggestion":
		var forwarded bool
		forwarded, nativeRec = s.prepareNative(msg, policy)
		drop = !forwarded
	}
	s.state.Unlock()
	if drop {
		s.persistNative(nativeRec, false)
		return nil
	}
	if err := s.write(line); err != nil {
		s.persistNative(nativeRec, false)
		return err
	}
	s.persistNative(nativeRec, true)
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

// Called with outMu held.
func (s *claudeShim) write(line []byte) error {
	if s.outputClosed {
		return s.outputErr
	}
	_, err := s.output.Write(line)
	if err != nil {
		s.inject, s.boundary, s.outputClosed, s.outputErr = false, false, true, err
		return err
	}
	s.boundary = len(line) > 0 && line[len(line)-1] == '\n'
	return nil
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
	if s.outputClosed || !s.inject || !s.boundary {
		return false, nil
	}
	if s.latest != turn || turn.cancelled {
		return false, errStaleDelivery
	}
	err = s.write(data)
	if err != nil {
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
