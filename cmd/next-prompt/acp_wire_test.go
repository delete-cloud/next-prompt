package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testACPLine(t *testing.T, value record) []byte {
	t.Helper()
	data, err := encodeACP(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type acpWireFixture struct {
	app   app
	proxy *acpProxy
	wire  *bytes.Buffer
	model <-chan string
}

func newACPWireFixture(t *testing.T, suggestion string) acpWireFixture {
	t.Helper()
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	t.Setenv("NEXT_PROMPT_TOKEN", "fixture")
	model := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		model <- string(body)
		fmt.Fprintf(w, `{"model":"stub","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, "<next>"+suggestion+"</next>")
	}))
	t.Cleanup(server.Close)
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	var output bytes.Buffer
	proxy := newACPProxy(a, "devin", &output)
	t.Cleanup(proxy.drain)
	return acpWireFixture{a, proxy, &output, model}
}

func (f acpWireFixture) text(t *testing.T) []any {
	t.Helper()
	f.proxy.outMu.Lock()
	defer f.proxy.outMu.Unlock()
	var messages []any
	for _, data := range bytes.Split(f.wire.Bytes(), []byte{'\n'}) {
		if len(data) == 0 {
			continue
		}
		line := decodeACP(data)
		if line["method"] != acpSuggestionMethod {
			t.Fatalf("unexpected wire message: %s", data)
		}
		params := object(line["params"])
		result := object(params["result"])
		if result["type"] != "completed" || result["text"] == nil && params["suggestionId"] != nil ||
			result["text"] != nil && str(params["suggestionId"]) == "" {
			t.Fatalf("invalid suggestion payload: %s", data)
		}
		messages = append(messages, result["text"])
	}
	return messages
}

func (f acpWireFixture) events(t *testing.T) []record {
	t.Helper()
	events, err := f.app.events(0)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func awaitACP(t *testing.T, description string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func recordsOfKind(events []record, kind string) []record {
	var matches []record
	for _, e := range events {
		if e["kind"] == kind {
			matches = append(matches, e)
		}
	}
	return matches
}

func connectACP(t *testing.T, s *acpProxy, supports, native bool) []byte {
	t.Helper()
	caps, result := record{}, record{"agentCapabilities": record{"loadSession": true}}
	if supports {
		caps = record{"_meta": record{"lody": record{"promptSuggestions": record{"version": 1}}}}
	}
	if native {
		result = record{"agentCapabilities": record{"_meta": record{"lody": record{
			"promptSuggestions": record{"version": 1, "fixture": "native"},
		}}}}
	}
	s.fromHost(testACPLine(t, record{"id": 1, "method": "initialize", "params": record{"clientCapabilities": caps}}))
	out, _ := s.fromAgent(testACPLine(t, record{"id": 1, "result": result}))
	return out
}

func sendACPPrompt(t *testing.T, s *acpProxy, id int, sid, prompt string) {
	t.Helper()
	s.fromHost(testACPLine(t, record{"id": id, "method": "session/prompt", "params": record{
		"sessionId": sid, "prompt": []record{{"type": "text", "text": prompt}, {"type": "image"}},
	}}))
}

func updateACP(t *testing.T, s *acpProxy, sid, kind, text string, meta record) {
	t.Helper()
	s.fromAgent(testACPLine(t, record{"method": "session/update", "params": record{"sessionId": sid,
		"update": record{"sessionUpdate": kind, "content": record{"type": "text", "text": text}, "_meta": meta},
	}}))
}

func responseACP(t *testing.T, s *acpProxy, id int, reason string) {
	t.Helper()
	msg := record{"id": id, "error": record{"code": -32000, "message": "fixture"}}
	if reason != "" {
		msg = record{"id": id, "result": record{"stopReason": reason}}
	}
	if out, drop := s.fromAgent(testACPLine(t, msg)); out != nil || drop {
		t.Fatal("ordinary ACP response was modified")
	}
}

func TestACPCompletionWireAndEventOrder(t *testing.T) {
	f := newACPWireFixture(t, "一起改掉")
	s := f.proxy
	patched := decodeACP(connectACP(t, s, true, false))
	caps := object(object(patched["result"])["agentCapabilities"])
	lody := object(object(caps["_meta"])["lody"])
	if caps["loadSession"] != true || object(lody["promptSuggestions"])["version"] != json.Number("1") {
		t.Fatalf("initialize did not preserve capabilities and advertise suggestions: %v", patched)
	}

	cwd := f.app.home
	s.fromHost(testACPLine(t, record{"id": 2, "method": "session/new", "params": record{"cwd": cwd}}))
	s.fromAgent(testACPLine(t, record{"id": 2, "result": record{"sessionId": "session"}}))
	for index, expected := range []string{"一起改掉", "一起改掉 ", "一起改掉"} {
		id := index + 3
		sendACPPrompt(t, s, id, "session", "<t3_code_instructions>\nfixture wrapper\n</t3_code_instructions>\n<user_request>\n接着做\n</user_request>")
		updateACP(t, s, "session", "agent_message_chunk", "先跑测试。", nil)
		updateACP(t, s, "session", "tool_call", "", nil)
		updateACP(t, s, "session", "agent_message_chunk", "不要写入的子代理答复", record{"subagentId": "ignore"})
		updateACP(t, s, "session", "agent_message_chunk", "改好了，要不要继续？", nil)
		responseACP(t, s, id, "end_turn")
		awaitACP(t, "prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == index+1 })
		out := f.text(t)
		if len(out) != (index+1)*2 || out[len(out)-2] != nil || out[len(out)-1] != expected {
			t.Fatalf("unexpected wire order: %v", out)
		}
	}

	events := f.events(t)
	if len(events) != 10 || events[0]["kind"] != "adapter" || events[0]["state"] != "active" {
		t.Fatalf("missing adapter handshake or turn events: %v", events)
	}
	for i := 1; i < len(events); i += 3 {
		prompt, stop, pred := events[i], events[i+1], events[i+2]
		if prompt["kind"] != "prompt" || prompt["prompt"] != "接着做" || prompt["cwd"] != cwd ||
			object(prompt["host"])["shim"] != true || stop["kind"] != "stop" || stop["assistant"] != "改好了，要不要继续？" ||
			stop["cwd"] != cwd || number(prompt["ts"], 0) > number(stop["ts"], 0) ||
			pred["stop_id"] != stop["stop_id"] || pred["text"] != "一起改掉" || pred["delivered"] != true {
			t.Fatalf("unexpected turn sequence: %v", events[i:i+3])
		}
	}
}

func TestACPStoppedTurnsClearWithoutPrediction(t *testing.T) {
	for _, tc := range []struct{ name, reason, answer, outcome, skip string }{
		{"cancelled", "cancelled", "正在改", "cancelled", "cancelled"},
		{"rpc-error", "", "", "failed", "failed"},
		{"error-banner", "end_turn", "⚠ API Error: account disabled", "completed", "error_reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPWireFixture(t, "继续")
			s := f.proxy
			if connectACP(t, s, true, false) == nil {
				t.Fatal("handshake declined")
			}
			sendACPPrompt(t, s, 2, tc.name, "继续")
			updateACP(t, s, tc.name, "agent_message_chunk", tc.answer, nil)
			responseACP(t, s, 2, tc.reason)
			awaitACP(t, "both clear messages", func() bool { return len(f.text(t)) == 2 })
			stops := recordsOfKind(f.events(t), "stop")
			if !reflect.DeepEqual(f.text(t), []any{nil, nil}) || len(stops) != 1 ||
				stops[0]["outcome"] != tc.outcome || stops[0]["skip"] != tc.skip ||
				len(recordsOfKind(f.events(t), "prediction")) != 0 || len(f.model) != 0 {
				t.Fatalf("unexpected events or notifications: %v, %v", f.events(t), f.text(t))
			}
			if tc.reason == "" && stops[0]["reason"] != "error" {
				t.Fatalf("RPC error was not recorded: %v", stops[0])
			}
		})
	}
}

func TestACPOldResponseDoesNotCloseNewTurn(t *testing.T) {
	f := newACPWireFixture(t, "继续")
	s := f.proxy
	connectACP(t, s, true, false)
	sendACPPrompt(t, s, 20, "same", "第一问")
	sendACPPrompt(t, s, 21, "same", "第二问")
	responseACP(t, s, 20, "cancelled")
	awaitACP(t, "both queued start clears", func() bool { return len(f.text(t)) == 2 })
	s.drain()
	if stops := recordsOfKind(f.events(t), "stop"); len(stops) != 0 || !reflect.DeepEqual(f.text(t), []any{nil, nil}) {
		t.Fatalf("overtaken response affected state: %v, %v", stops, f.text(t))
	}
}

func TestACPNoCapabilityAndNativeCapability(t *testing.T) {
	// A host without suggestion support still logs an undelivered prediction for last/paste.
	t.Run("host_does_not_support_suggestions", func(t *testing.T) {
		f := newACPWireFixture(t, "提交吧")
		s := f.proxy
		if connectACP(t, s, false, false) != nil {
			t.Fatal("initialize result must pass through byte for byte")
		}
		sendACPPrompt(t, s, 2, "quiet", "跑下测试")
		updateACP(t, s, "quiet", "agent_message_chunk", "测试过了。", nil)
		responseACP(t, s, 2, "end_turn")
		awaitACP(t, "undelivered prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
		events := f.events(t)
		if len(f.text(t)) != 0 || events[0]["state"] != "host_does_not_support_suggestions" || events[3]["delivered"] != false ||
			events[3]["text"] != "提交吧" || events[3]["shadow"] != nil {
			t.Fatalf("unexpected quiet connection events: %v", events)
		}
	})
	// An agent with its own suggestions is a native signal: by default the proxy respects it.
	t.Run("agent_has_its_own", func(t *testing.T) {
		f := newACPWireFixture(t, "提交吧")
		s := f.proxy
		if connectACP(t, s, true, true) != nil {
			t.Fatal("initialize result must pass through byte for byte")
		}
		sendACPPrompt(t, s, 2, "quiet", "跑下测试")
		updateACP(t, s, "quiet", "agent_message_chunk", "测试过了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if events := f.events(t); len(events) != 0 || len(f.text(t)) != 0 || len(f.model) != 0 {
			t.Fatalf("respected native agent produced events %v", events)
		}
	})
}

func TestACPLinePumpPreservesOversizedAndPartialLines(t *testing.T) {
	largeHost := []byte(`{"method":"session/prompt","params":{"sessionId":"oversized","prompt":[{"type":"text","text":"` +
		strings.Repeat("x", acpMaxInspectBytes) + `"}]}}` + "\n")
	largeAgent := []byte(`{"method":"session/update","params":{"data":"` +
		strings.Repeat("y", acpMaxInspectBytes) + `"}}` + "\n")
	f := newACPWireFixture(t, "继续")
	trailer := []byte(" \r\nmalformed\npartial without newline")
	host := append(largeHost, trailer...)
	var forwarded bytes.Buffer
	err := pumpACPLines(bytes.NewReader(host), func(line []byte) error {
		f.proxy.fromHost(line)
		_, err := forwarded.Write(line)
		return err
	})
	if err != nil || !bytes.Equal(host, forwarded.Bytes()) {
		t.Fatalf("host bytes changed: input=%d, output=%d, err=%v", len(host), forwarded.Len(), err)
	}
	agent := append(largeAgent, trailer...)
	err = pumpACPLines(bytes.NewReader(agent), f.proxy.forwardAgent)
	f.proxy.outMu.Lock()
	equal := bytes.Equal(agent, f.wire.Bytes())
	f.proxy.outMu.Unlock()
	if err != nil || !equal {
		t.Fatalf("agent bytes changed: err=%v", err)
	}
	f.proxy.drain()
	if len(f.events(t)) != 0 {
		t.Fatal("oversized lines were parsed into ACP events")
	}
}

func TestACPFileLockDoesNotBlockWireOrDrain(t *testing.T) {
	f := newACPWireFixture(t, "继续")
	writer, err := f.app.openEvents(os.O_RDWR|os.O_CREATE, lockExclusive)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	f.proxy.fromHost([]byte("{\"method\":\"initialize\",\"id\":1,\"params\":{\"clientCapabilities\":{}}}"))
	replied := make(chan struct{})
	go func() {
		f.proxy.fromAgent([]byte("{\"id\":1,\"result\":{}}"))
		f.proxy.fromHost([]byte("{\"id\":2,\"method\":\"session/prompt\",\"params\":{\"sessionId\":\"locked\"}}"))
		f.proxy.fromAgent([]byte("{\"id\":2,\"result\":{\"stopReason\":\"cancelled\"}}"))
		close(replied)
	}()
	select {
	case <-replied:
	case <-time.After(time.Second):
		t.Fatal("an ACP stdio pump waited for the file lock")
	}
	start := time.Now()
	f.proxy.drain()
	if elapsed := time.Since(start); elapsed < 80*time.Millisecond || elapsed > 300*time.Millisecond {
		t.Fatalf("drain took %s while persistence could not complete", elapsed)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.proxy.done:
	case <-time.After(time.Second):
		t.Fatal("event worker did not exit after the fixture released the lock")
	}
}

func TestWireJSONSkipValueAndOversizedInspection(t *testing.T) {
	deep := strings.Repeat("[", 600) + `{"nested":true}` + strings.Repeat("]", 600)
	acpLine := []byte(`{"id":42,"deep":` + deep + `,"method":"session/prompt","params":{"sessionId":"s-deep","blob":` + deep + `}}`)
	meta := inspectOversizedJSON(acpLine)
	if !meta.valid || !meta.hasID || meta.idKey != "42" || meta.method != "session/prompt" || meta.paramSessionID != "s-deep" {
		t.Fatalf("inspectOversizedJSON(acp deep) = %+v", meta)
	}

	initLine := []byte(`{"id":"init-1","result":{"noise":` + deep + `,"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":{"version":1}}}}}}`)
	initMeta := inspectOversizedJSON(initLine)
	if !initMeta.valid || !initMeta.hasResultObj || !initMeta.initHasNative || initMeta.idKey != `"init-1"` {
		t.Fatalf("inspectOversizedJSON(init deep) = %+v", initMeta)
	}

	claudeLine := []byte(`{"type":"result","session_id":"cs1","uuid":"u9","user_message_uuids":["u1","u2"],"payload":` + deep + `}`)
	cMeta := inspectOversizedJSON(claudeLine)
	if !cMeta.valid || cMeta.msgType != "result" || cMeta.sessionID != "cs1" || cMeta.uuid != "u9" ||
		!reflect.DeepEqual(cMeta.userMessageUUIDs, []string{"u1", "u2"}) {
		t.Fatalf("inspectOversizedJSON(claude deep) = %+v", cMeta)
	}
}
