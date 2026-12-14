package shim

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestAudit02_PauseStopsRunningProxiesAndWorker(t *testing.T) {
	t.Run("acp_proxy", func(t *testing.T) {
		f := newACPWireFixture(t, "一起改掉")
		s := f.proxy
		if connectACP(t, s, true, true) != nil {
			t.Fatal("native agent initialize should pass through")
		}
		// Force override first so proxy would normally replace native suggestions.
		testutil.WritePolicyConfig(t, f.app, `{"native_suggestions":{"devin":"override"}}`)
		if err := f.app.Toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		// Under pause, native suggestion frames must NOT be dropped.
		nativeFrame := testACPLine(t, store.Record{"jsonrpc": "2.0", "method": ACPSuggestionMethod, "params": store.Record{
			"sessionId": "s1", "result": store.Record{"type": "completed", "text": "原生"},
		}})
		if _, drop := s.fromAgent(nativeFrame); drop {
			t.Fatal("paused ACP proxy dropped agent native suggestion")
		}
		sendACPPrompt(t, s, 2, "s1", "跑测试")
		updateACP(t, s, "s1", "agent_message_chunk", "测试过了。", nil)
		responseACP(t, s, 2, "end_turn")
		s.drain()
		if len(f.model) != 0 {
			t.Fatalf("paused ACP proxy called model %d time(s)", len(f.model))
		}
		if events := f.events(t); len(events) != 0 {
			t.Fatalf("paused ACP proxy wrote events: %+v", events)
		}
	})

	t.Run("claude_shim", func(t *testing.T) {
		f := newClaudeFixture(t)
		model := testutil.NewPolicyModel(t, "一起改掉", false)
		if err := f.app.Toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		f.turn(t, "u1")
		f.native(t)
		f.shim.workers.Wait()
		if got := f.suggestions(t); len(got) != 1 || got[0] != "原生建议" {
			t.Fatalf("paused claude shim stdout suggestions = %v, want [原生建议]", got)
		}
		if model.Calls.Load() != 0 {
			t.Fatalf("paused claude shim called model %d time(s)", model.Calls.Load())
		}
		if events, _ := f.app.Events(0); len(events) != 0 {
			t.Fatalf("paused claude shim wrote events: %+v", events)
		}
	})

	t.Run("hook_worker", func(t *testing.T) {
		a := testutil.ScratchApp(t)
		model := testutil.NewPolicyModel(t, "一起改掉", false)
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := a.Toggle("disabled", true); err != nil {
			t.Fatal(err)
		}
		jobData, err := json.Marshal(engine.Job{
			Stop: store.Record{
				"v": 1, "kind": "stop", "stop_id": "st-paused", "sid": "s1",
				"source": "codex", "ts": store.Timestamp(time.Now()), "assistant": "测试过了。",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		jobPath := filepath.Join(a.Path("jobs"), "paused.json")
		if err := os.WriteFile(jobPath, jobData, 0600); err != nil {
			t.Fatal(err)
		}
		if err := engine.RunJob(a, jobPath); err != nil {
			t.Fatalf("runJob under pause returned err = %v", err)
		}
		if model.Calls.Load() != 0 {
			t.Fatalf("paused worker called model %d time(s)", model.Calls.Load())
		}
		if events, _ := a.Events(0); len(events) != 0 {
			t.Fatalf("paused worker wrote events: %+v", events)
		}
		if platform.Exists(jobPath) {
			t.Fatal("paused worker did not clean up job file")
		}
	})
}
