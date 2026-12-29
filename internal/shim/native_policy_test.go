package shim

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

// ---------------------------------------------------------------- claude-shim

func claudeLine(t *testing.T, v store.Record) []byte {
	t.Helper()
	data, err := store.JSONLine(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type claudeFixture struct {
	app  store.App
	shim *claudeShim
	out  *bytes.Buffer
}

func newClaudeFixture(t *testing.T) claudeFixture {
	t.Helper()
	a := testutil.ScratchApp(t)
	var out bytes.Buffer
	shim := newClaudeShim(a, "", &out, store.Record{"host": "lody"})
	t.Cleanup(shim.cancel)
	return claudeFixture{a, shim, &out}
}

func (f claudeFixture) turn(t *testing.T, uuid string) {
	t.Helper()
	f.shim.readInput(claudeLine(t, store.Record{"type": "user", "session_id": "S", "uuid": uuid, "message": store.Record{"content": "跑测试"}}))
	for _, msg := range []store.Record{
		{"type": "assistant", "session_id": "S", "message": store.Record{"content": []store.Record{{"type": "text", "text": "测试过了。"}}}},
		{"type": "result", "subtype": "success", "session_id": "S", "result": "测试过了。", "user_message_uuids": []string{uuid}},
	} {
		if err := f.shim.writeOutput(claudeLine(t, msg)); err != nil {
			t.Fatal(err)
		}
	}
}

func (f claudeFixture) native(t *testing.T) {
	t.Helper()
	if err := f.shim.writeOutput(claudeLine(t, store.Record{"type": "prompt_suggestion", "session_id": "S", "suggestion": "原生建议"})); err != nil {
		t.Fatal(err)
	}
}

func (f claudeFixture) suggestions(t *testing.T) []string {
	t.Helper()
	f.shim.outMu.Lock()
	defer f.shim.outMu.Unlock()
	var texts []string
	for _, line := range bytes.Split(f.out.Bytes(), []byte{'\n'}) {
		if msg := decodeACP(line); msg["type"] == "prompt_suggestion" {
			texts = append(texts, store.Str(msg["suggestion"]))
		}
	}
	return texts
}

func TestClaudeShimInFlightFlipToRespect(t *testing.T) {
	f := newClaudeFixture(t)
	model := testutil.NewPolicyModel(t, "一起改掉", true)
	f.turn(t, "u1")
	model.WaitEntered(t)
	testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"respect"}}`)
	// The resumed native frame is forwarded untouched and unlogged; the switch cancels the predictor.
	f.native(t)
	f.shim.workers.Wait()
	if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
		t.Fatalf("stdout suggestions = %v", got)
	}
	if kinds := testutil.EventKinds(t, f.app); strings.Join(kinds, ",") != "prompt,stop" {
		t.Fatalf("events = %v", kinds)
	}
	testutil.AssertAbsent(t, f.app, "errors.log")

	// Later turns under respect write nothing and call no model.
	f.turn(t, "u2")
	f.native(t)
	f.shim.workers.Wait()
	if kinds := testutil.EventKinds(t, f.app); len(kinds) != 2 || model.Calls.Load() != 1 {
		t.Fatalf("events after respected turn = %v, calls %d", kinds, model.Calls.Load())
	}
}

func TestClaudeShimDeliverRecheckWithoutCancel(t *testing.T) {
	f := newClaudeFixture(t)
	model := testutil.NewPolicyModel(t, "一起改掉", true)
	f.turn(t, "u1")
	model.WaitEntered(t)
	testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"claude":"shadow"}}`)
	close(model.Release)
	f.shim.workers.Wait()
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("injected after switching to shadow: %v", got)
	}
	if kinds := testutil.EventKinds(t, f.app); strings.Join(kinds, ",") != "prompt,stop" {
		t.Fatalf("events = %v", kinds)
	}
	testutil.AssertAbsent(t, f.app, "errors.log")
}

func TestClaudeShimShadowAndLegacy(t *testing.T) {
	for name, cfg := range map[string]string{
		"shadow": `{"native_suggestions":{"claude":"shadow"}}`,
		"legacy": `{"claude_suggestion":"native"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newClaudeFixture(t)
			testutil.NewPolicyModel(t, "一起改掉", false)
			testutil.WritePolicyConfig(t, f.app, cfg)
			f.turn(t, "u1")
			f.native(t)
			f.shim.workers.Wait()
			if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
				t.Fatalf("stdout suggestions = %v", got)
			}
			events, _ := f.app.Events(0)
			var pred, alt store.Record
			for _, e := range events {
				switch e["kind"] {
				case "prediction":
					pred = e
				case "prediction_alt":
					alt = e
				}
			}
			if _, has := pred["delivered"]; pred == nil || has || pred["shadow"] != true || alt == nil || alt["text"] != "原生建议" {
				t.Fatalf("events = %v", events)
			}
		})
	}
}

func TestClaudeShimOverrideReplacesNative(t *testing.T) {
	f := newClaudeFixture(t)
	testutil.NewPolicyModel(t, "一起改掉", false)
	f.turn(t, "u1")
	f.shim.workers.Wait()
	f.native(t)
	if got := f.suggestions(t); len(got) != 1 || got[0] != "一起改掉" {
		t.Fatalf("stdout suggestions = %v", got)
	}
	if kinds := strings.Join(testutil.EventKinds(t, f.app), ","); kinds != "prompt,stop,prediction,prediction_alt" {
		t.Fatalf("events = %s", kinds)
	}
}

func TestClaudeShimPolicyCacheRace(t *testing.T) {
	f := newClaudeFixture(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f.shim.state.Lock()
					_ = f.shim.currentPolicy()
					f.shim.state.Unlock()
					_ = f.shim.currentPolicy()
				}
			}
		}()
	}
	for i, mode := range []string{"respect", "shadow", "override", "respect"} {
		testutil.WritePolicyConfig(t, f.app, fmt.Sprintf(`{"native_suggestions":{"claude":%q},"n":%d}`, mode, i))
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if got := f.shim.currentPolicy(); got != store.NativeRespect {
		t.Fatalf("currentPolicy = %s", got)
	}
}

// ---------------------------------------------------------------- acp-shim

func acpNativeFrame(t *testing.T, id any) []byte {
	t.Helper()
	msg := store.Record{"jsonrpc": "2.0", "method": ACPSuggestionMethod, "params": store.Record{"sessionId": "S", "suggestionId": "n1",
		"result": store.Record{"type": "completed", "text": "原生"}}}
	if id != nil {
		msg["id"] = id
	}
	return testACPLine(t, msg)
}

func acpTurn(t *testing.T, s *acpProxy, id int) {
	t.Helper()
	sendACPPrompt(t, s, id, "S", "跑下测试")
	updateACP(t, s, "S", "agent_message_chunk", "测试过了。", nil)
	responseACP(t, s, id, "end_turn")
}

func TestACPShadowNonNativeAgent(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"shadow"}}`)
	if connectACP(t, f.proxy, true, false) != nil {
		t.Fatal("shadow must not claim suggestions")
	}
	acpTurn(t, f.proxy, 2)
	awaitACP(t, "shadow prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	events := f.events(t)
	pred := recordsOfKind(events, "prediction")[0]
	if _, has := pred["delivered"]; events[0]["state"] != "shadow" || has || pred["shadow"] != true || len(f.text(t)) != 0 {
		t.Fatalf("events = %v wire %v", events, f.text(t))
	}
}

func TestACPNativeAgentOverrideAndFlips(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	s := f.proxy
	testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"override"}}`)
	if connectACP(t, s, true, true) != nil {
		t.Fatal("a native agent's initialize must pass through")
	}
	// Pure native notifications are replaced; requests with an id always pass.
	if err := s.forwardAgent(acpNativeFrame(t, nil)); err != nil {
		t.Fatal(err)
	}
	if out, drop := s.fromAgent(acpNativeFrame(t, 7)); out != nil || drop {
		t.Fatal("a request must never be dropped")
	}
	if len(f.text(t)) != 0 {
		t.Fatalf("native notification forwarded under override: %v", f.text(t))
	}
	acpTurn(t, s, 2)
	awaitACP(t, "override delivery", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	events := f.events(t)
	if events[0]["state"] != "active_override" || recordsOfKind(events, "prediction")[0]["delivered"] != true {
		t.Fatalf("events = %v", events)
	}
	if got := f.text(t); len(got) != 2 || got[1] != "提交吧" {
		t.Fatalf("wire = %v", got)
	}

	// Live switch to respect: native frames pass again and turns write nothing.
	testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"respect"}}`)
	if err := s.forwardAgent(acpNativeFrame(t, nil)); err != nil {
		t.Fatal(err)
	}
	before := len(f.events(t))
	acpTurn(t, s, 3)
	time.Sleep(100 * time.Millisecond)
	if got := f.text(t); len(got) != 3 || got[2] != "原生" || len(f.events(t)) != before {
		t.Fatalf("respect: wire %v events %v", got, f.events(t))
	}

	// Repeated initialize resets both capability flags.
	s.fromHost(testACPLine(t, store.Record{"id": 9, "method": "initialize", "params": store.Record{"clientCapabilities": store.Record{}}}))
	s.mu.Lock()
	reset := !s.agentHasNative && !s.claimedNative && !s.canInject()
	s.mu.Unlock()
	if !reset {
		t.Fatal("initialize did not reset native capability state")
	}
}

func TestACPInFlightFlipSuppressesDelivery(t *testing.T) {
	a := testutil.ScratchApp(t)
	model := testutil.NewPolicyModel(t, "提交吧", true)
	var wire bytes.Buffer
	s := newACPProxyWithHost(a, "devin", &wire, store.Record{"host": "lody"})
	t.Cleanup(s.drain)
	connectACP(t, s, true, false)
	acpTurn(t, s, 2)
	model.WaitEntered(t)
	testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"devin":"respect"}}`)
	close(model.Release)
	time.Sleep(200 * time.Millisecond)
	s.drain()
	s.outMu.Lock()
	got := wire.String()
	s.outMu.Unlock()
	if strings.Contains(got, "提交吧") {
		t.Fatalf("injected after switching to respect: %s", got)
	}
	if preds := recordsOfKind(func() []store.Record { e, _ := a.Events(0); return e }(), "prediction"); len(preds) != 0 {
		t.Fatalf("prediction appended after the switch: %v", preds)
	}
	testutil.AssertAbsent(t, a, "errors.log")
}

func TestACPLazyDirsUnderRespect(t *testing.T) {
	a := testutil.FreshApp(t)
	model := testutil.NewPolicyModel(t, "x", false)
	var wire bytes.Buffer
	s := newACPProxyWithHost(a, "devin", &wire, store.Record{"host": "t3code"})
	connectACP(t, s, true, true)
	acpTurn(t, s, 2)
	s.drain()
	if model.Calls.Load() != 0 {
		t.Fatal("model called for a respected native agent")
	}
	testutil.AssertAbsent(t, a, "")

	// Override writes lazily into a directory created on first use.
	b := testutil.FreshApp(t)
	s = newACPProxyWithHost(b, "devin", &wire, store.Record{"host": "t3code"})
	connectACP(t, s, true, false)
	acpTurn(t, s, 2)
	awaitACP(t, "lazy events", func() bool { e, _ := b.Events(0); return len(recordsOfKind(e, "prediction")) == 1 })
	s.drain()
}

func TestACPNonSupportingHostOverrideKeepsLast(t *testing.T) {
	f := newACPWireFixture(t, "提交吧")
	connectACP(t, f.proxy, false, false)
	acpTurn(t, f.proxy, 2)
	awaitACP(t, "prediction", func() bool { return len(recordsOfKind(f.events(t), "prediction")) == 1 })
	f.app.Append(store.Record{"v": 1, "kind": "noop"})
	pred, _, err := engine.LatestSuggestion(f.app, 1800, "")
	if err != nil || pred == nil || pred["delivered"] != false || pred["shadow"] != nil {
		t.Fatalf("latestSuggestion = %v %v", pred, err)
	}
}
