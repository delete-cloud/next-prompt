package main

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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestACPProxyDoesNotInjectAfterUnterminatedLine(t *testing.T) {
	f := newACPWireFixture(t, "继续")
	s := f.proxy
	connectACP(t, s, true, false)
	if err := s.forwardAgent([]byte("partial-without-newline")); err != nil {
		t.Fatal(err)
	}
	shown, err := s.deliver("s1", 0, record{"type": "suggestion", "text": "继续", "id": "id1"})
	if err != nil || shown {
		t.Fatalf("expected deliver to be suppressed mid-line, got shown=%v err=%v", shown, err)
	}
	if err := s.forwardAgent([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	shown, err = s.deliver("s1", 0, record{"type": "suggestion", "text": "继续", "id": "id2"})
	if err != nil || !shown {
		t.Fatalf("expected deliver to succeed after newline boundary, got shown=%v err=%v", shown, err)
	}
}

func TestFallbackRunsWhenPrimaryTimesOut(t *testing.T) {
	var primaryCalls, fallbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "slow-primary" {
			primaryCalls.Add(1)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		fallbackCalls.Add(1)
		fmt.Fprint(w, `{"model":"fast-fallback","content":[{"type":"text","text":"<next>跑测试吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "test")

	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	rec := predict(ctx, "user", "assistant", []string{"slow-primary", "fast-fallback"}, nil, 15*time.Second, 1)
	if primaryCalls.Load() != 1 || fallbackCalls.Load() != 1 {
		t.Fatalf("expected primary=1 fallback=1, got primary=%d fallback=%d rec=%#v", primaryCalls.Load(), fallbackCalls.Load(), rec)
	}
	if rec["text"] != "跑测试吧" || rec["model_id"] != "fast-fallback" || rec["filter"] != nil {
		t.Fatalf("fallback did not succeed: %#v", rec)
	}
	prior, ok := rec["fallback_from"].([]string)
	if !ok || len(prior) != 1 || !strings.Contains(prior[0], "slow-primary") {
		t.Fatalf("missing fallback_from timeout note: %#v", rec)
	}
}

func TestPredictStopsImmediatelyOnHostCancel(t *testing.T) {
	var fallbackCalls atomic.Int32
	started := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "primary" {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		fallbackCalls.Add(1)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	t.Setenv("NEXT_PROMPT_TOKEN", "test")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	go func() {
		<-started
		cancel()
	}()
	rec := predict(ctx, "user", "assistant", []string{"primary", "fallback"}, nil, 15*time.Second, 1)
	if fallbackCalls.Load() != 0 {
		t.Fatalf("fallback should not be called after parent cancel, got %d calls", fallbackCalls.Load())
	}
	if rec["filter"] != "api_error" {
		t.Fatalf("expected api_error on cancel, got %#v", rec)
	}
}

func TestStalePredictionRecordedAndExcludedFromShownAndFiltered(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)

	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": 100.0}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate delivery-boundary staleness (generation moved on right before wire write).
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryUI, func(msg record) (bool, error) {
		return false, errStaleDelivery
	}, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil || len(events) != 2 {
		t.Fatalf("events=%#v err=%v", events, err)
	}
	pred := events[1]
	if pred["stale"] != true || pred["filter"] != "stale" || pred["delivered"] != false {
		t.Fatalf("stale prediction fields wrong: %#v", pred)
	}
	// Verify reportStats does NOT count stale (with or without filter="stale") as shown or filt-hit.
	var stats reportStats
	stats.tally(pred, "提交吧", "SAME", false, 105.0, false)
	legacyStale := record{"text": "提交吧", "stale": true, "filter": nil}
	stats.tally(legacyStale, "提交吧", "SAME", false, 105.0, false)
	if stats.shown != 0 || stats.filtered != 0 || stats.exact != 0 {
		t.Fatalf("stale predictions polluted reportStats: %+v", stats)
	}
}

func TestUpdateConfigRefusesCorruptJSON(t *testing.T) {
	a := scratchApp(t)
	corrupt := []byte(`{"model": ["magpie:a/b"], trailing-garbage`)
	if err := os.WriteFile(a.path("config.json"), corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.updateConfig("lody_launchers", true); err == nil {
		t.Fatal("expected updateConfig to fail on corrupt config.json")
	}
	after, err := os.ReadFile(a.path("config.json"))
	if err != nil || !bytes.Equal(after, corrupt) {
		t.Fatalf("corrupt config.json was modified: got=%q err=%v", after, err)
	}
}

func TestEditHostHookDetectsConcurrentExternalWrite(t *testing.T) {
	a := scratchApp(t)
	host := a.hostHooks()[0]
	original := "{\"keep\": 1}\n"
	putInstallFixture(t, host.path, original, 0600)
	concurrent := "{\"keep\": 1, \"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(concurrent), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := a.editHostHook(host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "changed concurrently") {
		t.Fatalf("expected concurrent modification error, got %v", err)
	}
	got, err := os.ReadFile(host.path)
	if err != nil || string(got) != concurrent {
		t.Fatalf("concurrent external edit was clobbered: got=%q err=%v", got, err)
	}
}

func TestDailyCapAtomicReservationAndNonModelExclusion(t *testing.T) {
	a := scratchApp(t)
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
	now := timestamp(time.Now())
	for i := 0; i < 5; i++ {
		if err := a.append(record{"v": 1, "kind": "prediction", "ts": now, "filter": "no_model", "text": nil}); err != nil {
			t.Fatal(err)
		}
		if err := a.append(record{"v": 1, "kind": "prediction", "ts": now, "filter": "daily_cap", "text": nil}); err != nil {
			t.Fatal(err)
		}
	}

	cfg := a.config()
	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		stop, err := a.recordTurnEnd(record{
			"sid": fmt.Sprintf("cap-%d", i), "source": "claude", "assistant": "好了。", "ts": now + float64(i)*0.001,
		}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(st record) {
			defer wg.Done()
			errs <- a.suggest(context.Background(), st, cfg, nil, nil, deliveryHook, nil, nil)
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
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	capped := 0
	for _, e := range events {
		if e["kind"] == "prediction" && e["filter"] == "daily_cap" && strings.HasPrefix(str(e["sid"]), "cap-") {
			capped++
		}
	}
	if capped != workers-2 {
		t.Fatalf("expected %d daily_cap suppressions, got %d", workers-2, capped)
	}
	// Verify errors.Is sentinel sanity
	if !errors.Is(errStaleDelivery, errStaleDelivery) {
		t.Fatal("sentinel broken")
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
	s := newACPProxy(scratchApp(t), "devin", w)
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
	shown, err := s.deliver("s1", 1, record{"type": "suggestion", "text": "旧建议", "id": "old"})
	if !errors.Is(err, errStaleDelivery) || shown {
		t.Fatalf("expected errStaleDelivery for superseded generation, got shown=%v err=%v", shown, err)
	}
	if w.contains("旧建议") {
		t.Fatal("stale suggestion reached the host")
	}
	shown, err = s.deliver("s1", 2, record{"type": "suggestion", "text": "新建议", "id": "new"})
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
		shown, err := s.deliver("s1", 1, record{"type": "suggestion", "text": "在写", "id": "w1"})
		delivered <- result{shown, err}
	}()
	<-w.entered
	prompted := make(chan struct{})
	second := testACPLine(t, record{"id": 3, "method": "session/prompt", "params": record{
		"sessionId": "s1", "prompt": []record{{"type": "text", "text": "second"}},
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
	if shown, err := s.deliver("s1", 0, record{"type": "suggestion", "text": "可达", "id": "a"}); err != nil || !shown {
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
	if shown, err := s.deliver("s1", 0, record{"type": "suggestion", "text": "不可达", "id": "b"}); err != nil || shown {
		t.Fatalf("delivery after host write failure: shown=%v err=%v", shown, err)
	}
	if w.contains("不可达") {
		t.Fatal("suggestion written after the host pipe failed")
	}
}

func TestLoadConfigTreatsEmptyFileAsEmptyObject(t *testing.T) {
	a := scratchApp(t)
	if err := os.WriteFile(a.path("config.json"), []byte(" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.updateConfig("lody_launchers", true); err != nil {
		t.Fatalf("updateConfig on empty config.json: %v", err)
	}
	cfg, err := a.loadConfig()
	if err != nil || string(cfg["lody_launchers"]) != "true" {
		t.Fatalf("cfg=%v err=%v", cfg, err)
	}
}

func TestEditHostHookRefusesConcurrentCreate(t *testing.T) {
	a := scratchApp(t)
	host := a.hostHooks()[3] // agy is the one host whose settings file install may create
	if host.source != "agy" {
		t.Fatalf("host order changed: %+v", host)
	}
	if err := os.MkdirAll(filepath.Dir(host.path), 0700); err != nil {
		t.Fatal(err)
	}
	external := "{\"external\": true}\n"
	beforeHookRename = func(path string) {
		_ = os.WriteFile(path, []byte(external), 0600)
	}
	t.Cleanup(func() { beforeHookRename = nil })
	_, err := a.editHostHook(host, "/bin/next-prompt", t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "created concurrently") {
		t.Fatalf("expected concurrent create error, got %v", err)
	}
	got, err := os.ReadFile(host.path)
	if err != nil || string(got) != external {
		t.Fatalf("concurrently created file was replaced: got=%q err=%v", got, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(host.path), ".next-prompt.tmp-*"))
	if len(leftovers) != 0 {
		t.Fatalf("staged files left behind: %v", leftovers)
	}
}

// A host that keeps stdout open but stops reading blocks a suggestion write; drain still returns.
func TestACPDrainBoundedWhileHostWriteBlocked(t *testing.T) {
	w := &gatedWriter{marker: "卡住", entered: make(chan struct{}), release: make(chan struct{})}
	s := newGatedACPProxy(t, w)
	t.Cleanup(func() { close(w.release) })
	go func() { _, _ = s.deliver("s1", 0, record{"type": "suggestion", "text": "卡住", "id": "x"}) }()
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
	if _, err := s.deliver("s1", 0, record{"type": "suggestion", "text": "x", "id": "x"}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("deliver err = %v", err)
	}
	if err := s.forwardAgent([]byte("{}\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("forwardAgent after a failed deliver = %v, want EPIPE", err)
	}
}

func paddingEvents(t *testing.T, size int, ts float64) []byte {
	t.Helper()
	var buf bytes.Buffer
	pad := strings.Repeat("x", 2000)
	for i := 0; buf.Len() < size; i++ {
		line, err := json.Marshal(record{"v": 1, "kind": "judge", "sid": fmt.Sprintf("other-%d", i), "ts": ts, "note": pad})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(line, '\n'))
	}
	return buf.Bytes()
}

// A newer prompt for the session stays visible to the stale check even when more than the
// bounded tail was logged after it.
func TestStaleCheckSeesPromptBeyondBoundedTail(t *testing.T) {
	a := scratchApp(t)
	t.Setenv("NEXT_PROMPT_MODEL", "stub")
	t.Setenv("NEXT_PROMPT_TOKEN", "test")
	t.Setenv("NEXT_PROMPT_DAILY_CAP", "400")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"stub","content":[{"type":"text","text":"<next>提交吧</next>"}],"stop_reason":"end_turn"}`)
	}))
	defer server.Close()
	t.Setenv("NEXT_PROMPT_BASE_URL", server.URL)
	cfg := a.config()
	now := timestamp(time.Now())
	stop, err := a.recordTurnEnd(record{"sid": "s1", "source": "claude", "assistant": "改好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.append(record{"v": 1, "kind": "prompt", "sid": "s1", "source": "claude", "ts": now + 1, "prompt": "下一句"}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(a.path("events.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	// Late prompts from other sessions carry their turn's start time, so the tail's first record can be
	// far older than this stop even though everything in it was appended later.
	if _, err := f.Write(paddingEvents(t, staleTail+100_000, now-3600)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	events, err := a.events(0)
	if err != nil {
		t.Fatal(err)
	}
	pred := events[len(events)-1]
	if pred["kind"] != "prediction" || pred["filter"] != "stale" {
		t.Fatalf("prediction not marked stale: %#v", pred)
	}
}

// Without a counter for today, predictions earlier than the bounded tail still count toward the cap.
func TestDailyCapCountsWholeDayWithoutCounter(t *testing.T) {
	a := scratchApp(t)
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
	now := timestamp(time.Now())
	var log bytes.Buffer
	for i := 0; i < 2; i++ {
		line, _ := json.Marshal(record{"v": 1, "kind": "prediction", "sid": "early", "ts": now, "text": "继续"})
		log.Write(append(line, '\n'))
	}
	// The tail's first record is older than midnight (a late prompt's start time), which must not be
	// taken as proof that the tail covers the whole day.
	log.Write(paddingEvents(t, eventTail+100_000, now-2*86400))
	if err := os.WriteFile(a.path("events.jsonl"), log.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := a.config()
	stop, err := a.recordTurnEnd(record{"sid": "late", "source": "claude", "assistant": "好了。", "ts": now}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.suggest(context.Background(), stop, cfg, nil, nil, deliveryHook, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("cap of 2 already used today, but %d model request(s) were made", got)
	}
	raw, err := os.ReadFile(a.path("daily_cap.json"))
	var saved struct {
		Day   string `json:"day"`
		Count int    `json:"count"`
	}
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Day != time.Now().Format("2006-01-02") || saved.Count != 2 {
		t.Fatalf("refusal did not record today's count: %s err=%v", raw, err)
	}
}
