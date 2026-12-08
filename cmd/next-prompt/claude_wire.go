package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type claudeTurn struct {
	prompt, sid, uuid, loggedSID string
	started                      float64
	cancelled                    bool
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
	showNative          bool
	inject, boundary    bool
	ctx                 context.Context
	cancel              context.CancelFunc
	workers             sync.WaitGroup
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
	return &claudeShim{app: a, output: out, sid: sid, cwd: cwd, host: host, showNative: a.claudeNative(),
		inject: true, boundary: true, ctx: ctx, cancel: cancel}
}

func (a app) claudeNative() bool {
	var mode string
	return json.Unmarshal(a.config()["claude_suggestion"], &mode) == nil && mode == "native"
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
	if sid == "" || turn.loggedSID == sid {
		return
	}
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
	msg := decodeACP(line)
	switch msg["type"] {
	case "user":
		s.state.Lock()
		defer s.state.Unlock()
		turn := &claudeTurn{prompt: claudeText(msg), sid: str(msg["session_id"]),
			uuid: str(msg["uuid"]), started: timestamp(time.Now())}
		s.pending = append(s.pending, turn)
		s.latest = turn
		s.start(turn, stringOr(s.sid, turn.sid))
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

func (s *claudeShim) finishTurn(msg record) (*claudeTurn, record) {
	s.nativeStop, s.nativeTurn = nil, nil
	s.showNative = s.app.claudeNative()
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
	sid := stringOr(msg["session_id"], stringOr(s.sid, turn.sid))
	if sid == "" {
		return nil, nil
	}

	s.sid = sid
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

func (s *claudeShim) recordNative(msg record) bool {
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
	return s.showNative && s.latest == turn && !turn.cancelled
}

func (s *claudeShim) writeOutput(line []byte) error {
	msg := decodeACP(line)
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
				s.start(pending, stringOr(s.sid, pending.sid))
			}
		}
	case "assistant":
		if !truthy(msg["parent_tool_use_id"]) {
			s.assistant = claudeText(msg)
		}
	case "result":
		turn, ended = s.finishTurn(msg)
	case "prompt_suggestion":
		drop = !s.recordNative(msg)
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
		s.workers.Add(1)
		go s.predict(turn, stop, cfg, s.showNative)
	}
	return nil
}

func (s *claudeShim) write(line []byte) error {
	_, err := s.output.Write(line)
	s.boundary = len(line) > 0 && line[len(line)-1] == '\n'
	return err
}

func (s *claudeShim) predict(turn *claudeTurn, stop record, cfg configuration, native bool) {
	defer s.workers.Done()
	ctx, cancel := context.WithTimeout(s.ctx, acpPredictionLimit)
	defer cancel()
	sid := str(stop["sid"])
	var prompts []string
	if filepath.Base(sid) == sid && sid != "." && sid != ".." {
		for _, dir := range globPaths(filepath.Join(s.app.home, ".claude", "projects", "*")) {
			candidate := filepath.Join(dir, sid+".jsonl")
			if isRegularACP(candidate, false) {
				var err error
				prompts, _, err = transcriptHistory(candidate, "claude")
				s.app.logError("claude_shim.transcript", err)
				break
			}
		}
	}
	err := s.app.suggest(ctx, stop, cfg, prompts[max(0, len(prompts)-4):], nil, func(message record) (bool, error) {
		if native || message["type"] != "suggestion" {
			return false, nil
		}
		return s.deliver(turn, sid, str(message["text"]))
	})
	s.app.logError("claude_shim.predict", err)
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
	if !s.inject || !s.boundary {
		return false, nil
	}
	if s.latest != turn || turn.cancelled {
		return false, errStaleDelivery
	}
	err = s.write(data)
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
