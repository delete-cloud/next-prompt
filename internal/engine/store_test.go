package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestConfigPreservesForeignKeys(t *testing.T) {
	a := testutil.ScratchApp(t)
	if err := os.WriteFile(a.Path("config.json"), []byte(`{"judge":["auto/judge"],"lody_launchers":{"claude":"中文"},"lody_claude":true,"future":{"sequence":9007199254740993,"markup":"<标签>"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	before := a.Config()
	updates := make(chan error, 2)
	go func() { updates <- a.UpdateConfig("history", []string{"recall"}) }()
	go func() { updates <- a.UpdateConfig("model", []string{"magpie:org/model:tag"}) }()
	for i := 0; i < 2; i++ {
		if err := <-updates; err != nil {
			t.Fatal(err)
		}
	}
	after := a.Config()
	for key, prior := range before {
		var want, got strings.Builder
		encode := func(w *strings.Builder, raw json.RawMessage) {
			t.Helper()
			var value any
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.UseNumber()
			if err := dec.Decode(&value); err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Fatal(err)
			}
		}
		encode(&want, prior)
		encode(&got, after[key])
		if got.String() != want.String() {
			t.Errorf("config key %s changed: %s != %s", key, got.String(), want.String())
		}
	}
	if !reflect.DeepEqual(configList(after["model"]), []string{"magpie:org/model:tag"}) ||
		!reflect.DeepEqual(HistoryOrder(after), []string{"recall"}) {
		t.Fatal("concurrent updates did not both persist")
	}
	raw, err := os.ReadFile(a.Path("config.json"))
	if err != nil || !strings.Contains(string(raw), "<标签>") {
		t.Fatalf("config must contain literal UTF-8 and angle brackets: %v", err)
	}
}

func TestDailyCapAtomicReservationAndNonModelExclusion(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "2")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		time.Sleep(80 * time.Millisecond)
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>继续</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)

	// Pre-seed non-model suppressions for today; they must NOT consume quota.
	now := store.Timestamp(time.Now())
	for i := 0; i < 5; i++ {
		if err := a.Append(store.Record{"v": 1, "kind": "prediction", "ts": now, "filter": "no_model", "text": nil}); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(store.Record{"v": 1, "kind": "prediction", "ts": now, "filter": "daily_cap", "text": nil}); err != nil {
			t.Fatal(err)
		}
	}

	cfg := a.Config()
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		stop, err := RecordTurnEnd(a, store.Record{
			"sid": fmt.Sprintf("cap-%d", i), "source": "claude", "assistant": "好了。", "ts": now + float64(i)*0.001,
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(st store.Record) {
			defer wg.Done()
			errs <- Suggest(a, context.Background(), st, cfg, nil, nil, DeliveryHook, nil, nil)
		}(stop)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("suggest failed: %v", err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("DAILY_CAP=2 allowed %d concurrent model requests", got)
	}
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	capped := 0
	for _, e := range events {
		if e["kind"] == "prediction" && e["filter"] == "daily_cap" && strings.HasPrefix(store.Str(e["sid"]), "cap-") {
			capped++
		}
	}
	if capped != workers-2 {
		t.Fatalf("expected %d daily_cap suppressions, got %d", workers-2, capped)
	}
	// Verify errors.Is sentinel sanity
	if !errors.Is(ErrStaleDelivery, ErrStaleDelivery) {
		t.Fatal("sentinel broken")
	}
}

// Without a counter for today, predictions earlier than the bounded tail still count toward the cap.
func TestDailyCapCountsWholeDayWithoutCounter(t *testing.T) {
	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "2")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>继续</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	now := store.Timestamp(time.Now())
	var log bytes.Buffer
	for i := 0; i < 2; i++ {
		line, _ := json.Marshal(store.Record{"v": 1, "kind": "prediction", "sid": "early", "ts": now, "text": "继续"})
		log.Write(append(line, '\n'))
	}
	// The tail's first record is older than midnight (a late prompt's start time), which must not be
	// taken as proof that the tail covers the whole day.
	log.Write(testutil.PaddingEvents(t, store.EventTail+100_000, now-2*86400))
	if err := os.WriteFile(a.Path("events.jsonl"), log.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := a.Config()
	stop, err := RecordTurnEnd(a, store.Record{"sid": "late", "source": "claude", "assistant": "好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := Suggest(a, context.Background(), stop, cfg, nil, nil, DeliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("cap of 2 already used today, but %d model request(s) were made", got)
	}
	raw, err := os.ReadFile(a.Path("daily_cap.json"))
	var saved struct {
		Day   string `json:"day"`
		Count int    `json:"count"`
	}
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Day != time.Now().Format("2006-01-02") || saved.Count != 2 {
		t.Fatalf("refusal did not record today's count: %s err=%v", raw, err)
	}
}
