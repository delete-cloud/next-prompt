package shim

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type claudeTurn struct {
	prompt, sid, uuid, loggedSID, seenSID string
	started                               float64
	cancelled                             bool
	oversized                             bool
	paused                                bool
}

type claudeShim struct {
	app    store.App
	output io.Writer
	outMu  sync.Mutex
	state  sync.Mutex

	sid, cwd, assistant string
	host                store.Record
	pending             []*claudeTurn
	latest, nativeTurn  *claudeTurn
	nativeStop          store.Record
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
	policy     store.PolicyCache
	predictors store.PredictorSet
}

func newClaudeShim(a store.App, sid string, out io.Writer, host store.Record) *claudeShim {
	ctx, cancel := context.WithCancel(context.Background())
	if host == nil {
		_, host = store.HostInfo("claude")
	} else {
		host = store.CopyRecord(host)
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

// currentPolicyWithPaused resolves the claude-np policy together with whether the app is paused.
// A switch to respect cancels in-flight predictions and a switch to shadow cancels override ones.
func (s *claudeShim) currentPolicyWithPaused() (store.NativePolicy, bool) {
	if s.app.Paused() {
		s.predictors.Settle(store.NativeRespect)
		return store.NativeRespect, true
	}
	policy, _ := store.ResolveNativePolicy(s.policy.Config(s.app), store.EntryClaudeShim, "claude", nil)
	s.predictors.Settle(policy)
	return policy, false
}

// currentPolicy is the claude-np policy, re-read only when config.json changes. A switch to respect
// cancels in-flight predictions and a switch to shadow cancels override ones.
func (s *claudeShim) currentPolicy() store.NativePolicy {
	policy, _ := s.currentPolicyWithPaused()
	return policy
}

func claudeText(frame store.Record) string {
	content := store.Object(frame["message"])["content"]
	if text, ok := content.(string); ok {
		return text
	}
	return engine.BlockText(store.List(content), false)
}

func (s *claudeShim) base(sid string) store.Record {
	return store.Record{"source": "claude", "sid": sid, "cwd": s.cwd, "host": s.host}
}

func (s *claudeShim) start(turn *claudeTurn, sid string) {
	if sid == "" || turn.loggedSID == sid || turn.oversized || turn.paused {
		return
	}
	s.recordSeenTurn(turn, sid)
	rec := s.base(sid)
	rec["prompt"], rec["ts"] = turn.prompt, turn.started
	_, err := engine.TurnStarted(s.app, rec)
	if err != nil {
		s.app.LogError("claude_shim.start", err)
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
		policy, paused := s.currentPolicyWithPaused()
		s.state.Lock()
		defer s.state.Unlock()
		// Turns are tracked in memory under every policy so staleness stays exact across a switch.
		// Admission pause state is frozen so turns started while paused never persist or predict
		// retroactively if next-prompt is resumed before result arrives.
		turn := &claudeTurn{prompt: claudeText(msg), sid: store.Str(msg["session_id"]),
			uuid: store.Str(msg["uuid"]), started: store.Timestamp(time.Now()), paused: paused}
		s.pending = append(s.pending, turn)
		s.latest = turn
		resolvedSID := store.StringOr(s.sid, turn.sid)
		s.recordSeenTurn(turn, resolvedSID)
		if !paused && policy != store.NativeRespect {
			s.start(turn, resolvedSID)
		}
	case "control_request":
		if store.Object(msg["request"])["subtype"] != "interrupt" {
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
func (s *claudeShim) finishTurn(msg store.Record, policy store.NativePolicy) (*claudeTurn, store.Record) {
	s.nativeStop, s.nativeTurn = nil, nil
	assistant := s.assistant
	s.assistant = ""
	if len(s.pending) == 0 {
		return nil, nil
	}
	answered := store.List(msg["user_message_uuids"])
	if answered == nil {
		answered = []any{msg["user_message_uuid"]}
	}
	index := 0
	for i, turn := range s.pending {
		for _, id := range answered {
			if turn.uuid != "" && turn.uuid == store.Str(id) {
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
	sid := store.StringOr(msg["session_id"], store.StringOr(s.sid, turn.sid))
	if sid == "" {
		return nil, nil
	}

	s.sid = sid
	s.recordSeenTurn(turn, sid)
	if turn.paused || policy == store.NativeRespect {
		return nil, nil
	}
	s.start(turn, sid)
	subtype := store.Str(msg["subtype"])
	cancelled := []string{"interrupt", "interrupted", "cancelled", "canceled"}
	outcome := "failed"
	switch {
	case turn.cancelled || slices.Contains(cancelled, subtype) || slices.Contains(cancelled, store.Str(msg["stop_reason"])):
		outcome = "cancelled"
	case subtype == "success" && !store.Truthy(msg["is_error"]):
		outcome = "completed"
	}
	end := s.base(sid)
	end["outcome"], end["reason"], end["ts"], end["assistant"] = outcome, store.Optional(subtype), store.Timestamp(time.Now()), store.StringOr(msg["result"], assistant)
	return turn, end
}

// Called with state held. It reports whether Claude's own suggestion is forwarded (always under
// respect unlogged, for the current turn or unlinked frames under shadow, and never under
// override) and returns a prediction_alt record to persist only after the write outcome is known.
func (s *claudeShim) prepareNative(msg store.Record, policy store.NativePolicy) (bool, store.Record) {
	if policy == store.NativeRespect {
		s.nativeStop, s.nativeTurn = nil, nil
		return true, nil
	}
	stop, turn := s.nativeStop, s.nativeTurn
	text, ok := msg["suggestion"].(string)
	if stop == nil || !ok || msg["session_id"] != stop["sid"] {
		return policy == store.NativeShadow, nil
	}
	s.nativeStop, s.nativeTurn = nil, nil
	forwarded := policy == store.NativeShadow && s.latest == turn && !turn.cancelled
	rec := store.Record{"v": 1, "kind": "prediction_alt", "source": "claude", "sid": stop["sid"],
		"stop_id": stop["stop_id"], "ts": store.Timestamp(time.Now()), "model_id": NativeClaudeModel,
		"text": text, "filter": store.Optional(engine.FilterReason(text, store.Str(stop["assistant"]))),
		"delivered": false}
	return forwarded, rec
}

func (s *claudeShim) persistNative(rec store.Record, delivered bool) {
	if rec == nil {
		return
	}
	rec["delivered"] = delivered
	err := s.app.Append(rec)
	s.app.LogError("claude_shim.native", err)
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
	var policy store.NativePolicy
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
	var ended store.Record
	var nativeRec store.Record
	drop := false
	switch msg["type"] {
	case "system":
		if msg["subtype"] == "init" {
			s.sid, s.cwd = store.StringOr(msg["session_id"], s.sid), store.StringOr(msg["cwd"], s.cwd)
			for _, pending := range s.pending {
				resolved := store.StringOr(s.sid, pending.sid)
				s.recordSeenTurn(pending, resolved)
				if !pending.paused && policy != store.NativeRespect {
					s.start(pending, resolved)
				}
			}
		}
	case "assistant":
		if !store.Truthy(msg["parent_tool_use_id"]) {
			if text := claudeText(msg); store.Trim(text) != "" {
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
	cfg := s.app.Config()
	stop, err := engine.RecordTurnEnd(s.app, ended, cfg)
	if err != nil {
		s.app.LogError("claude_shim.end", err)
		return nil
	}
	s.state.Lock()
	s.nativeStop, s.nativeTurn = stop, turn
	s.state.Unlock()
	if stop["skip"] == nil {
		ctx, done := s.predictors.Add(s.ctx, policy)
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
func (s *claudeShim) predict(parent context.Context, done func(), turn *claudeTurn, stop store.Record, cfg store.Configuration, policy store.NativePolicy) {
	defer s.workers.Done()
	defer done()
	ctx, cancel := context.WithTimeout(parent, acpPredictionLimit)
	defer cancel()
	aborted := store.PredictionAbort(policy, s.currentPolicy)
	if aborted() {
		return
	}
	sid := store.Str(stop["sid"])
	prior := s.sessionTranscriptPrefix(sid, turn, aborted)
	mode := engine.DeliveryUI
	if policy == store.NativeShadow {
		mode = engine.DeliveryShadow
	}
	err := engine.SuggestWithPrior(s.app, ctx, stop, cfg, prior, nil, nil, mode, func(message store.Record) (bool, error) {
		if message["type"] != "suggestion" {
			return false, nil
		}
		return s.deliver(turn, sid, store.Str(message["text"]))
	}, aborted)
	if !store.QuietPredictionError(err, aborted) {
		s.app.LogError("claude_shim.predict", err)
	}
}

func (s *claudeShim) deliver(turn *claudeTurn, sid, text string) (bool, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return false, err
	}
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	uuid := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	data, err := store.JSONLine(store.Record{"type": "prompt_suggestion", "session_id": sid, "uuid": uuid, "suggestion": text})
	if err != nil {
		return false, err
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	s.state.Lock()
	defer s.state.Unlock()
	// Re-checked under the output lock so a switch away from override never lets an in-flight
	// prediction overwrite Claude's resumed native suggestion.
	if s.currentPolicy() != store.NativeOverride {
		return false, store.ErrPolicySuppressed
	}
	if s.outputClosed || !s.inject || !s.boundary {
		return false, nil
	}
	if s.latest != turn || turn.cancelled {
		return false, engine.ErrStaleDelivery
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
