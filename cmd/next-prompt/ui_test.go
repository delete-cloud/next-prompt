package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const uiTestToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type uiCall struct {
	args  []string
	stdin string
}

type stubCore struct {
	mu    sync.Mutex
	calls []uiCall
	reply func(args []string) coreResult
}

func (c *stubCore) run(args []string, stdin string, _ time.Duration) coreResult {
	c.mu.Lock()
	c.calls = append(c.calls, uiCall{append([]string(nil), args...), stdin})
	c.mu.Unlock()
	if c.reply != nil {
		return c.reply(args)
	}
	if len(args) > 0 && args[0] == "status" {
		return coreResult{Stdout: `{"version":"test","providers":[]}`}
	}
	return coreResult{Stdout: "ok"}
}

func newStubUI(reply func([]string) coreResult) (*uiServer, *stubCore) {
	core := &stubCore{reply: reply}
	return newUIServer(uiTestToken, 4321, core.run), core
}

func uiRequest(method, path, body string, mutate func(*http.Request)) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:4321"+path, strings.NewReader(body))
	r.Host = "127.0.0.1:4321"
	r.Header.Set(uiTokenHeader, uiTestToken)
	r.Header.Set("Content-Type", "application/json")
	if mutate != nil {
		mutate(r)
	}
	return r
}

func TestUIServerRejectsUntrustedRequests(t *testing.T) {
	cases := []struct {
		name   string
		method string
		body   string
		mutate func(*http.Request)
		want   int
	}{
		{"rebinding host", "POST", "{}", func(r *http.Request) { r.Host = "attacker.example:4321" }, http.StatusForbidden},
		{"other loopback port", "POST", "{}", func(r *http.Request) { r.Host = "127.0.0.1:9999" }, http.StatusForbidden},
		{"missing token", "POST", "{}", func(r *http.Request) { r.Header.Del(uiTokenHeader) }, http.StatusUnauthorized},
		{"wrong token", "POST", "{}", func(r *http.Request) { r.Header.Set(uiTokenHeader, strings.Repeat("f", 64)) }, http.StatusUnauthorized},
		{"foreign origin", "POST", "{}", func(r *http.Request) { r.Header.Set("Origin", "https://attacker.example") }, http.StatusForbidden},
		{"other port origin", "POST", "{}", func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:9999") }, http.StatusForbidden},
		{"cross-site fetch", "POST", "{}", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, http.StatusForbidden},
		{"simple form post", "POST", "{}", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType},
		{"GET api", "GET", "", nil, http.StatusMethodNotAllowed},
		{"unknown field", "POST", `{"bogus":1}`, nil, http.StatusBadRequest},
		{"oversized body", "POST", `{"x":"` + strings.Repeat("a", uiMaxBody) + `"}`, nil, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, core := newStubUI(nil)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, uiRequest(tc.method, "/api/settings", tc.body, tc.mutate))
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body)
			}
			if len(core.calls) != 0 {
				t.Fatalf("rejected request reached the CLI: %v", core.calls)
			}
			if tc.want != http.StatusBadRequest && s.connected.Load() {
				t.Fatal("unauthorized request counted as browser activity")
			}
		})
	}

	s, _ := newStubUI(nil)
	for _, origin := range []string{"", "http://127.0.0.1:4321", "http://localhost:4321"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/settings", "{}", func(r *http.Request) {
			r.Host = "localhost:4321"
			if origin != "" {
				r.Header.Set("Origin", origin)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}
		}))
		if w.Code != http.StatusOK {
			t.Fatalf("origin %q: status %d: %s", origin, w.Code, w.Body)
		}
	}
}

func TestUIServerServesOnlyEmbeddedAssetsWithCSP(t *testing.T) {
	s, _ := newStubUI(nil)
	for path, wantType := range map[string]string{"/": "text/html", "/app.js": "text/javascript", "/logic.js": "text/javascript", "/i18n.js": "text/javascript", "/app.css": "text/css"} {
		w := httptest.NewRecorder()
		r := uiRequest("GET", path, "", func(r *http.Request) { r.Header.Del(uiTokenHeader) })
		s.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), wantType) || w.Body.Len() == 0 {
			t.Fatalf("%s: status %d type %q len %d", path, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
			if !strings.Contains(csp, want) {
				t.Fatalf("%s: CSP %q missing %q", path, csp, want)
			}
		}
		if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: missing referrer/cache headers: %v", path, w.Header())
		}
	}
	for _, path := range []string{"/index.html", "/webui/app.js", "/ui.go", "/../ui.go", "/favicon.ico"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("GET", path, "", nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: status %d, want 404", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, uiRequest("POST", "/", "", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /: status %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, uiRequest("GET", "/", "", func(r *http.Request) { r.Host = "attacker.example" }))
	if w.Code != http.StatusForbidden {
		t.Fatalf("rebinding host GET /: status %d", w.Code)
	}
}

func TestUIBuildSaveArgsKeepsKeyOffArgv(t *testing.T) {
	yes := true
	args, stdin, key, err := buildSaveArgs(uiSaveInput{Provider: "custom", Model: " m1 ", BaseURL: "https://gw.example/v1", Protocol: "chat", APIKey: " sk-secret ", DualAuth: &yes, SkipProbe: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"setup", "--provider", "custom", "--model", "m1", "--protocol", "chat", "--base-url", "https://gw.example/v1", "--dual-auth=true", "--api-key-stdin", "--no-probe"}
	if !slices.Equal(args, want) || stdin != "sk-secret\n" || key != "sk-secret" {
		t.Fatalf("args %q stdin %q key %q", args, stdin, key)
	}
	if strings.Contains(strings.Join(args, " "), "sk-secret") {
		t.Fatal("API key leaked into argv")
	}
	args, stdin, _, err = buildSaveArgs(uiSaveInput{Provider: "openai", Model: "gpt", ClearAPIKey: true, DualAuth: &yes})
	if err != nil || stdin != "" || !slices.Equal(args, []string{"setup", "--provider", "openai", "--model", "gpt", "--clear-api-key"}) {
		t.Fatalf("clear: args %q stdin %q err %v", args, stdin, err)
	}
	for name, in := range map[string]uiSaveInput{
		"unknown provider": {Provider: "evil", Model: "m"},
		"empty model":      {Provider: "openai", Model: "  "},
		"multiline model":  {Provider: "openai", Model: "a\nb"},
		"multiline url":    {Provider: "openai", Model: "m", BaseURL: "https://a\nb"},
		"bad protocol":     {Provider: "openai", Model: "m", Protocol: "grpc"},
		"key and clear":    {Provider: "openai", Model: "m", APIKey: "k", ClearAPIKey: true},
		"multiline key":    {Provider: "openai", Model: "m", APIKey: "a\nb"},
		"flag injection":   {Provider: "--force", Model: "m"},
	} {
		if _, _, _, err := buildSaveArgs(in); err == nil {
			t.Errorf("%s: accepted %+v", name, in)
		}
	}
}

func TestUISaveRedactsKeyAndExplainsOriginChange(t *testing.T) {
	const secret = "sk-very-secret-value"
	s, core := newStubUI(func(args []string) coreResult {
		if args[0] == "setup" {
			return coreResult{Code: 1, Stderr: "probe failed: 401 for key " + secret}
		}
		return coreResult{Stdout: `{"providers":[]}`}
	})
	res := s.save(uiSaveInput{Provider: "openai", Model: "gpt", APIKey: secret})
	if res.OK || strings.Contains(res.Message, secret) || !strings.Contains(res.Message, "[redacted]") {
		t.Fatalf("message %q", res.Message)
	}
	if core.calls[0].stdin != secret+"\n" || slices.Contains(core.calls[0].args, secret) {
		t.Fatalf("setup call %+v", core.calls[0])
	}

	s, _ = newStubUI(func(args []string) coreResult {
		if args[0] == "setup" {
			return coreResult{Code: 1, Stderr: "next-prompt: base URL origin changed; pass --api-key"}
		}
		return coreResult{Stdout: `{}`}
	})
	if res := s.save(uiSaveInput{Provider: "openai", Model: "gpt"}); !strings.Contains(res.Message, "Clear saved API key") {
		t.Fatalf("origin change message %q", res.Message)
	}

	s, _ = newStubUI(func(args []string) coreResult {
		if args[0] == "setup" {
			return coreResult{Stdout: "saved\nProbe OK: 312ms\n"}
		}
		return coreResult{Stdout: `{}`}
	})
	if res := s.save(uiSaveInput{Provider: "openai", Model: "gpt"}); !res.OK || res.Message != "Saved (Probe OK: 312ms)" {
		t.Fatalf("success message %+v", res)
	}
}

func TestUISettingsAndModelsParseCLIOutput(t *testing.T) {
	s, _ := newStubUI(func(args []string) coreResult { return coreResult{Stdout: "not json"} })
	if got := s.settings(); got.State != "error" || string(got.Status) != "null" {
		t.Fatalf("bad status JSON: %+v", got)
	}
	s, _ = newStubUI(func(args []string) coreResult { return coreResult{TimedOut: true, Code: -1} })
	if got := s.settings(); got.State != "error" || !strings.Contains(got.Error, "Timed out") {
		t.Fatalf("timeout: %+v", got)
	}

	var many []string
	for i := 0; i < uiMaxListedModels+20; i++ {
		many = append(many, `{"id":"p:m`+strconv.Itoa(i)+`","display_id":"m`+strconv.Itoa(i)+`","display_name":"M"}`)
	}
	s, core := newStubUI(func(args []string) coreResult {
		return coreResult{Stdout: `{"models":[` + strings.Join(many, ",") + `]}`}
	})
	out := s.models("openai")
	if out["ok"] != true || len(out["models"].([]uiModelChoice)) != uiMaxListedModels {
		t.Fatalf("models: ok=%v len=%d", out["ok"], len(out["models"].([]uiModelChoice)))
	}
	if want := []string{"models", "--provider", "openai", "--all", "--json"}; !slices.Equal(core.calls[0].args, want) {
		t.Fatalf("models args %q", core.calls[0].args)
	}
	if out := s.models("--all"); out["ok"] != false {
		t.Fatal("models accepted a flag as provider")
	}
	if out := s.nativeClaude("everything"); out.OK {
		t.Fatal("native accepted an unknown policy")
	}
	if out := s.probe("a\nb"); out["ok"] != false {
		t.Fatal("probe accepted a multiline model")
	}
	core.calls = nil
	s.probe("--runs=99")
	if want := []string{"probe", "--runs", "1", "--", "--runs=99"}; !slices.Equal(core.calls[0].args, want) {
		t.Fatalf("probe args %q", core.calls[0].args)
	}
}

func TestUIExitReason(t *testing.T) {
	s, _ := newStubUI(nil)
	start := s.started
	if r := s.exitReason(start.Add(uiIdleBeforeConnect - time.Second)); r != "" {
		t.Fatalf("exited before the connect window: %q", r)
	}
	if r := s.exitReason(start.Add(uiIdleBeforeConnect + time.Second)); r == "" {
		t.Fatal("never exits without a browser")
	}

	s, _ = newStubUI(nil)
	s.touch()
	last := time.Unix(0, s.lastSeen.Load())
	if r := s.exitReason(last.Add(uiIdleAfterConnect - time.Second)); r != "" {
		t.Fatalf("exited while the page was active: %q", r)
	}
	if r := s.exitReason(last.Add(uiIdleAfterConnect + time.Second)); r == "" {
		t.Fatal("never exits after the page goes idle")
	}

	// A closed page exits after the grace period unless a reload or another tab checks in.
	s.byeAt.Store(s.lastSeen.Load())
	bye := time.Unix(0, s.byeAt.Load())
	if r := s.exitReason(bye.Add(uiByeGrace - time.Second)); r != "" {
		t.Fatalf("exited inside the reload grace: %q", r)
	}
	if r := s.exitReason(bye.Add(uiByeGrace + time.Second)); !strings.Contains(r, "closed") {
		t.Fatalf("after bye: %q", r)
	}
	s.lastSeen.Store(s.byeAt.Load() + 1)
	if r := s.exitReason(bye.Add(uiByeGrace + time.Second)); r != "" {
		t.Fatalf("reload did not cancel the bye: %q", r)
	}
}

func TestUIChildEnvAndBrowserCommand(t *testing.T) {
	got := uiChildEnv([]string{"PATH=/bin", "NEXT_PROMPT_SHIM=1", "np_shadow_shim=1", "NEXT_PROMPT_HOME=/d"})
	if !slices.Equal(got, []string{"PATH=/bin", "NEXT_PROMPT_HOME=/d"}) {
		t.Fatalf("child env %q", got)
	}
	for goos, want := range map[string]string{"darwin": "open", "windows": "rundll32", "linux": "xdg-open", "freebsd": "xdg-open"} {
		name, args := browserCommand(goos, "http://127.0.0.1:1/#token=x")
		if name != want || args[len(args)-1] != "http://127.0.0.1:1/#token=x" {
			t.Errorf("%s: %s %q", goos, name, args)
		}
	}
}

// TestUIEndToEndSavesKeyWithoutEchoingIt drives the real binary: start `ui`, save a custom
// endpoint with a key and live probe, and check the key reached config.json but never the page.
func TestUIEndToEndSavesKeyWithoutEchoingIt(t *testing.T) {
	s := newE2ESandbox(t, "继续")
	const secret = "sk-ui-e2e-secret-value"
	var authorized sync.Map
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		authorized.Store(r.Method+" "+r.URL.Path, true)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "fast-chat"}, {"id": "slow-chat"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "fast-chat",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "<next>继续</next>"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 4},
		})
	}))
	t.Cleanup(gateway.Close)
	cmd := exec.Command(s.binary, "ui", "--no-open")
	cmd.Env = s.env("NEXT_PROMPT_BASE_URL=", "NEXT_PROMPT_TOKEN=", "NEXT_PROMPT_MODEL=")
	cmd.Dir = s.data
	e2eConfigureProcessTree(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e2eKillProcessTree(cmd)
		_ = cmd.Wait()
	})

	urlRE := regexp.MustCompile(`http://127\.0\.0\.1:(\d+)/#token=([0-9a-f]{64})`)
	lines := make(chan string, 8)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	var base, token string
	deadline := time.After(15 * time.Second)
	for base == "" {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("ui exited before printing its URL")
			}
			if m := urlRE.FindStringSubmatch(line); m != nil {
				base, token = "http://127.0.0.1:"+m[1], m[2]
			}
		case <-deadline:
			t.Fatal("timed out waiting for the ui URL")
		}
	}
	go func() {
		for range lines {
		}
	}()

	call := func(path string, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", base+"/api/"+path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(uiTokenHeader, token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}

	code, body := call("save", map[string]any{
		"provider": "custom", "model": "fast-chat:nothink", "baseUrl": gateway.URL, "protocol": "chat", "apiKey": secret,
	})
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, "Probe OK") {
		t.Fatalf("save: %d %s", code, body)
	}
	if strings.Contains(body, secret) {
		t.Fatal("save response echoed the API key")
	}
	var saved struct {
		Settings struct {
			Status struct {
				Models    []string `json:"models"`
				Providers []struct {
					ID          string `json:"id"`
					KeySource   string `json:"key_source"`
					HasSavedKey bool   `json:"has_saved_key"`
				} `json:"providers"`
			} `json:"status"`
		} `json:"settings"`
	}
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved.Settings.Status.Models, []string{"custom:fast-chat:nothink"}) {
		t.Fatalf("models %q", saved.Settings.Status.Models)
	}
	foundCustom := false
	for _, p := range saved.Settings.Status.Providers {
		if p.ID == "custom" {
			foundCustom = p.HasSavedKey && p.KeySource == "config"
		}
	}
	if !foundCustom {
		t.Fatalf("custom provider not reported with a saved key: %s", body)
	}
	cfg, err := os.ReadFile(filepath.Join(s.data, "config.json"))
	if err != nil || !strings.Contains(string(cfg), secret) {
		t.Fatalf("config.json does not hold the key: %v", err)
	}
	if code, body := call("settings", map[string]any{}); code != http.StatusOK || strings.Contains(body, secret) {
		t.Fatalf("settings: %d leaked=%v", code, strings.Contains(body, secret))
	}
	if code, body := call("probe", map[string]any{}); code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("probe: %d %s", code, body)
	}
	if _, ok := authorized.Load("POST /v1/chat/completions"); !ok {
		t.Fatal("gateway never saw an authenticated completion request")
	}
	code, body = call("models", map[string]any{"provider": "custom"})
	if code != http.StatusOK || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, "slow-chat") {
		t.Fatalf("models: %d %s", code, body)
	}
}

func TestUIUpdateAndRefreshEndpoints(t *testing.T) {
	// Auth, method, origin, and unknown-field guards apply to all new endpoints.
	for _, path := range []string{"/api/update/check", "/api/update/apply", "/api/refresh"} {
		t.Run("guards "+path, func(t *testing.T) {
			s, core := newStubUI(nil)
			for _, tc := range []struct {
				name   string
				method string
				body   string
				mutate func(*http.Request)
				want   int
			}{
				{"missing token", "POST", "{}", func(r *http.Request) { r.Header.Del(uiTokenHeader) }, http.StatusUnauthorized},
				{"GET rejected", "GET", "", nil, http.StatusMethodNotAllowed},
				{"foreign origin", "POST", "{}", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
				{"unknown field", "POST", `{"extra":true}`, nil, http.StatusBadRequest},
			} {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, uiRequest(tc.method, path, tc.body, tc.mutate))
				if w.Code != tc.want {
					t.Fatalf("%s %s: status %d, want %d: %s", tc.name, path, w.Code, tc.want, w.Body)
				}
			}
			if len(core.calls) != 0 {
				t.Fatalf("guarded requests reached CLI: %v", core.calls)
			}
		})
	}

	t.Run("settings passes through drift statuses", func(t *testing.T) {
		s, _ := newStubUI(func(args []string) coreResult {
			return coreResult{Stdout: `{"version":"0.2.8","runtime_status":"outdated","herdr_status":"incomplete","providers":[]}`}
		})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/settings", "{}", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		var resp struct {
			State  string `json:"state"`
			Status struct {
				RuntimeStatus string `json:"runtime_status"`
				HerdrStatus   string `json:"herdr_status"`
			} `json:"status"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.State != "ready" || resp.Status.RuntimeStatus != "outdated" || resp.Status.HerdrStatus != "incomplete" {
			t.Fatalf("unexpected settings response: %+v", resp)
		}
	})

	t.Run("update check success and failures", func(t *testing.T) {
		const payload = `{"current":"v0.2.8","current_raw":"0.2.8","latest":"v0.3.0","status":"update_available","install_origin":"homebrew","can_self_update":false,"upgrade_command":"brew upgrade --cask delete-cloud/tap/next-prompt && next-prompt install --refresh","release_url":"https://github.com/delete-cloud/next-prompt/releases/tag/v0.3.0","runtime_status":"outdated"}`
		s, core := newStubUI(func(args []string) coreResult {
			return coreResult{Stdout: payload}
		})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/update/check", "{}", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if len(core.calls) != 1 || !slices.Equal(core.calls[0].args, []string{"update", "--check", "--json"}) {
			t.Fatalf("unexpected calls: %+v", core.calls)
		}
		var resp struct {
			OK     bool              `json:"ok"`
			Error  string            `json:"error"`
			Update updateCheckResult `json:"update"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK || resp.Update.Status != "update_available" || resp.Update.CanSelfUpdate || resp.Update.InstallOrigin != installOriginHomebrew || resp.Update.RuntimeStatus != "outdated" {
			t.Fatalf("unexpected update check response: %+v", resp)
		}

		// CLI error propagates cleanly.
		s, _ = newStubUI(func(args []string) coreResult {
			return coreResult{Code: 1, Stderr: "network unreachable"}
		})
		w = httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/update/check", "{}", nil))
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.OK || !strings.Contains(resp.Error, "network unreachable") {
			t.Fatalf("expected error propagation, got: %+v", resp)
		}

		// Malformed JSON fails fast.
		s, _ = newStubUI(func(args []string) coreResult {
			return coreResult{Stdout: "not-json"}
		})
		w = httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/update/check", "{}", nil))
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.OK || !strings.Contains(resp.Error, "unexpected update check response") {
			t.Fatalf("expected parse error, got: %+v", resp)
		}
	})

	t.Run("update apply success and error", func(t *testing.T) {
		s, core := newStubUI(func(args []string) coreResult {
			if args[0] == "update" {
				return coreResult{Stdout: `{"updated":true,"previous":"v0.2.8","current":"v0.3.0","install_origin":"standalone","executable_path":"/usr/local/bin/next-prompt","refresh_output":"refreshed runtime","restart_note":"Reload Paseo plugin or restart T3 / Herdr if active."}`}
			}
			return coreResult{Stdout: `{"version":"0.3.0","providers":[]}`}
		})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/update/apply", "{}", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if len(core.calls) != 2 || !slices.Equal(core.calls[0].args, []string{"update", "--apply", "--json"}) || !slices.Equal(core.calls[1].args, []string{"status", "--json"}) {
			t.Fatalf("unexpected calls: %+v", core.calls)
		}
		var resp struct {
			OK       bool              `json:"ok"`
			Error    string            `json:"error"`
			Result   updateApplyResult `json:"result"`
			Settings struct {
				State  string `json:"state"`
				Status struct {
					Version string `json:"version"`
				} `json:"status"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK || !resp.Result.Updated || resp.Result.Previous != "v0.2.8" || resp.Result.Current != "v0.3.0" || resp.Settings.Status.Version != "0.3.0" {
			t.Fatalf("unexpected apply response: %+v", resp)
		}

		// Failed apply returns error and refreshed settings.
		s, _ = newStubUI(func(args []string) coreResult {
			if args[0] == "update" {
				return coreResult{Code: 1, Stderr: "self-update is only supported for standalone binaries"}
			}
			return coreResult{Stdout: `{"version":"0.2.8","providers":[]}`}
		})
		w = httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/update/apply", "{}", nil))
		resp = struct {
			OK       bool              `json:"ok"`
			Error    string            `json:"error"`
			Result   updateApplyResult `json:"result"`
			Settings struct {
				State  string `json:"state"`
				Status struct {
					Version string `json:"version"`
				} `json:"status"`
			} `json:"settings"`
		}{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.OK || !strings.Contains(resp.Error, "standalone binaries") || resp.Settings.State != "ready" {
			t.Fatalf("unexpected failed apply response: %+v", resp)
		}
	})

	t.Run("refresh success and error", func(t *testing.T) {
		s, core := newStubUI(func(args []string) coreResult {
			if args[0] == "install" {
				return coreResult{Stdout: "Refreshed runtime assets."}
			}
			return coreResult{Stdout: `{"version":"0.2.8","providers":[]}`}
		})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/refresh", "{}", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if len(core.calls) != 2 || !slices.Equal(core.calls[0].args, []string{"install", "--refresh"}) || !slices.Equal(core.calls[1].args, []string{"status", "--json"}) {
			t.Fatalf("unexpected calls: %+v", core.calls)
		}
		var resp struct {
			OK       bool       `json:"ok"`
			Output   string     `json:"output"`
			Error    string     `json:"error"`
			Settings uiSettings `json:"settings"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK || resp.Output != "Refreshed runtime assets." || resp.Settings.State != "ready" {
			t.Fatalf("unexpected refresh response: %+v", resp)
		}

		// CLI error propagates.
		s, _ = newStubUI(func(args []string) coreResult {
			if args[0] == "install" {
				return coreResult{Code: 1, Stderr: "permission denied"}
			}
			return coreResult{Stdout: `{"version":"0.2.8","providers":[]}`}
		})
		w = httptest.NewRecorder()
		s.ServeHTTP(w, uiRequest("POST", "/api/refresh", "{}", nil))
		resp = struct {
			OK       bool       `json:"ok"`
			Output   string     `json:"output"`
			Error    string     `json:"error"`
			Settings uiSettings `json:"settings"`
		}{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.OK || !strings.Contains(resp.Error, "permission denied") || resp.Settings.State != "ready" {
			t.Fatalf("unexpected failed refresh response: %+v", resp)
		}
	})

	t.Run("mutating update apply and refresh are serialized", func(t *testing.T) {
		var mu sync.Mutex
		inFlight := 0
		maxInFlight := 0
		entered := make(chan struct{}, 2)
		release := make(chan struct{})

		s, _ := newStubUI(func(args []string) coreResult {
			if args[0] == "update" || args[0] == "install" {
				mu.Lock()
				inFlight++
				if inFlight > maxInFlight {
					maxInFlight = inFlight
				}
				mu.Unlock()
				entered <- struct{}{}
				<-release
				mu.Lock()
				inFlight--
				mu.Unlock()
				if args[0] == "update" {
					return coreResult{Stdout: `{"updated":true,"previous":"v0.2.8","current":"v0.3.0","install_origin":"standalone"}`}
				}
				return coreResult{Stdout: "refreshed"}
			}
			return coreResult{Stdout: `{"version":"0.3.0","providers":[]}`}
		})

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.ServeHTTP(w, uiRequest("POST", "/api/update/apply", "{}", nil))
		}()
		<-entered
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.ServeHTTP(w, uiRequest("POST", "/api/refresh", "{}", nil))
		}()
		// Give the second goroutine a moment to hit writeMu before releasing the first.
		time.Sleep(25 * time.Millisecond)
		close(release)
		wg.Wait()
		if maxInFlight != 1 {
			t.Fatalf("expected mutating commands to be serialized (maxInFlight=1), got %d", maxInFlight)
		}
	})
}
