package engine

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

// Property: concurrent reservations against any starting state grant exactly
// min(workers, cap-used) slots, where used is the authoritative count (today's
// counter when it holds one, else today's model predictions in the whole log),
// and leave the counter equal to used plus the slots granted.
// Extends TestDailyCapAtomicReservationAndNonModelExclusion,
// and TestDailyCapCountsWholeDayWithoutCounter.
func FuzzDailyCapReservationsMatchModel(f *testing.F) {
	f.Add(int64(1), uint8(2), uint8(0), uint8(5), uint8(0), uint8(0), uint8(0), uint8(6), uint8(255))
	f.Add(int64(2), uint8(3), uint8(5), uint8(0), uint8(0), uint8(0), uint8(0), uint8(4), uint8(0)) // over cap, no counter, tail misses them
	f.Add(int64(3), uint8(10), uint8(2), uint8(1), uint8(30), uint8(1), uint8(7), uint8(8), uint8(1))
	f.Add(int64(4), uint8(5), uint8(1), uint8(0), uint8(0), uint8(2), uint8(9), uint8(3), uint8(128))
	f.Add(int64(5), uint8(4), uint8(0), uint8(0), uint8(0), uint8(3), uint8(0), uint8(5), uint8(64))
	f.Add(int64(6), uint8(4), uint8(2), uint8(0), uint8(0), uint8(4), uint8(0), uint8(5), uint8(64))
	f.Add(int64(7), uint8(0), uint8(0), uint8(0), uint8(0), uint8(1), uint8(2), uint8(3), uint8(0))
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, seed int64, capRaw, modelToday, nonModel, yesterday, counterKind, counterVal, workersRaw, tailFrac uint8) {
		capacity := int(capRaw % 21)
		workers := 1 + int(workersRaw%12)
		if modelToday > 60 || nonModel > 60 || yesterday > 60 {
			t.Skip()
		}
		dir, err := os.MkdirTemp(root, "cap")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		a := store.App{Home: dir, Data: filepath.Join(dir, "data")}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}

		rng := rand.New(rand.NewSource(seed))
		now := store.Timestamp(time.Now())
		var events []store.Record
		for i := 0; i < int(modelToday); i++ {
			e := store.Record{"v": 1, "kind": "prediction", "ts": now - float64(rng.Intn(30)), "text": "继续"}
			if rng.Intn(3) == 0 {
				e["filter"], e["text"] = []string{"stale", "too_long", "question"}[rng.Intn(3)], nil // model ran
			}
			events = append(events, e)
		}
		for i := 0; i < int(nonModel); i++ {
			events = append(events, store.Record{"v": 1, "kind": "prediction", "ts": now,
				"filter": []string{"daily_cap", "no_model", "no_assistant"}[rng.Intn(3)]})
		}
		for i := 0; i < int(yesterday); i++ {
			events = append(events, store.Record{"v": 1, "kind": "prediction", "ts": now - 3*86400, "text": "旧"})
		}
		rng.Shuffle(len(events), func(i, j int) { events[i], events[j] = events[j], events[i] })
		if err := a.Append(events...); err != nil {
			t.Fatal(err)
		}
		// recent stands in for suggest's bounded tail: any suffix of the log.
		recent := events[len(events)*int(tailFrac)/256:]

		today := time.Now().Format("2006-01-02")
		counted, counter := false, 0
		switch counterKind % 5 {
		case 1: // today's counter
			counter = int(counterVal % 25)
			counted = counter > 0
			writeCapFile(t, a, fmt.Sprintf(`{"day":%q,"count":%d}`, today, counter))
		case 2: // an older day's counter
			writeCapFile(t, a, fmt.Sprintf(`{"day":"2001-01-01","count":%d}`, counterVal))
		case 3: // corrupt
			writeCapFile(t, a, `{"day":`)
		case 4: // today, explicit zero
			writeCapFile(t, a, fmt.Sprintf(`{"day":%q,"count":0}`, today))
		}
		before, _ := os.ReadFile(a.Path("daily_cap.json"))

		logged := func(es []store.Record) int {
			n := 0
			for _, e := range es {
				if e["kind"] == "prediction" && store.LocalDay(store.Number(e["ts"], 0)) == today && !IsNonModelFilter(store.Str(e["filter"])) {
					n++
				}
			}
			return n
		}
		used := logged(events)
		if counted {
			used = max(counter, logged(recent))
		}
		wantAllowed := 0
		if capacity > 0 {
			wantAllowed = min(workers, max(0, capacity-used))
		}

		var granted atomic.Int32
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, _, err := reserveDailyCap(a, capacity, recent, false)
				if err != nil {
					errs <- err
				}
				if ok {
					granted.Add(1)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		if got := int(granted.Load()); got != wantAllowed {
			t.Fatalf("granted %d of %d, want %d (cap %d, used %d, counted %v)", got, workers, wantAllowed, capacity, used, counted)
		}

		after, err := os.ReadFile(a.Path("daily_cap.json"))
		switch {
		case capacity <= 0:
			if string(after) != string(before) {
				t.Fatalf("cap 0 rewrote the counter: %q -> %q", before, after)
			}
		case wantAllowed == 0 && counted:
			if string(after) != string(before) {
				t.Fatalf("refusal with a counter rewrote it: %q -> %q", before, after)
			}
		default:
			var state struct {
				Day   string `json:"day"`
				Count int    `json:"count"`
			}
			if err != nil || json.Unmarshal(after, &state) != nil || state.Day != today || state.Count != used+wantAllowed {
				t.Fatalf("counter = %q (err %v), want day %s count %d", after, err, today, used+wantAllowed)
			}
		}
	})
}

func writeCapFile(t *testing.T, a store.App, body string) {
	t.Helper()
	if err := os.WriteFile(a.Path("daily_cap.json"), []byte(body+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}
