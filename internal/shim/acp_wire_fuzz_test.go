package shim

import (
	"bytes"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
)

// Property: however the agent's output is chunked, and whenever a suggestion
// is offered, every injected frame starts at a line boundary, and removing the
// injected frames gives back the agent's bytes unchanged.
// Extends TestACPProxyDoesNotInjectAfterUnterminatedLine.
func FuzzACPInjectionKeepsAgentStreamIntact(f *testing.F) {
	f.Add([]byte("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{}}\n"), []byte{3, 9, 200}, []byte{1, 1, 1})
	f.Add([]byte("partial-without-newline"), []byte{5}, []byte{1, 1})
	f.Add([]byte("a\nb\n\nc"), []byte{1, 1, 1, 1, 1, 1}, []byte{1, 0, 1, 0, 1, 1})
	f.Add([]byte("line one\r\nline two\r\n"), []byte{4, 7}, []byte{1, 1, 1})
	f.Add([]byte("{\"id\":99,\"result\":{\"stopReason\":\"end_turn\"}}\n{\"x\":"), []byte{10, 40}, []byte{1, 1, 1})
	// No prompt ever reaches the model here, so one app directory serves every input
	// and the model endpoint is unreachable on purpose.
	dir := f.TempDir()
	a := store.App{Home: dir, Data: filepath.Join(dir, "data")}
	if err := a.EnsureDirs(); err != nil {
		f.Fatal(err)
	}
	f.Setenv("NEXT_PROMPT_MODEL", "stub")
	f.Setenv("NEXT_PROMPT_BASE_URL", "http://127.0.0.1:1")
	f.Fuzz(func(t *testing.T, data, cuts, offers []byte) {
		if len(data) > 8192 || len(cuts) > 256 || len(offers) > 256 {
			t.Skip()
		}
		var out bytes.Buffer
		s := newACPProxyWithHost(a, "devin", &out, store.Record{"host": "lody"})
		defer s.drain()
		// State after a host that supports suggestions finished initialize (see connectACP),
		// set directly so no adapter event is written to disk per input.
		s.mu.Lock()
		s.clientOK, s.claimedNative = true, true
		s.mu.Unlock()
		fx := struct{ wire *bytes.Buffer }{&out}

		type span struct{ start, end int }
		var injected []span
		offer := func(i int) {
			if i >= len(offers) || offers[i]&1 == 0 {
				return
			}
			before := fx.wire.Len()
			if _, err := s.deliver("s1", 0, store.Record{"type": "suggestion", "text": "继续", "id": fmt.Sprintf("fz%d", i)}); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			if after := fx.wire.Len(); after > before {
				injected = append(injected, span{before, after})
			}
		}

		rest := data
		for i := 0; len(rest) > 0; i++ {
			n := len(rest)
			if i < len(cuts) && cuts[i] != 0 {
				n = min(int(cuts[i]), len(rest))
			}
			if err := s.forwardAgent(rest[:n]); err != nil {
				t.Fatalf("forwardAgent: %v", err)
			}
			rest = rest[n:]
			offer(i)
		}

		wire := fx.wire.Bytes()
		var agent []byte
		last := 0
		for _, sp := range injected {
			if sp.start != 0 && wire[sp.start-1] != '\n' {
				t.Fatalf("suggestion injected mid-line at %d: %q", sp.start, wire)
			}
			agent = append(agent, wire[last:sp.start]...)
			last = sp.end
		}
		agent = append(agent, wire[last:]...)
		if !bytes.Equal(agent, data) {
			t.Fatalf("agent stream altered:\n got  %q\n want %q", agent, data)
		}
	})
}
