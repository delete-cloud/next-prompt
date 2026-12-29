package shim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func testACPLine(t *testing.T, value store.Record) []byte {
	t.Helper()
	data, err := encodeACP(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type acpWireFixture struct {
	app   store.App
	proxy *acpProxy
	wire  *bytes.Buffer
	model <-chan string
}

func newACPWireFixture(t *testing.T, suggestion string) acpWireFixture {
	t.Helper()
	testutil.ClearModelEnv(t)
	a := testutil.ScratchApp(t)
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
	proxy := newACPProxyWithHost(a, "devin", &output, store.Record{"host": "lody"})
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
		if line["method"] != ACPSuggestionMethod {
			t.Fatalf("unexpected wire message: %s", data)
		}
		params := store.Object(line["params"])
		result := store.Object(params["result"])
		if result["type"] != "completed" || result["text"] == nil && params["suggestionId"] != nil ||
			result["text"] != nil && store.Str(params["suggestionId"]) == "" {
			t.Fatalf("invalid suggestion payload: %s", data)
		}
		messages = append(messages, result["text"])
	}
	return messages
}

func (f acpWireFixture) events(t *testing.T) []store.Record {
	t.Helper()
	events, err := f.app.Events(0)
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

func recordsOfKind(events []store.Record, kind string) []store.Record {
	var matches []store.Record
	for _, e := range events {
		if e["kind"] == kind {
			matches = append(matches, e)
		}
	}
	return matches
}

func connectACP(t *testing.T, s *acpProxy, supports, native bool) []byte {
	t.Helper()
	caps, result := store.Record{}, store.Record{"agentCapabilities": store.Record{"loadSession": true}}
	if supports {
		caps = store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}
	}
	if native {
		result = store.Record{"agentCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{
			"promptSuggestions": store.Record{"version": 1, "fixture": "native"},
		}}}}
	}
	s.fromHost(testACPLine(t, store.Record{"id": 1, "method": "initialize", "params": store.Record{"clientCapabilities": caps}}))
	out, _ := s.fromAgent(testACPLine(t, store.Record{"id": 1, "result": result}))
	return out
}

func sendACPPrompt(t *testing.T, s *acpProxy, id int, sid, prompt string) {
	t.Helper()
	s.fromHost(testACPLine(t, store.Record{"id": id, "method": "session/prompt", "params": store.Record{
		"sessionId": sid, "prompt": []store.Record{{"type": "text", "text": prompt}, {"type": "image"}},
	}}))
}

func updateACP(t *testing.T, s *acpProxy, sid, kind, text string, meta store.Record) {
	t.Helper()
	s.fromAgent(testACPLine(t, store.Record{"method": "session/update", "params": store.Record{"sessionId": sid,
		"update": store.Record{"sessionUpdate": kind, "content": store.Record{"type": "text", "text": text}, "_meta": meta},
	}}))
}

func responseACP(t *testing.T, s *acpProxy, id int, reason string) {
	t.Helper()
	msg := store.Record{"id": id, "error": store.Record{"code": -32000, "message": "fixture"}}
	if reason != "" {
		msg = store.Record{"id": id, "result": store.Record{"stopReason": reason}}
	}
	if out, drop := s.fromAgent(testACPLine(t, msg)); out != nil || drop {
		t.Fatal("ordinary ACP response was modified")
	}
}

func TestACPCompletionWireAndEventOrder(t *testing.T) {
	f := newACPWireFixture(t, "一起改掉")
	s := f.proxy
	patched := decodeACP(connectACP(t, s, true, false))
	caps := store.Object(store.Object(patched["result"])["agentCapabilities"])
	lody := store.Object(store.Object(caps["_meta"])["lody"])
	if caps["loadSession"] != true || store.Object(lody["promptSuggestions"])["version"] != json.Number("1") {
		t.Fatalf("initialize did not preserve capabilities and advertise suggestions: %v", patched)
	}

	cwd := f.app.Home
	s.fromHost(testACPLine(t, store.Record{"id": 2, "method": "session/new", "params": store.Record{"cwd": cwd}}))
	s.fromAgent(testACPLine(t, store.Record{"id": 2, "result": store.Record{"sessionId": "session"}}))
	for index, expected := range []string{"一起改掉", "一起改掉 ", "一起改掉"} {
		id := index + 3
		sendACPPrompt(t, s, id, "session", "<t3_code_instructions>\nfixture wrapper\n</t3_code_instructions>\n<user_request>\n接着做\n</user_request>")
		updateACP(t, s, "session", "agent_message_chunk", "先跑测试。", nil)
		updateACP(t, s, "session", "tool_call", "", nil)
		updateACP(t, s, "session", "agent_message_chunk", "不要写入的子代理答复", store.Record{"subagentId": "ignore"})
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
			store.Object(prompt["host"])["shim"] != true || stop["kind"] != "stop" || stop["assistant"] != "改好了，要不要继续？" ||
			stop["cwd"] != cwd || store.Number(prompt["ts"], 0) > store.Number(stop["ts"], 0) ||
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
	writer, err := f.app.OpenEvents(os.O_RDWR|os.O_CREATE, platform.LockExclusive)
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

func TestACPProxyDoesNotInjectAfterUnterminatedLine(t *testing.T) {
	f := newACPWireFixture(t, "继续")
	s := f.proxy
	connectACP(t, s, true, false)
	if err := s.forwardAgent([]byte("partial-without-newline")); err != nil {
		t.Fatal(err)
	}
	shown, err := s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "继续", "id": "id1"})
	if err != nil || shown {
		t.Fatalf("expected deliver to be suppressed mid-line, got shown=%v err=%v", shown, err)
	}
	if err := s.forwardAgent([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	shown, err = s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "继续", "id": "id2"})
	if err != nil || !shown {
		t.Fatalf("expected deliver to succeed after newline boundary, got shown=%v err=%v", shown, err)
	}
}

type gatedWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	marker  string
	entered chan struct{}
	release chan struct{}
	fail    bool
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	if w.marker != "" && bytes.Contains(p, []byte(w.marker)) {
		close(w.entered)
		<-w.release
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fail {
		return 0, io.ErrClosedPipe
	}
	return w.buf.Write(p)
}

func (w *gatedWriter) contains(s string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Contains(w.buf.String(), s)
}

func newGatedACPProxy(t *testing.T, w *gatedWriter) *acpProxy {
	t.Helper()
	newACPWireFixture(t, "继续") // model stub and environment
	s := newACPProxyWithHost(testutil.ScratchApp(t), "devin", w, store.Record{"host": "lody"})
	t.Cleanup(s.drain)
	connectACP(t, s, true, false)
	return s
}

// The real generation check on the ACP wire, not a stubbed deliver: a prompt the proxy has
// read makes an older turn's suggestion stale, and nothing reaches the host.
func TestACPDeliverRejectsSupersededGeneration(t *testing.T) {
	w := &gatedWriter{}
	s := newGatedACPProxy(t, w)
	sendACPPrompt(t, s, 2, "s1", "first")
	sendACPPrompt(t, s, 3, "s1", "second")
	shown, err := s.deliver("s1", 1, store.Record{"type": "suggestion", "text": "旧建议", "id": "old"})
	if !errors.Is(err, engine.ErrStaleDelivery) || shown {
		t.Fatalf("expected errStaleDelivery for superseded generation, got shown=%v err=%v", shown, err)
	}
	if w.contains("旧建议") {
		t.Fatal("stale suggestion reached the host")
	}
	shown, err = s.deliver("s1", 2, store.Record{"type": "suggestion", "text": "新建议", "id": "new"})
	if err != nil || !shown || !w.contains("新建议") {
		t.Fatalf("current generation should deliver, got shown=%v err=%v", shown, err)
	}
}

// A session/prompt read while a suggestion is being written waits for the write, so the check
// and the write cannot be split by a generation bump the proxy has observed.
func TestACPDeliverSerializesWithHostPrompt(t *testing.T) {
	w := &gatedWriter{marker: "在写", entered: make(chan struct{}), release: make(chan struct{})}
	s := newGatedACPProxy(t, w)
	sendACPPrompt(t, s, 2, "s1", "first")
	type result struct {
		shown bool
		err   error
	}
	delivered := make(chan result, 1)
	go func() {
		shown, err := s.deliver("s1", 1, store.Record{"type": "suggestion", "text": "在写", "id": "w1"})
		delivered <- result{shown, err}
	}()
	<-w.entered
	prompted := make(chan struct{})
	second := testACPLine(t, store.Record{"id": 3, "method": "session/prompt", "params": store.Record{
		"sessionId": "s1", "prompt": []store.Record{{"type": "text", "text": "second"}},
	}})
	go func() {
		s.fromHost(second)
		close(prompted)
	}()
	select {
	case <-prompted:
		t.Fatal("session/prompt advanced the generation while the suggestion write was in progress")
	case <-time.After(100 * time.Millisecond):
	}
	close(w.release)
	if r := <-delivered; r.err != nil || !r.shown {
		t.Fatalf("in-flight suggestion: shown=%v err=%v", r.shown, r.err)
	}
	<-prompted
	s.mu.Lock()
	generation := s.session("s1").generation
	s.mu.Unlock()
	if generation != 2 {
		t.Fatalf("generation = %d, want 2", generation)
	}
}

// A failed host write closes ACP output for later deliveries; nothing else does.
func TestACPHostWriteFailureClosesOutput(t *testing.T) {
	w := &gatedWriter{}
	s := newGatedACPProxy(t, w)
	if shown, err := s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "可达", "id": "a"}); err != nil || !shown {
		t.Fatalf("delivery before failure: shown=%v err=%v", shown, err)
	}
	w.mu.Lock()
	w.fail = true
	w.mu.Unlock()
	if err := s.forwardAgent([]byte("{\"jsonrpc\":\"2.0\"}\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("forwardAgent err = %v, want EPIPE", err)
	}
	w.mu.Lock()
	w.fail = false
	w.mu.Unlock()
	if shown, err := s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "不可达", "id": "b"}); err != nil || shown {
		t.Fatalf("delivery after host write failure: shown=%v err=%v", shown, err)
	}
	if w.contains("不可达") {
		t.Fatal("suggestion written after the host pipe failed")
	}
}

// A host that keeps stdout open but stops reading blocks a suggestion write; drain still returns.
func TestACPDrainBoundedWhileHostWriteBlocked(t *testing.T) {
	w := &gatedWriter{marker: "卡住", entered: make(chan struct{}), release: make(chan struct{})}
	s := newGatedACPProxy(t, w)
	t.Cleanup(func() { close(w.release) })
	go func() { _, _ = s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "卡住", "id": "x"}) }()
	<-w.entered
	start := time.Now()
	s.drain()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("drain blocked for %s behind a stalled host write", elapsed)
	}
}

// The first host write error is what later writes report, so the exit status stays EPIPE.
func TestACPKeepsFirstHostWriteError(t *testing.T) {
	w := &gatedWriter{fail: true}
	s := newGatedACPProxy(t, w)
	if _, err := s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "x", "id": "x"}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("deliver err = %v", err)
	}
	if err := s.forwardAgent([]byte("{}\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("forwardAgent after a failed deliver = %v, want EPIPE", err)
	}
}

func TestAudit09_ACPAgentNativeRespectedWhenClientLacksCapability(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	s := f.proxy
	// Client does NOT advertise Lody suggestion capability, while agent DOES advertise its own.
	if connectACP(t, s, false, true) != nil {
		t.Fatal("initialize result must pass through unchanged")
	}
	sendACPPrompt(t, s, 2, "quiet-native", "跑测试")
	updateACP(t, s, "quiet-native", "agent_message_chunk", "测试全过。", nil)
	responseACP(t, s, 2, "end_turn")
	s.drain()
	if len(f.model) != 0 {
		t.Fatalf("expected 0 model calls for native agent with non-supporting client, got %d", len(f.model))
	}
	if events := f.events(t); len(events) != 0 {
		t.Fatalf("expected 0 events for respected native agent, got %+v", events)
	}
}

func TestAudit11_OversizedTurnInvalidatesPriorPrediction(t *testing.T) {
	t.Run("acp", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		model := testutil.NewPolicyModel(t, "上一轮建议", true)
		var wire bytes.Buffer
		s := newACPProxyWithHost(a, "devin", &wire, store.Record{"host": "lody"})
		t.Cleanup(s.drain)

		if connectACP(t, s, true, false) == nil {
			t.Fatal("handshake failed")
		}
		sendACPPrompt(t, s, 2, "big-sess", "第一轮")
		updateACP(t, s, "big-sess", "agent_message_chunk", "第一轮好了。", nil)
		responseACP(t, s, 2, "end_turn")
		model.WaitEntered(t)

		// Turn 2 arrives with an oversized >2MB payload (e.g. embedded base64 image).
		oversized := []byte(`{"id":3,"method":"session/prompt","params":{"prompt":[{"type":"image","data":"` +
			strings.Repeat("A", acpMaxInspectBytes) + `"}],"sessionId":"big-sess"}}` + "\n")
		s.fromHost(oversized)

		close(model.Release)
		awaitACP(t, "stale prediction logged", func() bool {
			events, _ := a.Events(0)
			return len(recordsOfKind(events, "prediction")) == 1
		})

		s.outMu.Lock()
		rawOut := wire.String()
		s.outMu.Unlock()
		if strings.Contains(rawOut, "上一轮建议") {
			t.Fatalf("stale suggestion from turn 1 leaked after oversized turn 2: %s", rawOut)
		}
		events, _ := a.Events(0)
		preds := recordsOfKind(events, "prediction")
		if len(preds) != 1 || store.Str(preds[0]["filter"]) != "stale" {
			t.Fatalf("expected prediction marked stale, got %+v", preds)
		}
	})

	t.Run("claude_shim", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "上一轮建议", true)
		f.turn(t, "u1")
		model.WaitEntered(t)

		oversized := []byte(`{"type":"user","session_id":"S","uuid":"u2","message":{"content":[{"type":"image","data":"` +
			strings.Repeat("B", acpMaxInspectBytes) + `"}]}}` + "\n")
		f.shim.readInput(oversized)

		close(model.Release)
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 0 {
			t.Fatalf("stale suggestion leaked onto oversized turn 2: %v", got)
		}
		events, _ := f.app.Events(0)
		preds := recordsOfKind(events, "prediction")
		if len(preds) != 1 || store.Str(preds[0]["filter"]) != "stale" {
			t.Fatalf("expected prediction marked stale, got %+v", preds)
		}
	})
}

func TestAudit12_AsyncBrokenPipeTerminatesSilentChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGPIPE/EPIPE pipe lifecycle test")
	}
	a := testutil.ScratchApp(t)
	model := testutil.NewPolicyModel(t, "提交吧", true)

	// Child answers initialize and one prompt, then ignores stdin EOF and sleeps silently.
	script := filepath.Join(t.TempDir(), "silent-agent.sh")
	body := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{}}}\n'
read -r line2
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"改完了。"}}}}\n'
printf '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}\n'
exec </dev/null
sleep 30
`
	testutil.PutInstallFixture(t, script, body, 0755)

	hostInR, hostInW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	hostOutR, hostOutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hostInR.Close()
	defer hostOutW.Close()

	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = hostInR, hostOutW
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()

	done := make(chan int, 1)
	go func() {
		done <- proxyACP(a, "devin", []string{"/bin/sh", script}, store.Record{"host": "lody"})
	}()

	// Send initialize and turn 1.
	_, _ = hostInW.Write(testACPLine(t, store.Record{"id": 1, "method": "initialize", "params": store.Record{
		"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}},
	}}))
	_, _ = hostInW.Write(testACPLine(t, store.Record{"id": 2, "method": "session/prompt", "params": store.Record{
		"sessionId": "s1", "prompt": []store.Record{{"type": "text", "text": "修一下"}},
	}}))

	// Wait until the prediction model is entered (meaning turn 1 response already flowed to hostOutR).
	model.WaitEntered(t)
	// Host disconnects both stdin and stdout while child sits silently ignoring stdin EOF.
	_ = hostInW.Close()
	_ = hostOutR.Close()
	close(model.Release)

	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("expected non-zero broken-pipe exit code, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy hung after async suggestion delivery hit broken pipe on silent child")
	}

	// Verify claudeShim's async deliver broken-pipe path also wakes and terminates a silent child.
	t.Run("claude_shim", func(t *testing.T) {
		a2 := testutil.ScratchApp(t)
		model2 := testutil.NewPolicyModel(t, "推吧", true)
		cScript := filepath.Join(t.TempDir(), "silent-claude.sh")
		cBody := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"type":"assistant","session_id":"S","message":{"content":[{"type":"text","text":"改好了。"}]}}\n'
printf '{"type":"result","subtype":"success","session_id":"S","result":"改好了。","user_message_uuids":["u1"]}\n'
exec </dev/null
sleep 30
`
		testutil.PutInstallFixture(t, cScript, cBody, 0755)
		inR, inW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer inR.Close()
		defer outW.Close()

		savedIn := os.Stdin
		os.Stdin = inR
		defer func() { os.Stdin = savedIn }()

		shim := newClaudeShim(a2, "S", outW, store.Record{"host": "lody"})
		asyncErr := make(chan error, 1)
		shim.onOutputErr = func(err error) {
			select {
			case asyncErr <- err:
			default:
			}
		}
		done2 := make(chan int, 1)
		go func() {
			done2 <- runStdioProxyWithAbort("claude-np", []string{"/bin/sh", cScript}, shim.readInput, shim.writeOutput, shim.closeOutput, shim.drain, asyncErr)
		}()
		_, _ = inW.Write(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": "u1", "message": store.Record{"content": "跑测试"}}))
		model2.WaitEntered(t)
		_ = inW.Close()
		_ = outR.Close()
		close(model2.Release)
		select {
		case code := <-done2:
			if code == 0 {
				t.Fatalf("expected non-zero broken-pipe exit code for claude shim, got %d", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("claude shim hung after async suggestion delivery hit broken pipe on silent child")
		}
	})
}

func TestAuditR2_OversizedHostResponseDoesNotDropTurn(t *testing.T) {
	f := newACPWireFixture(t, "继续提交")
	s := f.proxy
	if connectACP(t, s, true, false) == nil {
		t.Fatal("handshake failed")
	}
	sendACPPrompt(t, s, 2, "fs-sess", "读一下那个大文件")
	// Mid-turn, host sends a >2MB JSON-RPC response (e.g. fs/read_text_file result) with no "method".
	bigResponse := []byte(`{"jsonrpc":"2.0","id":99,"result":{"content":"` +
		strings.Repeat("Z", acpMaxInspectBytes) + `"}}` + "\n")
	s.fromHost(bigResponse)

	updateACP(t, s, "fs-sess", "agent_message_chunk", "大文件读完了。", nil)
	responseACP(t, s, 2, "end_turn")
	awaitACP(t, "prediction after oversized host response", func() bool {
		return len(recordsOfKind(f.events(t), "prediction")) == 1
	})
	if out := f.text(t); len(out) < 2 || out[len(out)-1] != "继续提交" {
		t.Fatalf("oversized host response dropped active turn suggestion: %v", out)
	}
}

func TestAuditR2_AsyncBrokenPipeAfterCleanStdoutEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGPIPE/EPIPE pipe lifecycle test")
	}
	a := testutil.ScratchApp(t)
	model := testutil.NewPolicyModel(t, "提交吧", true)

	// Child answers initialize and turn 1, then closes stdout cleanly (triggering pumpDone=nil)
	// while remaining alive and ignoring stdin EOF.
	script := filepath.Join(t.TempDir(), "eof-then-sleep.sh")
	body := `#!/bin/sh
trap '' PIPE
read -r line1
printf '{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{}}}\n'
read -r line2
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"改完了。"}}}}\n'
printf '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}\n'
exec </dev/null >/dev/null
sleep 30
`
	testutil.PutInstallFixture(t, script, body, 0755)

	hostInR, hostInW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	hostOutR, hostOutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hostInR.Close()
	defer hostOutW.Close()

	origStdin, origStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = hostInR, hostOutW
	defer func() { os.Stdin, os.Stdout = origStdin, origStdout }()

	done := make(chan int, 1)
	go func() {
		done <- proxyACP(a, "devin", []string{"/bin/sh", script}, store.Record{"host": "lody"})
	}()

	_, _ = hostInW.Write(testACPLine(t, store.Record{"id": 1, "method": "initialize", "params": store.Record{
		"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}},
	}}))
	_, _ = hostInW.Write(testACPLine(t, store.Record{"id": 2, "method": "session/prompt", "params": store.Record{
		"sessionId": "s1", "prompt": []store.Record{{"type": "text", "text": "修一下"}},
	}}))

	model.WaitEntered(t)
	// Give child a brief moment to execute `exec >/dev/null` so pumpDone sees clean EOF before async delivery fails.
	time.Sleep(50 * time.Millisecond)
	_ = hostInW.Close()
	_ = hostOutR.Close()
	close(model.Release)

	select {
	case code := <-done:
		if code == 0 {
			t.Fatalf("expected non-zero broken-pipe exit code after post-EOF async EPIPE, got %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy hung in cmd.Wait() after post-EOF async suggestion delivery hit broken pipe")
	}
}

func TestAuditR4_OversizedJSONInternalSyntaxValidation(t *testing.T) {
	t.Run("invalid_number_in_oversized_user_does_not_push_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "继续", false)

		badNum := []byte(`{"type":"user","n":1e+,"session_id":"S","uuid":"u-bad-num","message":{"content":"` +
			strings.Repeat("N", acpMaxInspectBytes) + `"}}` + "\n")
		if meta := inspectOversizedJSON(badNum); meta.valid {
			t.Fatalf("inspectOversizedJSON accepted invalid JSON number 1e+: %+v", meta)
		}
		f.shim.readInput(badNum)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "message": store.Record{"content": "跑测试"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "通过了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "继续" {
			t.Fatalf("oversized user with invalid number 1e+ corrupted pending queue: %v", got)
		}
	})

	t.Run("invalid_escape_in_oversized_user_does_not_push_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "推吧", false)

		badEsc := []byte(`{"type":"user","session_id":"S","uuid":"u-bad-esc","message":{"content":"\q` +
			strings.Repeat("E", acpMaxInspectBytes) + `"}}` + "\n")
		if meta := inspectOversizedJSON(badEsc); meta.valid {
			t.Fatalf("inspectOversizedJSON accepted invalid JSON escape \\q: %+v", meta)
		}
		f.shim.readInput(badEsc)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "message": store.Record{"content": "提交"},
		}))
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S", "result": "好了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "推吧" {
			t.Fatalf("oversized user with invalid escape corrupted pending queue: %v", got)
		}
	})

	t.Run("invalid_number_in_oversized_result_does_not_pop_pending", func(t *testing.T) {
		f := newClaudeFixture(t)
		testutil.NewPolicyModel(t, "下一步", false)

		f.shim.readInput(claudeLine(t, store.Record{
			"type": "user", "session_id": "S", "uuid": "u-live", "message": store.Record{"content": "查日志"},
		}))
		badRes := []byte(`{"type":"result","n":1e+,"session_id":"S","user_message_uuids":["u-live"],"result":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}` + "\n")
		if err := f.shim.writeOutput(badRes); err != nil {
			t.Fatal(err)
		}
		if err := f.shim.writeOutput(claudeLine(t, store.Record{
			"type": "result", "subtype": "success", "session_id": "S", "user_message_uuids": []string{"u-live"}, "result": "查完了。",
		})); err != nil {
			t.Fatal(err)
		}
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "下一步" {
			t.Fatalf("oversized result with invalid number popped pending turn: %v", got)
		}
	})
}

func TestV018RuntimeACPFromAgentOversizedGuard(t *testing.T) {
	t.Run("oversized_prompt_response_deletes_pending_and_resets_text", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 42, "s-num", "分析大日志")
		updateACP(t, s, "s-num", "agent_message_chunk", "旧的流式文本", nil)

		bigResp := []byte(`{"jsonrpc":"2.0","id":42,"result":{"stopReason":"end_turn","blob":"` +
			strings.Repeat("A", acpMaxInspectBytes) + `"}}` + "\n")
		if rewritten, drop := s.fromAgent(bigResp); rewritten != nil || drop {
			t.Fatalf("oversized response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		_, stillPending := s.pending["42"]
		pendingLen := len(s.pending)
		sess := s.sessions["s-num"]
		textLen, prev := sess.text.Len(), sess.previous
		s.mu.Unlock()

		if stillPending || pendingLen != 0 {
			t.Fatalf("oversized numeric-id response leaked s.pending entry: stillPending=%v len=%d", stillPending, pendingLen)
		}
		if textLen != 0 || prev != "" {
			t.Fatalf("oversized response did not clear stale session text: textLen=%d prev=%q", textLen, prev)
		}
	})

	t.Run("oversized_string_id_error_response_deletes_pending", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		s.fromHost(testACPLine(t, store.Record{"id": "req<1>", "method": "session/prompt", "params": store.Record{
			"sessionId": "s-str", "prompt": []store.Record{{"type": "text", "text": "查报错"}},
		}}))
		bigErr := []byte(`{"jsonrpc":"2.0","error":{"code":-32000,"message":"` +
			strings.Repeat("E", acpMaxInspectBytes) + `"},"id":"req<1>"}` + "\n")
		if rewritten, drop := s.fromAgent(bigErr); rewritten != nil || drop {
			t.Fatalf("oversized error response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		pendingLen := len(s.pending)
		s.mu.Unlock()
		if pendingLen != 0 {
			t.Fatalf("oversized string-id error response leaked s.pending: len=%d", pendingLen)
		}
	})

	t.Run("oversized_overtaken_response_preserves_newer_turn_text", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 10, "s-gen", "第一轮")
		sendACPPrompt(t, s, 11, "s-gen", "第二轮")
		updateACP(t, s, "s-gen", "agent_message_chunk", "第二轮正在输出", nil)

		bigOld := []byte(`{"jsonrpc":"2.0","id":10,"result":{"stopReason":"cancelled","blob":"` +
			strings.Repeat("O", acpMaxInspectBytes) + `"}}` + "\n")
		s.fromAgent(bigOld)

		s.mu.Lock()
		_, hasOld := s.pending["10"]
		_, hasNew := s.pending["11"]
		curText := s.sessions["s-gen"].text.String()
		s.mu.Unlock()

		if hasOld || !hasNew {
			t.Fatalf("pending state wrong after overtaken oversized response: hasOld=%v hasNew=%v", hasOld, hasNew)
		}
		if curText != "第二轮正在输出" {
			t.Fatalf("overtaken oversized response clobbered active turn text: got %q", curText)
		}
	})

	t.Run("oversized_session_update_flushes_stale_text_and_keeps_turn_alive", func(t *testing.T) {
		f := newACPWireFixture(t, "提交吧")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 20, "s-upd", "看下 diff")
		updateACP(t, s, "s-upd", "agent_message_chunk", "旧的中间文本", nil)
		updateACP(t, s, "s-upd", "tool_call", "", nil)
		updateACP(t, s, "s-upd", "agent_message_chunk", "更多旧文本", nil)

		bigUpdate := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` +
			strings.Repeat("U", acpMaxInspectBytes) + `"}},"sessionId":"s-upd"}}` + "\n")
		if rewritten, drop := s.fromAgent(bigUpdate); rewritten != nil || drop {
			t.Fatalf("oversized session/update altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		sess := s.sessions["s-upd"]
		afterText, afterPrev := sess.text.String(), sess.previous
		s.mu.Unlock()
		if afterText != "" || afterPrev != "" {
			t.Fatalf("oversized session/update left stale text=%q previous=%q", afterText, afterPrev)
		}

		// Subsequent normal chunk + normal end_turn must still finish cleanly with only fresh text.
		updateACP(t, s, "s-upd", "agent_message_chunk", "改完了，要提交吗？", nil)
		responseACP(t, s, 20, "end_turn")
		awaitACP(t, "prediction after oversized session/update", func() bool {
			return len(recordsOfKind(f.events(t), "prediction")) == 1
		})
		stops := recordsOfKind(f.events(t), "stop")
		if len(stops) != 1 || store.Str(stops[0]["assistant"]) != "改完了，要提交吗？" {
			t.Fatalf("unexpected stop after oversized session/update: %+v", stops)
		}
	})

	t.Run("malformed_oversized_agent_frame_does_not_mutate_state", func(t *testing.T) {
		f := newACPWireFixture(t, "继续")
		s := f.proxy
		connectACP(t, s, true, false)

		sendACPPrompt(t, s, 30, "s-bad", "查状态")
		updateACP(t, s, "s-bad", "agent_message_chunk", "保留这段文本", nil)

		badBig := []byte(`{"jsonrpc":"2.0","id":30,"result":{"blob":"` +
			strings.Repeat("X", acpMaxInspectBytes) + `"}}TRAILING_GARBAGE` + "\n")
		s.fromAgent(badBig)

		s.mu.Lock()
		_, has30 := s.pending["30"]
		curText := s.sessions["s-bad"].text.String()
		s.mu.Unlock()
		if !has30 || curText != "保留这段文本" {
			t.Fatalf("malformed oversized agent frame mutated state: has30=%v text=%q", has30, curText)
		}
	})
}

func TestV019ACPOversizedLongIDAndInitializeNativeRespect(t *testing.T) {
	t.Run("255_char_and_5000_char_and_40kb_escaped_ids_correlate_across_oversized_frames", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			id      string
			rawJSON string
		}{
			{"255_char", strings.Repeat("x", 255), `"` + strings.Repeat("x", 255) + `"`},
			{"5000_char", strings.Repeat("z", 5000), `"` + strings.Repeat("z", 5000) + `"`},
			{"40kb_unicode_escaped_with_surrogate", strings.Repeat("A", 6500) + "😀\n\"", `"` + strings.Repeat(`\u0041`, 6500) + `\ud83d\ude00\n\"` + `"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wantKey := acpID(store.Record{"id": tc.id})
				gotKey := acpIDKey([]byte(tc.rawJSON))
				if wantKey == "" || wantKey != gotKey {
					t.Fatalf("ID key mismatch for %s: acpID=%q acpIDKey=%q", tc.name, wantKey, gotKey)
				}

				f := newACPWireFixture(t, "继续")
				s := f.proxy
				connectACP(t, s, true, false)

				s.fromHost(testACPLine(t, store.Record{"id": tc.id, "method": "session/prompt", "params": store.Record{
					"sessionId": "s-id", "prompt": []store.Record{{"type": "text", "text": "查大响应"}},
				}}))
				updateACP(t, s, "s-id", "agent_message_chunk", "旧流式内容", nil)

				bigResp := []byte(`{"jsonrpc":"2.0","id":` + tc.rawJSON + `,"result":{"stopReason":"end_turn","blob":"` +
					strings.Repeat("B", acpMaxInspectBytes) + `"}}` + "\n")
				if rewritten, drop := s.fromAgent(bigResp); rewritten != nil || drop {
					t.Fatalf("oversized response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
				}

				s.mu.Lock()
				pendingLen := len(s.pending)
				textLen := s.sessions["s-id"].text.Len()
				s.mu.Unlock()
				if pendingLen != 0 || textLen != 0 {
					t.Fatalf("oversized response leaked state: pendingLen=%d textLen=%d", pendingLen, textLen)
				}
			})
		}
	})

	t.Run("overlong_5000_char_initialize_id_still_respects_native_suggestions", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		hugeInitID := strings.Repeat("i", 5000)
		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": hugeInitID, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		// Normal-sized initialize response declaring native promptSuggestions.
		s.fromAgent(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": hugeInitID,
			"result": store.Record{"agentCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))

		s.mu.Lock()
		hasNative, initID := s.agentHasNative, s.initID
		s.mu.Unlock()
		if !hasNative || initID != "" {
			t.Fatalf("overlong initialize ID failed to track native capability: hasNative=%v initID=%q", hasNative, initID)
		}
		sendACPPrompt(t, s, 2, "s-huge-init", "干活")
		updateACP(t, s, "s-huge-init", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 logged events under native respect with 5000-char init ID, got %d: %+v", len(got), got)
		}
	})

	t.Run("untrackable_initialize_id_fails_closed_to_native_respect", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy
		// Non-scalar JSON-RPC ID cannot be tracked; proxy must fail closed instead of overriding.
		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": store.Record{"weird": 1}, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		sendACPPrompt(t, s, 2, "s-untrack", "干活")
		updateACP(t, s, "s-untrack", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("untrackable initialize ID did not fail closed to respect: got %d events: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_request_tracks_id_and_fails_closed_for_native", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		// Oversized (>2 MB) initialize REQUEST from host.
		bigReq := []byte(`{"jsonrpc":"2.0","id":77,"method":"initialize","params":{"clientCapabilities":{"_meta":{"lody":{"promptSuggestions":{"version":1}}}},"blob":"` +
			strings.Repeat("R", acpMaxInspectBytes) + `"}}` + "\n")
		s.fromHost(bigReq)

		s.mu.Lock()
		inFlightInitID, inFlightPending := s.initID, s.initPending
		s.mu.Unlock()
		if inFlightInitID != "77" || !inFlightPending || !s.nativeState() {
			t.Fatalf("oversized initialize request did not record initID or fail closed: initID=%q initPending=%v native=%v",
				inFlightInitID, inFlightPending, s.nativeState())
		}

		// Agent replies with native promptSuggestions enabled.
		s.fromAgent(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": 77,
			"result": store.Record{"agentCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		s.mu.Lock()
		afterInitID, afterNative := s.initID, s.agentHasNative
		s.mu.Unlock()
		if afterInitID != "" || !afterNative {
			t.Fatalf("response to oversized initialize request not correlated: initID=%q hasNative=%v", afterInitID, afterNative)
		}

		sendACPPrompt(t, s, 78, "s-big-init-req", "干活")
		updateACP(t, s, "s-big-init-req", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 78, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 events under native respect after oversized initialize request, got %d: %+v", len(got), got)
		}

		// Oversized initialize request with untrackable (non-scalar) ID also fails closed.
		f2 := newACPWireFixture(t, "应该被跳过")
		s2 := f2.proxy
		bigUntrackReq := []byte(`{"jsonrpc":"2.0","id":{"bad":1},"method":"initialize","params":{"blob":"` +
			strings.Repeat("Q", acpMaxInspectBytes) + `"}}` + "\n")
		s2.fromHost(bigUntrackReq)
		sendACPPrompt(t, s2, 79, "s-big-untrack", "干活")
		updateACP(t, s2, "s-big-untrack", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s2, 79, "end_turn")
		s2.drain()
		if got := f2.events(t); len(got) != 0 {
			t.Fatalf("untrackable oversized initialize request did not fail closed: got %d events: %+v", len(got), got)
		}

		// Deeply nested (>512 levels) valid JSON inside an oversized initialize request AND
		// oversized initialize response must both inspect cleanly and preserve native respect.
		deepOpen := strings.Repeat("[", 600)
		deepClose := strings.Repeat("]", 600)
		f3 := newACPWireFixture(t, "应该被跳过")
		s3 := f3.proxy
		bigDeepReq := []byte(`{"jsonrpc":"2.0","id":80,"method":"initialize","params":{"deep":` + deepOpen + `0` + deepClose + `,"blob":"` +
			strings.Repeat("N", acpMaxInspectBytes) + `"}}` + "\n")
		s3.fromHost(bigDeepReq)
		bigDeepResp := []byte(`{"jsonrpc":"2.0","id":80,"result":{"deep":` + deepOpen + `0` + deepClose + `,"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":{"version":1}}}},"blob":"` +
			strings.Repeat("M", acpMaxInspectBytes) + `"}}` + "\n")
		s3.fromAgent(bigDeepResp)

		s3.mu.Lock()
		deepNative, deepPending, deepInitID := s3.agentHasNative, s3.initPending, s3.initID
		s3.mu.Unlock()
		if !deepNative || deepPending || deepInitID != "" {
			t.Fatalf("deeply nested (>512 levels) oversized initialize failed: hasNative=%v pending=%v initID=%q",
				deepNative, deepPending, deepInitID)
		}
		sendACPPrompt(t, s3, 81, "s-deep", "干活")
		updateACP(t, s3, "s-deep", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s3, 81, "end_turn")
		s3.drain()
		if got := f3.events(t); len(got) != 0 {
			t.Fatalf("deeply nested oversized initialize did not preserve native respect: got %d events: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_with_fully_unicode_escaped_routing_keys_respects_native", func(t *testing.T) {
		f := newACPWireFixture(t, "应该被跳过")
		s := f.proxy

		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		esc := func(str string) string {
			var b strings.Builder
			for _, r := range str {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
			return b.String()
		}
		// Fully \uXXXX-escaped "agentCapabilities" and "promptSuggestions" exceed 64 raw bytes (104 bytes each).
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"` + esc("result") + `":{"` + esc("agentCapabilities") + `":{"` + esc("_meta") + `":{"` + esc("lody") + `":{"` + esc("promptSuggestions") + `":{"version":1}}},"hugeBlob":"` +
			strings.Repeat("D", acpMaxInspectBytes) + `"}}}` + "\n")
		if rewritten, drop := s.fromAgent(bigInit); rewritten != nil || drop {
			t.Fatalf("oversized initialize response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		s.mu.Lock()
		hasNative, initID := s.agentHasNative, s.initID
		s.mu.Unlock()
		if initID != "" || !hasNative {
			t.Fatalf("escaped oversized initialize failed: hasNative=%v initID=%q", hasNative, initID)
		}

		nativeNotice := testACPLine(t, store.Record{"jsonrpc": "2.0", "method": ACPSuggestionMethod, "params": store.Record{"sessionId": "s-nat", "suggestion": "native"}})
		if _, drop := s.fromAgent(nativeNotice); drop {
			t.Fatal("native suggestion notification was dropped under default respect policy")
		}
		sendACPPrompt(t, s, 2, "s-nat", "干活")
		updateACP(t, s, "s-nat", "agent_message_chunk", "干完了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if got := f.events(t); len(got) != 0 {
			t.Fatalf("expected 0 logged events under native respect after escaped oversized initialize, got %d: %+v", len(got), got)
		}
	})

	t.Run("oversized_initialize_with_native_under_override_suppresses_native_and_delivers", func(t *testing.T) {
		f := newACPWireFixture(t, "覆盖建议")
		if err := f.app.UpdateConfig("native_suggestions", map[string]string{"devin": "override"}); err != nil {
			t.Fatal(err)
		}
		s := f.proxy

		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":true}},"hugeBlob":"` +
			strings.Repeat("E", acpMaxInspectBytes) + `"}}}` + "\n")
		if rewritten, drop := s.fromAgent(bigInit); rewritten != nil || drop {
			t.Fatalf("oversized initialize response altered wire: rewritten=%v drop=%v", rewritten != nil, drop)
		}

		nativeNotice := testACPLine(t, store.Record{"jsonrpc": "2.0", "method": ACPSuggestionMethod, "params": store.Record{"sessionId": "s-ov", "suggestion": "native"}})
		if _, drop := s.fromAgent(nativeNotice); !drop {
			t.Fatal("native suggestion notification was not dropped under explicit override after oversized initialize")
		}
		sendACPPrompt(t, s, 2, "s-ov", "修一下")
		updateACP(t, s, "s-ov", "agent_message_chunk", "修好了。", nil)
		responseACP(t, s, 2, "end_turn")
		awaitACP(t, "override suggestion after oversized initialize", func() bool {
			return len(recordsOfKind(f.events(t), "prediction")) == 1
		})
		adapters := recordsOfKind(f.events(t), "adapter")
		if len(adapters) != 1 || store.Str(adapters[0]["state"]) != "active_override" {
			t.Fatalf("unexpected adapter event after oversized native initialize under override: %+v", adapters)
		}
	})

	t.Run("oversized_initialize_without_native_logs_oversized_initialize_and_stays_unclaimed", func(t *testing.T) {
		f := newACPWireFixture(t, "不该注入")
		s := f.proxy
		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":false}},"hugeBlob":"` +
			strings.Repeat("F", acpMaxInspectBytes) + `"}}}` + "\n")
		s.fromAgent(bigInit)
		awaitACP(t, "oversized_initialize adapter event", func() bool {
			return len(recordsOfKind(f.events(t), "adapter")) == 1
		})
		s.drain()

		s.mu.Lock()
		hasNative, claimed := s.agentHasNative, s.claimedNative
		s.mu.Unlock()
		if hasNative || claimed {
			t.Fatalf("unexpected native/claimed state for non-native oversized initialize: hasNative=%v claimed=%v", hasNative, claimed)
		}
		adapters := recordsOfKind(f.events(t), "adapter")
		if len(adapters) != 1 || store.Str(adapters[0]["state"]) != "oversized_initialize" {
			t.Fatalf("unexpected adapter event: %+v", adapters)
		}
	})
}

func TestACPPersistLazyHostInfo(t *testing.T) {
	testutil.ClearModelEnv(t)
	stubAncestry := func(t *testing.T, fn func() []string) {
		t.Helper()
		orig := store.ProcessAncestry
		store.ProcessAncestry = fn
		t.Cleanup(func() { store.ProcessAncestry = orig })
	}

	t.Run("adapter_event_does_not_call_host_info_and_drains_promptly", func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		var releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(func() { close(release) }) }
		stubAncestry(t, func() []string {
			calls.Add(1)
			<-release
			return nil
		})

		a := testutil.ScratchApp(t)
		var wire bytes.Buffer
		s := newACPProxy(a, "devin", &wire)
		t.Cleanup(func() {
			unlock()
			s.drain()
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Error("persist worker did not exit")
			}
		})

		s.fromHost(testACPLine(t, store.Record{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": store.Record{"clientCapabilities": store.Record{"_meta": store.Record{"lody": store.Record{"promptSuggestions": store.Record{"version": 1}}}}},
		}))
		bigInit := []byte(`{"jsonrpc":"2.0","id":1,"result":{"agentCapabilities":{"_meta":{"lody":{"promptSuggestions":false}},"hugeBlob":"` +
			strings.Repeat("F", acpMaxInspectBytes) + `"}}}` + "\n")
		s.fromAgent(bigInit)
		awaitACP(t, "oversized_initialize adapter event", func() bool {
			events, err := a.Events(0)
			return err == nil && len(recordsOfKind(events, "adapter")) == 1
		})
		s.drain()

		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
			t.Fatal("persist worker did not exit after adapter event")
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("adapter event invoked ProcessAncestry %d time(s), want 0", got)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		adapters := recordsOfKind(events, "adapter")
		if len(adapters) != 1 || store.Str(adapters[0]["state"]) != "oversized_initialize" {
			t.Fatalf("unexpected adapter event after slow ancestry stub: %+v", adapters)
		}
	})

	t.Run("native_respect_turn_does_not_call_host_info", func(t *testing.T) {
		var calls atomic.Int32
		stubAncestry(t, func() []string {
			calls.Add(1)
			return nil
		})

		a := testutil.FreshApp(t)
		var wire bytes.Buffer
		s := newACPProxy(a, "devin", &wire)
		t.Cleanup(func() {
			s.drain()
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Error("persist worker did not exit")
			}
		})

		if connectACP(t, s, true, true) != nil {
			t.Fatal("native agent initialize should pass through")
		}
		promptSettled, donePrompt := s.predictors.Add(context.Background(), store.NativeOverride)
		defer donePrompt()
		sendACPPrompt(t, s, 2, "s-respect", "跑测试")
		select {
		case <-promptSettled.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("persist worker did not process respected prompt")
		}
		stopSettled, doneStop := s.predictors.Add(context.Background(), store.NativeOverride)
		defer doneStop()
		updateACP(t, s, "s-respect", "agent_message_chunk", "测试全过。", nil)
		responseACP(t, s, 2, "end_turn")
		select {
		case <-stopSettled.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("persist worker did not process respected stop")
		}
		s.drain()

		if got := calls.Load(); got != 0 {
			t.Fatalf("native respect turn invoked ProcessAncestry %d time(s), want 0", got)
		}
		testutil.AssertAbsent(t, a, "")
	})

	t.Run("prompt_stop_lazily_resolves_host_info_once", func(t *testing.T) {
		var calls atomic.Int32
		stubAncestry(t, func() []string {
			calls.Add(1)
			return []string{"T3 Code"}
		})

		a := testutil.ScratchApp(t)
		testutil.NewPolicyModel(t, "继续", false)
		var wire bytes.Buffer
		s := newACPProxy(a, "devin", &wire)
		t.Cleanup(func() {
			s.drain()
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Error("persist worker did not exit")
			}
		})

		if connectACP(t, s, true, false) == nil {
			t.Fatal("handshake declined")
		}
		sendACPPrompt(t, s, 2, "s-lazy", "继续做")
		updateACP(t, s, "s-lazy", "agent_message_chunk", "改完了。", nil)
		responseACP(t, s, 2, "end_turn")
		awaitACP(t, "prediction after lazy host resolution", func() bool {
			events, err := a.Events(0)
			return err == nil && len(recordsOfKind(events, "prediction")) == 1
		})
		s.drain()

		if got := calls.Load(); got != 1 {
			t.Fatalf("ProcessAncestry called %d time(s), want 1", got)
		}
		events, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		prompts := recordsOfKind(events, "prompt")
		stops := recordsOfKind(events, "stop")
		if len(prompts) != 1 || len(stops) != 1 {
			t.Fatalf("expected 1 prompt and 1 stop, got events: %+v", events)
		}
		for _, ev := range []store.Record{prompts[0], stops[0]} {
			host := store.Object(ev["host"])
			if host["shim"] != true || store.Str(host["host"]) != "t3code" {
				t.Fatalf("event %v missing expected lazy host info: %+v", ev["kind"], host)
			}
		}
	})

	t.Run("cancelled_drain_during_host_info_does_not_write_or_create_dirs", func(t *testing.T) {
		var calls atomic.Int32
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(func() { close(release) }) }
		stubAncestry(t, func() []string {
			calls.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return []string{"T3 Code"}
		})

		a := testutil.FreshApp(t)
		var wire bytes.Buffer
		s := newACPProxy(a, "devin", &wire)
		t.Cleanup(func() {
			unlock()
			s.drain()
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Error("persist worker did not exit")
			}
		})

		sendACPPrompt(t, s, 2, "s-cancel", "跑测试")
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("ProcessAncestry was not entered for prompt")
		}
		s.drain()
		unlock()
		select {
		case <-s.done:
		case <-time.After(2 * time.Second):
			t.Fatal("persist worker did not exit after ProcessAncestry unblocked")
		}

		if got := calls.Load(); got != 1 {
			t.Fatalf("ProcessAncestry called %d time(s), want 1", got)
		}
		testutil.AssertAbsent(t, a, "")
	})

	t.Run("policy_change_during_host_info_rechecks_before_writing", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			flip   func(t *testing.T, a store.App, s *acpProxy)
			absent []string
		}{
			{
				name: "config_respect",
				flip: func(t *testing.T, a store.App, _ *acpProxy) {
					testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"devin":"respect"}}`)
				},
				absent: []string{"events.jsonl", "jobs"},
			},
			{
				name: "paused",
				flip: func(t *testing.T, a store.App, _ *acpProxy) {
					if err := os.MkdirAll(a.Data, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(a.Path("disabled"), nil, 0600); err != nil {
						t.Fatal(err)
					}
				},
				absent: []string{"events.jsonl", "jobs"},
			},
			{
				name: "reinitialize_native",
				flip: func(t *testing.T, _ store.App, s *acpProxy) {
					if connectACP(t, s, true, true) != nil {
						t.Fatal("native agent initialize should pass through")
					}
				},
				absent: []string{""},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				entered := make(chan struct{}, 1)
				release := make(chan struct{})
				var releaseOnce sync.Once
				unlock := func() { releaseOnce.Do(func() { close(release) }) }
				stubAncestry(t, func() []string {
					calls.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					<-release
					return []string{"T3 Code"}
				})

				a := testutil.FreshApp(t)
				var wire bytes.Buffer
				s := newACPProxy(a, "devin", &wire)
				t.Cleanup(func() {
					unlock()
					s.drain()
					select {
					case <-s.done:
					case <-time.After(2 * time.Second):
						t.Error("persist worker did not exit")
					}
				})

				sendACPPrompt(t, s, 2, "s-flip", "跑测试")
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatal("ProcessAncestry was not entered for prompt")
				}
				tc.flip(t, a, s)
				rechecked, doneRecheck := s.predictors.Add(context.Background(), store.NativeOverride)
				defer doneRecheck()
				unlock()
				select {
				case <-rechecked.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("policy was not rechecked after HostInfo")
				}
				s.drain()
				select {
				case <-s.done:
				case <-time.After(2 * time.Second):
					t.Fatal("persist worker did not exit")
				}

				if got := calls.Load(); got != 1 {
					t.Fatalf("ProcessAncestry called %d time(s), want 1", got)
				}
				testutil.AssertAbsent(t, a, tc.absent...)
			})
		}

		t.Run("config_shadow_on_stop_uses_shadow_mode", func(t *testing.T) {
			var calls atomic.Int32
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unlock := func() { releaseOnce.Do(func() { close(release) }) }
			stubAncestry(t, func() []string {
				calls.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return []string{"T3 Code"}
			})

			a := testutil.ScratchApp(t)
			testutil.NewPolicyModel(t, "继续", false)
			testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"devin":"respect"}}`)
			var wire bytes.Buffer
			s := newACPProxy(a, "devin", &wire)
			t.Cleanup(func() {
				unlock()
				s.drain()
				select {
				case <-s.done:
				case <-time.After(2 * time.Second):
					t.Error("persist worker did not exit")
				}
			})

			// Process prompt under respect so host remains nil until stop arrives.
			promptSettled, donePrompt := s.predictors.Add(context.Background(), store.NativeOverride)
			defer donePrompt()
			sendACPPrompt(t, s, 2, "s-shadow", "跑测试")
			select {
			case <-promptSettled.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("persist worker did not process respected prompt")
			}

			// Switch to override so stop enters HostInfo, then flip to shadow while HostInfo blocks.
			testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"devin":"override"}}`)
			updateACP(t, s, "s-shadow", "agent_message_chunk", "测试过了。", nil)
			responseACP(t, s, 2, "end_turn")
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("ProcessAncestry was not entered for stop")
			}
			testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"devin":"shadow"}}`)
			rechecked, doneRecheck := s.predictors.Add(context.Background(), store.NativeOverride)
			defer doneRecheck()
			unlock()

			awaitACP(t, "shadow prediction logged after HostInfo flip", func() bool {
				events, err := a.Events(0)
				return err == nil && len(recordsOfKind(events, "prediction")) == 1
			})
			s.drain()
			select {
			case <-s.done:
			case <-time.After(2 * time.Second):
				t.Fatal("persist worker did not exit")
			}

			if rechecked.Err() == nil {
				t.Fatal("policy was not rechecked to shadow after HostInfo")
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("ProcessAncestry called %d time(s), want 1", got)
			}
			events, err := a.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			preds := recordsOfKind(events, "prediction")
			if _, hasDelivered := preds[0]["delivered"]; len(preds) != 1 || hasDelivered || preds[0]["shadow"] != true {
				t.Fatalf("expected shadow prediction without delivered flag, got: %+v", preds)
			}
			s.outMu.Lock()
			gotWire := wire.String()
			s.outMu.Unlock()
			if gotWire != "" {
				t.Fatalf("expected no wire delivery in shadow mode, got: %s", gotWire)
			}
		})
	})
}
