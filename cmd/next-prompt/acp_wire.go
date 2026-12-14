package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	acpSuggestionMethod = "_lody/session/prompt_suggestion"
	acpPredictionLimit  = 15 * time.Second
	acpDrainLimit       = 100 * time.Millisecond
)

type acpSession struct {
	generation uint64
	cwd        any
	sent       string
	text       strings.Builder
	previous   string
}

type acpPending struct {
	method     string
	sid        string
	generation uint64
	cwd        any
}

type acpWork struct {
	kind       string
	sid        string
	generation uint64
	turn       record
}

type acpProxy struct {
	app          app
	source       string
	host         record
	output       io.Writer
	outMu        sync.Mutex
	boundary     bool
	outputClosed bool
	outputErr    error // the host write failure that closed output
	onOutputErr  func(error)

	mu       sync.Mutex
	initID   string
	clientOK bool
	// agentHasNative: the agent advertised _meta.lody.promptSuggestions in its initialize result.
	// claimedNative: the proxy advertised it on the agent's behalf.
	// initPending: an initialize negotiation is in flight or failed metadata inspection; nativeState()
	// stays conservatively true until a matching initialize response establishes capabilities.
	agentHasNative bool
	claimedNative  bool
	initPending    bool
	pending        map[string]acpPending
	sessions       map[string]*acpSession
	queue          []acpWork
	wake           chan struct{}
	closed         bool
	done           chan struct{}
	cancel         context.CancelFunc

	// policy and predictors own their mutexes and never take mu or outMu.
	policy     policyCache
	predictors predictorSet
	dirsReady  bool // touched only by persist
}

func newACPProxy(a app, source string, output io.Writer) *acpProxy {
	return newACPProxyWithHost(a, source, output, nil)
}

func newACPProxyWithHost(a app, source string, output io.Writer, host record) *acpProxy {
	ctx, cancel := context.WithCancel(context.Background())
	if host != nil {
		host = copyRecord(host)
		host["shim"] = true
	}
	s := &acpProxy{
		app: a, source: source, host: host, output: output, boundary: true, pending: make(map[string]acpPending),
		sessions: make(map[string]*acpSession), wake: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel,
	}
	go s.persist(ctx)
	return s
}

// Called with mu held. A slow filesystem must not block either stdio pump.
func (s *acpProxy) enqueue(work acpWork) {
	if s.closed {
		return
	}
	s.queue = append(s.queue, work)
	s.wakeWorker()
}

func (s *acpProxy) wakeWorker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *acpProxy) drain() {
	// deliver holds mu through a host write, which a stalled host can block; the limit must not wait for it.
	go func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.wakeWorker()
	}()
	timer := time.NewTimer(acpDrainLimit)
	defer timer.Stop()
	defer s.cancel()
	select {
	case <-s.done:
	case <-timer.C:
	}
}

// canInject reports whether the host accepts injected suggestions on this connection. Called with mu held.
func (s *acpProxy) canInject() bool {
	return s.clientOK && (s.claimedNative || s.agentHasNative)
}

// currentPolicy is the ACP policy, re-read only when config.json changes. An agent with its own
// suggestions counts as a host signal for native suggestions. A switch to respect cancels in-flight
// predictions and a switch to shadow cancels override ones. Safe with or without mu held.
func (s *acpProxy) currentPolicy(agentHasNative bool) nativePolicy {
	if s.app.paused() {
		s.predictors.settle(nativeRespect)
		return nativeRespect
	}
	var host record
	if agentHasNative {
		host = record{"native_suggestions": true}
	}
	policy, _ := resolveNativePolicy(s.policy.config(s.app), entryACP, s.source, host)
	s.predictors.settle(policy)
	return policy
}

func (s *acpProxy) nativeState() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentHasNative || s.initPending
}

// ensureDirs creates the data directory on the first write, so a respected session writes nothing.
func (s *acpProxy) ensureDirs() error {
	if s.dirsReady {
		return nil
	}
	err := s.app.ensureDirs()
	s.dirsReady = err == nil
	return err
}

func (s *acpProxy) persist(ctx context.Context) {
	defer close(s.done)
	var predictors sync.WaitGroup
	defer predictors.Wait()
	host := s.host
	for range s.wake {
		s.mu.Lock()
		work, closed := s.queue, s.closed
		s.queue = nil
		s.mu.Unlock()
		if len(work) > 0 && host == nil {
			_, host = hostInfo(s.source)
			host["shim"] = true
		}
		for _, item := range work {
			if ctx.Err() != nil {
				return
			}
			if item.kind == "adapter" {
				if s.app.paused() {
					continue
				}
				if err := s.ensureDirs(); err != nil {
					continue
				}
				s.app.logError("shim.handshake", s.app.append(item.turn))
				continue
			}
			policy := s.currentPolicy(s.nativeState())
			if policy == nativeRespect {
				continue
			}
			if err := s.ensureDirs(); err != nil {
				continue
			}
			item.turn["host"] = host
			if item.kind == "prompt" {
				message, err := s.app.turnStarted(item.turn)
				if err == nil && policy == nativeOverride {
					// Start clears follow the input queue, including rapid consecutive prompts.
					_, err = s.deliver(item.sid, 0, message)
					if errors.Is(err, errPolicySuppressed) {
						err = nil
					}
				}
				s.app.logError("shim.turn_started", err)
				continue
			}
			cfg := s.app.config()
			stop, err := s.app.recordTurnEnd(item.turn, cfg)
			if err != nil {
				s.app.logError("shim.turn_ended", err)
				continue
			}
			predictionCtx, done := s.predictors.add(ctx, policy)
			predictors.Add(1)
			go func(item acpWork) {
				defer predictors.Done()
				defer done()
				predictionCtx, cancel := context.WithTimeout(predictionCtx, acpPredictionLimit)
				defer cancel()
				aborted := predictionAbort(policy, func() nativePolicy { return s.currentPolicy(s.nativeState()) })
				mode, deliver := deliveryUI, deliverMessage(func(message record) (bool, error) {
					return s.deliver(item.sid, item.generation, message)
				})
				if policy == nativeShadow {
					mode, deliver = deliveryShadow, nil
				}
				err := s.app.suggest(predictionCtx, stop, cfg, nil, nil, mode, deliver, aborted)
				if !quietPredictionError(err, aborted) {
					s.app.logError("shim.turn_ended", err)
				}
			}(item)
		}
		if closed {
			return
		}
	}
}

// Called with mu held.
func (s *acpProxy) session(id string) *acpSession {
	if s.sessions[id] == nil {
		s.sessions[id] = &acpSession{}
	}
	return s.sessions[id]
}

var t3UserRequest = regexp.MustCompile(`(?s)<user_request>\n?(.*)\n?</user_request>`)

func (s *acpProxy) invalidateTurns(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid != "" {
		sess := s.session(sid)
		sess.generation++
		sess.text.Reset()
		sess.previous = ""
		return
	}
	for _, sess := range s.sessions {
		sess.generation++
		sess.text.Reset()
		sess.previous = ""
	}
}

func (s *acpProxy) fromHost(line []byte) {
	if len(line) > acpMaxInspectBytes {
		meta := inspectOversizedJSON(line)
		if meta.valid && meta.method == "initialize" {
			s.mu.Lock()
			s.initID, s.clientOK = meta.idKey, false
			// Fail closed via initPending until a matching initialize response establishes capabilities.
			s.agentHasNative, s.claimedNative, s.initPending = false, false, true
			s.mu.Unlock()
			return
		}
		if meta.jsonValid && !meta.valid {
			s.mu.Lock()
			s.initID, s.clientOK = "", false
			s.agentHasNative, s.claimedNative, s.initPending = false, false, true
			s.mu.Unlock()
			s.invalidateTurns("")
			return
		}
		// Host JSON-RPC responses (e.g. >2 MB fs/read_text_file results) carry result/error and
		// no method; leave active turns intact so their stop is not dropped.
		if !meta.valid || meta.method == "session/prompt" || (meta.method == "" && !meta.hasResultOrError) {
			s.invalidateTurns(meta.paramSessionID)
		}
		return
	}
	message := decodeACP(line)
	params := object(message["params"])
	if params == nil {
		return
	}
	key := acpID(message)
	method := str(message["method"])
	switch method {
	case "initialize":
		lody := object(object(object(params["clientCapabilities"])["_meta"])["lody"])
		version, _ := object(lody["promptSuggestions"])["version"].(json.Number)
		value, _ := version.Float64()
		s.mu.Lock()
		s.initID, s.clientOK = key, value == 1
		// A repeated initialize is a new negotiation on the same transport. Hold initPending=true
		// until a matching initialize response succeeds so untrackable or failed-inspection
		// negotiations fail closed under the default policy instead of overriding blindly.
		s.agentHasNative, s.claimedNative, s.initPending = false, false, true
		s.mu.Unlock()
	case "session/new", "session/load":
		s.mu.Lock()
		if sid, ok := params["sessionId"].(string); method == "session/load" && ok {
			s.session(sid).cwd = params["cwd"]
		} else if key != "" {
			s.pending[key] = acpPending{method: "new", cwd: params["cwd"]}
		}
		s.mu.Unlock()
	case "session/prompt":
		sid, ok := params["sessionId"].(string)
		if !ok {
			return
		}
		if s.app.paused() {
			s.predictors.settle(nativeRespect)
		}
		prompt := trim(blockText(list(params["prompt"]), false))
		if strings.Contains(prompt, "<t3_code_instructions>") {
			if wrapped := t3UserRequest.FindStringSubmatch(prompt); wrapped != nil {
				prompt = trim(wrapped[1])
			}
		}
		s.mu.Lock()
		now := timestamp(time.Now())
		session := s.session(sid)
		session.generation++
		session.text.Reset()
		session.previous = ""
		if key != "" {
			s.pending[key] = acpPending{method: method, sid: sid, generation: session.generation}
		}
		s.enqueue(acpWork{kind: "prompt", sid: sid, generation: session.generation,
			turn: record{"source": s.source, "sid": sid, "ts": now, "cwd": session.cwd, "prompt": prompt}})
		s.mu.Unlock()
	}
}

func (s *acpProxy) update(params record) {
	sid, ok := params["sessionId"].(string)
	if !ok {
		return
	}
	update := object(params["update"])
	for _, meta := range []record{object(params["_meta"]), object(update["_meta"])} {
		for key := range meta {
			if strings.Contains(key, "subagent") {
				return
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.session(sid)
	switch update["sessionUpdate"] {
	case "agent_message_chunk":
		content := object(update["content"])
		if content["type"] == "text" {
			session.text.WriteString(str(content["text"]))
		}
	case "tool_call":
		if final := trim(session.text.String()); final != "" {
			session.previous = final
			session.text.Reset()
		}
	}
}

func (s *acpProxy) resetSessionText(sid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid != "" {
		if sess := s.sessions[sid]; sess != nil {
			sess.text.Reset()
			sess.previous = ""
		}
		return
	}
	for _, sess := range s.sessions {
		sess.text.Reset()
		sess.previous = ""
	}
}

// fromAgent inspects one agent line. rewritten replaces the line when non-nil; drop withholds it.
func (s *acpProxy) fromAgent(line []byte) (rewritten []byte, drop bool) {
	if len(line) > acpMaxInspectBytes {
		meta := inspectOversizedJSON(line)
		if !meta.valid {
			return nil, false
		}
		if meta.method != "" {
			switch meta.method {
			case "session/update":
				s.resetSessionText(meta.paramSessionID)
			case acpSuggestionMethod:
				if native := s.nativeState(); !meta.hasID && native && s.currentPolicy(native) == nativeOverride {
					return nil, true
				}
			}
			return nil, false
		}
		if !meta.hasID || meta.idKey == "" {
			return nil, false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		pending, known := s.pending[meta.idKey]
		delete(s.pending, meta.idKey)
		if s.initID != "" && meta.idKey == s.initID {
			s.initID = ""
			s.agentHasNative, s.claimedNative, s.initPending = meta.initHasNative, false, false
			policy := s.currentPolicy(s.agentHasNative)
			if policy != nativeRespect {
				state := "host_does_not_support_suggestions"
				if s.clientOK {
					switch {
					case !meta.hasResultObj:
						state = "no_initialize_result"
					case s.agentHasNative && policy == nativeOverride:
						state = "active_override"
					case s.agentHasNative:
						state = "agent_has_its_own"
					case policy == nativeShadow:
						state = "shadow"
					default:
						state = "oversized_initialize"
					}
				}
				s.enqueue(acpWork{kind: "adapter", turn: record{"v": 1, "kind": "adapter", "source": s.source,
					"ts": timestamp(time.Now()), "state": state, "pid": os.Getpid()}})
			}
		}
		if known && pending.method == "session/prompt" {
			if sess := s.sessions[pending.sid]; sess != nil && sess.generation == pending.generation {
				sess.text.Reset()
				sess.previous = ""
			}
		}
		return nil, false
	}
	message := decodeACP(line)
	if message == nil {
		return nil, false
	}
	_, hasID := message["id"]
	if method, request := message["method"]; request {
		switch method {
		case "session/update":
			s.update(object(message["params"]))
		case acpSuggestionMethod:
			// Under override the proxy's suggestion replaces the agent's own; requests still pass.
			if native := s.nativeState(); !hasID && native && s.currentPolicy(native) == nativeOverride {
				return nil, true
			}
		}
		return nil, false
	}
	if !hasID {
		return nil, false
	}
	key := acpID(message)
	if key == "" {
		return nil, false
	}
	result := object(message["result"])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := timestamp(time.Now())
	pending, known := s.pending[key]
	delete(s.pending, key)
	if s.initID != "" && key == s.initID {
		s.initID = ""
		return s.initialize(message, result, now), false
	}
	if !known {
		return nil, false
	}
	if pending.method == "new" {
		if sid, ok := result["sessionId"].(string); ok {
			s.session(sid).cwd = pending.cwd
		}
		return nil, false
	}
	session := s.session(pending.sid)
	if session.generation != pending.generation {
		return nil, false
	}
	final := trim(session.text.String())
	if final == "" {
		final = session.previous
	}
	session.text.Reset()
	session.previous = ""
	reason := result["stopReason"]
	if result == nil {
		reason = "error"
	}
	outcome := "failed"
	switch reason {
	case "end_turn":
		outcome = "completed"
	case "cancelled":
		outcome = "cancelled"
	}
	s.enqueue(acpWork{kind: "stop", sid: pending.sid, generation: pending.generation,
		turn: record{"source": s.source, "sid": pending.sid, "ts": now, "cwd": session.cwd,
			"reason": reason, "outcome": outcome, "assistant": final}})
	return nil, false
}

func ensureACPObject(parent record, key string) record {
	v, exists := parent[key]
	if !exists {
		child := record{}
		parent[key] = child
		return child
	}
	return object(v)
}

// Called with mu held. A nil replacement means send the original bytes. Under respect nothing is
// claimed or logged; under shadow nothing is claimed; under override the proxy claims suggestions
// unless the agent has its own, whose frames it then replaces.
func (s *acpProxy) initialize(message, result record, now float64) []byte {
	s.agentHasNative, s.claimedNative, s.initPending = false, false, false
	state := "host_does_not_support_suggestions"
	var replacement []byte
	var lody record
	if result != nil {
		if caps := object(result["agentCapabilities"]); caps != nil {
			if meta := object(caps["_meta"]); meta != nil {
				if existingLody := object(meta["lody"]); existingLody != nil {
					s.agentHasNative = truthy(existingLody["promptSuggestions"])
				}
			}
		}
	}
	if s.clientOK {
		state = "no_initialize_result"
		if result != nil {
			caps := ensureACPObject(result, "agentCapabilities")
			if caps == nil {
				return nil
			}
			meta := ensureACPObject(caps, "_meta")
			if meta == nil {
				return nil
			}
			lody = ensureACPObject(meta, "lody")
			state = "agent_has_its_own"
			s.agentHasNative = lody != nil && truthy(lody["promptSuggestions"])
		}
	}
	policy := s.currentPolicy(s.agentHasNative)
	switch {
	case policy == nativeRespect:
		return nil
	case state != "agent_has_its_own":
	case policy == nativeShadow:
		if !s.agentHasNative {
			state = "shadow"
		}
	case s.agentHasNative:
		state = "active_override"
	case lody != nil:
		lody["promptSuggestions"] = record{"version": 1}
		replacement, _ = encodeACP(message)
		if replacement != nil {
			s.claimedNative, state = true, "active"
		}
	}
	s.enqueue(acpWork{kind: "adapter", turn: record{"v": 1, "kind": "adapter", "source": s.source,
		"ts": now, "state": state, "pid": os.Getpid()}})
	return replacement
}

func encodeACP(message record) ([]byte, error) {
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(message); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func (s *acpProxy) forwardAgent(line []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.outputClosed {
		return s.outputErr
	}
	// A clear or suggestion generated for this response must follow it on the wire.
	rewritten, drop := s.fromAgent(line)
	if drop {
		return nil
	}
	if rewritten != nil {
		line = rewritten
	}
	_, err := s.output.Write(line)
	if err != nil {
		// The host side is gone or broken; nothing more may be injected after a partial line.
		s.boundary, s.outputClosed, s.outputErr = false, true, err
		return err
	}
	s.boundary = len(line) > 0 && line[len(line)-1] == '\n'
	return nil
}

func (s *acpProxy) deliver(sid string, generation uint64, message record) (bool, error) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.outputClosed || !s.boundary {
		return false, nil
	}
	// Hold mu through the write, as the Claude shim does: a session/prompt the proxy has read
	// either lands before this check (stale) or waits until the suggestion is on the wire.
	s.mu.Lock()
	defer s.mu.Unlock()
	// Re-checked under both locks so a switch away from override never lets an in-flight prediction
	// write over the agent's resumed native frames.
	if s.currentPolicy(s.agentHasNative) != nativeOverride {
		return false, errPolicySuppressed
	}
	sess := s.session(sid)
	if !s.canInject() {
		return false, nil
	}
	if generation != 0 && sess.generation != generation {
		return false, errStaleDelivery
	}
	var text any
	if message["type"] == "suggestion" {
		value := str(message["text"])
		if value == sess.sent {
			value += " "
		}
		text = value
	}
	params := record{"sessionId": sid, "result": record{"type": "completed", "text": text}}
	if id := str(message["id"]); id != "" {
		params["suggestionId"] = id
	}
	line, err := encodeACP(record{"jsonrpc": "2.0", "method": acpSuggestionMethod, "params": params})
	if err != nil {
		return false, err
	}
	if _, err := s.output.Write(line); err != nil {
		s.boundary, s.outputClosed, s.outputErr = false, true, err
		if s.onOutputErr != nil {
			s.onOutputErr(err)
		}
		return false, err
	}
	if text != nil {
		sess.sent = text.(string)
	}
	return text != nil, nil
}
