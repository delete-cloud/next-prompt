package engine

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

// Exercise the hook -> serialized job -> worker and plugin -> adapter paths.
// Counting model requests catches duplicates even if one suggestion was hidden.
func TestAlmaACPPrediction(t *testing.T) {
	for _, tc := range []struct {
		name, steps, want string
	}{
		{"plugin start first", "start prompt stop plugin worker", "alma"},
		{"hook before delayed turn-start", "prompt stop start plugin worker", "alma"},
		{"stop only and no turn-start", "stop plugin worker", "alma"},
		{"late stop after turn file cleared", "prompt start plugin clear stop worker", "alma"},
		{"no plugin", "prompt stop worker", "codex"},
		{"disabled after start", "start prompt stop worker", "codex"},
		{"disabled on next message", "plugin next prompt stop worker", "alma,codex"},
		{"plugin slower than fallback", "start prompt stop worker plugin", "codex"},
		{"bash tool with thread only", "bash start prompt stop plugin worker", "alma,codex"},
		{"wrong thread file", "other prompt stop plugin worker", "alma,codex"},
		{"malformed turn file", "broken prompt stop plugin worker", "alma,codex"},
		{"plain terminal", "terminal prompt stop worker", "codex"},
		{"Herdr", "herdr prompt stop plugin worker", "alma,codex"},
		{"Lody", "lody prompt stop plugin worker", "alma,codex"},
		{"Paseo", "paseo prompt stop plugin worker", "alma,codex"},
		{"T3", "t3 prompt stop plugin worker", "alma,codex"},
		{"Claude override", "override prompt stop plugin worker", "alma"},
		{"Claude shadow", "shadow prompt stop plugin worker", "alma"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.QuietHostEnv(t)
			for _, key := range []string{"LODY_SESSION_ID", "LODY_WORKSPACE_SESSION_ID", "HERDR_ENV", "HERDR_PANE_ID", "HC_TERMINAL_ID", "TERM_PROGRAM", "PASEO_TERMINAL_ID"} {
				t.Setenv(key, "")
			}
			a := testutil.ScratchApp(t)
			model := testutil.NewPolicyModel(t, "继续测试", false)
			spawned := stubSpawn(t, nil)
			path := filepath.Join(a.Home, "turn.json")
			t.Setenv("ALMA_THREAD_ID", "A1")
			t.Setenv("ALMA_TURN_FILE", path)
			write := func(body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(`{"threadId":"A1","messageId":"A1--m1"}`)
			source := "codex"
			hook := func(payload string) {
				t.Helper()
				input, _ := hookPipe(t, []byte(payload))
				if err := handleHook(a, source, "", input); err != nil {
					t.Fatal(err)
				}
			}
			for _, step := range strings.Fields(tc.steps) {
				switch step {
				case "bash":
					t.Setenv("ALMA_TURN_FILE", "")
					t.Setenv("ALMA_MESSAGE_ID", "A1--m1")
				case "terminal":
					t.Setenv("ALMA_THREAD_ID", "")
					t.Setenv("ALMA_TURN_FILE", "")
				case "herdr", "lody", "paseo":
					testutil.StubAncestry(t, []string{step})
				case "t3":
					testutil.StubAncestry(t, []string{"T3 Code"})
				case "other":
					write(`{"threadId":"B","messageId":"A1--m1"}`)
				case "broken":
					write(`{"threadId":`)
				case "clear":
					write(`{"threadId":"A1"}`)
				case "next":
					write(`{"threadId":"A1","messageId":"A1--m2"}`)
				case "override", "shadow":
					source = "claude"
					testutil.WritePolicyConfig(t, a, `{"native_suggestions":{"claude":"`+step+`"}}`)
				case "start":
					if err := handleAdapterStart(a, strings.NewReader(`{"source":"alma","sid":"A1"}`), io.Discard); err != nil {
						t.Fatal(err)
					}
				case "prompt":
					hook(`{"hook_event_name":"UserPromptSubmit","session_id":"agent","prompt":"跑下测试"}`)
				case "stop":
					hook(`{"hook_event_name":"Stop","session_id":"agent","last_assistant_message":"测试过了。"}`)
				case "plugin":
					var sid any
					input := adapterTurn("alma", store.Record{"host": "alma", "message_id": "m1"})
					if err := handleAdapterEnd(a, strings.NewReader(input), &sid, func(msg store.Record) (bool, error) {
						return msg["type"] == "suggestion", nil
					}); err != nil {
						t.Fatal(err)
					}
				case "worker":
					if len(*spawned) != 1 {
						t.Fatalf("jobs = %v", *spawned)
					}
					if err := runJob(a, (*spawned)[0], 0); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal(step)
				}
			}
			events, err := a.Events(0)
			if err != nil {
				t.Fatal(err)
			}
			var sources []string
			for _, event := range events {
				if event["kind"] == "prediction" {
					sources = append(sources, store.Str(event["source"]))
				}
			}
			if strings.Join(sources, ",") != tc.want || int(model.Calls.Load()) != len(sources) {
				t.Fatalf("predictions %v, requests %d, want %s", sources, model.Calls.Load(), tc.want)
			}
		})
	}
}
