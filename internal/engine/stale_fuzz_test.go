package engine

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/store"
)

// staleDecision is the stale check suggest runs once a prediction is ready.
func staleDecision(a store.App, stop store.Record) (bool, error) {
	stopID := store.Str(stop["stop_id"])
	recent, err := a.EventsAfter(func(e store.Record) bool {
		return stopID != "" && e["kind"] == "stop" && store.Str(e["stop_id"]) == stopID
	}, store.StaleTail)
	if err != nil {
		return false, err
	}
	return MovedOn(recent, stop), nil
}

// Property: reading only the bounded tail never changes the stale decision.
// Whatever lands in the log around the stop (other sessions' records with
// timestamps far in the past or future, bodies of any size, the stop inside or
// beyond the tail window), the answer equals movedOn over the whole file.
// Extends TestStaleCheckSeesPromptBeyondBoundedTail.
func FuzzStaleCheckMatchesFullScan(f *testing.F) {
	f.Add(int64(1), uint16(10), uint16(5), uint16(200), uint8(0))
	f.Add(int64(2), uint16(0), uint16(200), uint16(6000), uint8(1))    // stop pushed out of the tail
	f.Add(int64(3), uint16(150), uint16(0), uint16(4000), uint8(0))    // nothing after the stop
	f.Add(int64(4), uint16(50), uint16(120), uint16(3500), uint8(255)) // follow-up then padding
	f.Add(int64(5), uint16(100), uint16(200), uint16(6000), uint8(3))
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, seed int64, before, after, maxBody uint16, follow uint8) {
		if before > 200 || after > 200 || maxBody > 6000 {
			t.Skip()
		}
		rng := rand.New(rand.NewSource(seed))
		const now = 1_800_000_000.0
		pad := func() store.Record {
			return store.Record{"v": 1, "kind": []string{"prompt", "stop", "prediction", "start"}[rng.Intn(4)],
				"sid": "other" + string(rune('a'+rng.Intn(5))), "ts": now + float64(rng.Intn(14400)-7200),
				"assistant": strings.Repeat("x", rng.Intn(int(maxBody)+1))}
		}
		var events []store.Record
		for i := 0; i < int(before); i++ {
			e := pad()
			if rng.Intn(8) == 0 { // the same session's earlier history
				e["source"], e["sid"], e["ts"] = "claude", "s1", now-float64(1+rng.Intn(600))
			}
			events = append(events, e)
		}
		stop := store.Record{"v": 1, "kind": "stop", "sid": "s1", "source": "claude", "ts": now, "stop_id": "the-stop"}
		events = append(events, stop)
		followAt := -1
		if follow&1 == 1 {
			followAt = int(follow>>1) % (int(after) + 1)
		}
		for i := 0; i <= int(after); i++ {
			if i == followAt {
				kind := []string{"prompt", "start", "stop"}[rng.Intn(3)]
				e := store.Record{"v": 1, "kind": kind, "source": "claude", "sid": "s1", "ts": now + float64(1+rng.Intn(30))}
				if kind == "stop" {
					switch rng.Intn(4) {
					case 0:
						e["skip"] = "continuation"
					case 1:
						e["skip"], e["outcome"], e["reason"], e["assistant"], e["assistant_len"] = "failed", "failed", "shutdown", "", float64(0)
					case 2:
						e["skip"], e["reason"], e["assistant"], e["assistant_len"] = "reason:shutdown", "shutdown", "", float64(0)
					}
				}
				events = append(events, e)
			}
			if i < int(after) {
				events = append(events, pad())
			}
		}

		var data bytes.Buffer
		for _, e := range events {
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			data.Write(append(line, '\n'))
		}
		a := store.App{Home: dir, Data: filepath.Join(dir, "data")}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.Path("events.jsonl"), data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		all, err := a.Events(0)
		if err != nil {
			t.Fatal(err)
		}
		want := MovedOn(all, stop)
		got, err := staleDecision(a, stop)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("bounded stale check = %v, full scan = %v (log %d bytes, tail %d, follow-up at %d of %d)",
				got, want, data.Len(), store.StaleTail, followAt, after)
		}
	})
}
