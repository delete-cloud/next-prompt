package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

// The browser UI is a thin client over the same CLI contract the Paseo settings
// panel uses (status --json, setup --api-key-stdin, models --json, probe, native).
// Running this binary as a child keeps every credential path identical to the CLI:
// keys travel over stdin only and are never echoed back to the page.

//go:embed webui/index.html webui/app.css webui/app.js webui/logic.js webui/i18n.js
var webUIFS embed.FS

var webUIFiles = map[string]struct{ name, contentType string }{
	"/":         {"webui/index.html", "text/html; charset=utf-8"},
	"/app.css":  {"webui/app.css", "text/css; charset=utf-8"},
	"/app.js":   {"webui/app.js", "text/javascript; charset=utf-8"},
	"/logic.js": {"webui/logic.js", "text/javascript; charset=utf-8"},
	"/i18n.js":  {"webui/i18n.js", "text/javascript; charset=utf-8"},
}

const (
	uiTokenHeader     = "X-Next-Prompt-Token"
	uiMaxBody         = 64 << 10
	uiMaxOutput       = 1 << 20
	uiMaxListedModels = 500
	// The page sends a heartbeat every 20s; hidden tabs may be throttled to one timer per minute.
	uiIdleBeforeConnect = 10 * time.Minute
	uiIdleAfterConnect  = 3 * time.Minute
	// After the page reports it was closed, wait long enough for a reload or another tab to check in.
	uiByeGrace = 30 * time.Second
	// Keep outer subprocess and HTTP write timeouts comfortably above updateApplyTotalBudget (75s).
	uiUpdateApplyTimeout = 110 * time.Second
	uiHTTPWriteTimeout   = 135 * time.Second
)

var (
	uiProtocols      = []string{"chat", "messages", "responses", "gemini"}
	uiClaudePolicies = []string{"default", "override", "shadow", "respect"}
	uiBaseURLChanged = regexp.MustCompile(`(?i)base URL origin changed;`)
	uiProbeOKLine    = regexp.MustCompile(`(?i)^Probe OK`)
)

func uiCommand(f *flag.FlagSet) invocation {
	port := f.Int("port", 0, "listen on this 127.0.0.1 port (0 picks a free port; use the same fixed port on both ends of ssh -L)")
	noOpen := f.Bool("no-open", false, "print the URL without launching a browser")
	return invocation{validate: func([]string) error {
		if *port < 0 || *port > 65535 {
			return fmt.Errorf("--port must be between 0 and 65535, got %d", *port)
		}
		return nil
	}, run: func(store.App, []string) (int, error) {
		return 0, runUI(*port, *noOpen, os.Stdout)
	}}
}

type coreResult struct {
	Code     int
	Stdout   string
	Stderr   string
	TimedOut bool
	Err      string
}

type coreRunner func(args []string, stdin string, timeout time.Duration) coreResult

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }

func execCoreRunner(exe string, env []string) coreRunner {
	return func(args []string, stdin string, timeout time.Duration) coreResult {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		stdout := &cappedBuffer{max: uiMaxOutput}
		stderr := &cappedBuffer{max: uiMaxOutput}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		cmd.WaitDelay = 2 * time.Second
		err := cmd.Run()
		res := coreResult{Stdout: stdout.String(), Stderr: stderr.String()}
		var exitErr *exec.ExitError
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			res.Code, res.TimedOut = -1, true
		case errors.As(err, &exitErr):
			res.Code = exitErr.ExitCode()
		case err != nil:
			res.Code, res.Err = -1, err.Error()
		}
		return res
	}
}

// uiChildEnv drops the shim recursion guards so child commands behave like a direct CLI call.
func uiChildEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(name, "NEXT_PROMPT_SHIM") || strings.EqualFold(name, "NP_SHADOW_SHIM") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

type uiServer struct {
	token string
	port  int
	run   coreRunner
	// Serialize configuration writes so overlapping saves cannot interleave.
	writeMu   sync.Mutex
	started   time.Time
	lastSeen  atomic.Int64
	connected atomic.Bool
	byeAt     atomic.Int64
}

func newUIServer(token string, port int, run coreRunner) *uiServer {
	s := &uiServer{token: token, port: port, run: run, started: time.Now()}
	s.lastSeen.Store(s.started.UnixNano())
	return s
}

func (s *uiServer) allowedHost(host string) bool {
	p := strconv.Itoa(s.port)
	return host == "127.0.0.1:"+p || strings.EqualFold(host, "localhost:"+p)
}

func (s *uiServer) allowedOrigin(origin string) bool {
	p := strconv.Itoa(s.port)
	return origin == "http://127.0.0.1:"+p || strings.EqualFold(origin, "http://localhost:"+p)
}

func uiSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
}

func (s *uiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	uiSecurityHeaders(w.Header())
	// Reject DNS-rebinding requests whose Host names anything but this loopback listener.
	if !s.allowedHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		s.serveAPI(w, r)
		return
	}
	file, ok := webUIFiles[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := webUIFS.ReadFile(file.name)
	if err != nil {
		http.Error(w, "missing asset", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", file.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

func (s *uiServer) authorize(r *http.Request) (int, string) {
	if r.Method != http.MethodPost {
		return http.StatusMethodNotAllowed, "method not allowed"
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.allowedOrigin(origin) {
		return http.StatusForbidden, "forbidden origin"
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return http.StatusForbidden, "cross-site request"
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(uiTokenHeader)), []byte(s.token)) != 1 {
		return http.StatusUnauthorized, "missing or invalid session token; reopen the URL printed by next-prompt ui"
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return http.StatusUnsupportedMediaType, "expected application/json"
	}
	return 0, ""
}

func (s *uiServer) touch() {
	s.lastSeen.Store(time.Now().UnixNano())
	s.connected.Store(true)
}

func (s *uiServer) serveAPI(w http.ResponseWriter, r *http.Request) {
	if code, msg := s.authorize(r); code != 0 {
		writeUIJSON(w, code, map[string]any{"ok": false, "error": msg})
		return
	}
	s.touch()
	body := http.MaxBytesReader(w, r.Body, uiMaxBody)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	decode := func(v any) bool {
		if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
			writeUIJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request: " + err.Error()})
			return false
		}
		return true
	}
	switch r.URL.Path {
	case "/api/settings":
		var in struct{}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.settings())
		}
	case "/api/heartbeat":
		var in struct{}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
	case "/api/bye":
		var in struct{}
		if decode(&in) {
			s.byeAt.Store(time.Now().UnixNano())
			writeUIJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
	case "/api/toggle":
		var in struct {
			Enabled bool `json:"enabled"`
		}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.toggle(in.Enabled))
		}
	case "/api/save":
		var in uiSaveInput
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.save(in))
		}
	case "/api/probe":
		var in struct {
			Model string `json:"model"`
		}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.probe(in.Model))
		}
	case "/api/native-claude":
		var in struct {
			Policy string `json:"policy"`
		}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.nativeClaude(in.Policy))
		}
	case "/api/models":
		var in struct {
			Provider string `json:"provider"`
		}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.models(in.Provider))
		}
	case "/api/update/check":
		var in struct{}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.updateCheck())
		}
	case "/api/update/apply":
		var in struct{}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.updateApply())
		}
	case "/api/refresh":
		var in struct{}
		if decode(&in) {
			writeUIJSON(w, http.StatusOK, s.refreshIntegrations())
		}
	default:
		writeUIJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown endpoint"})
	}
}

func writeUIJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (r coreResult) failed() bool { return r.TimedOut || r.Err != "" || r.Code != 0 }

func (r coreResult) failure(timeoutMsg string) string {
	if r.TimedOut {
		return timeoutMsg
	}
	return firstNonEmpty(r.Stderr, r.Stdout, r.Err, fmt.Sprintf("command exited with code %d", r.Code))
}

func redactSecret(text, secret string) string {
	if s := strings.TrimSpace(secret); s != "" {
		return strings.ReplaceAll(text, s, "[redacted]")
	}
	return text
}

func singleLine(s string) bool { return !strings.ContainsAny(s, "\r\n\x00") }

type uiSettings struct {
	State  string          `json:"state"`
	Error  string          `json:"error"`
	Status json.RawMessage `json:"status"`
}

func (s *uiServer) settings() uiSettings {
	res := s.run([]string{"status", "--json"}, "", 10*time.Second)
	if res.failed() {
		return uiSettings{State: "error", Error: res.failure("Timed out waiting for next-prompt status."), Status: json.RawMessage("null")}
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Stdout), &probe); err != nil || probe == nil {
		return uiSettings{State: "error", Error: "could not parse next-prompt status JSON", Status: json.RawMessage("null")}
	}
	return uiSettings{State: "ready", Status: json.RawMessage(strings.TrimSpace(res.Stdout))}
}

type uiResult struct {
	OK       bool       `json:"ok"`
	Message  string     `json:"message"`
	Settings uiSettings `json:"settings"`
}

func (s *uiServer) mutate(args []string, stdin string, timeout time.Duration) (coreResult, uiSettings) {
	s.writeMu.Lock()
	res := s.run(args, stdin, timeout)
	s.writeMu.Unlock()
	return res, s.settings()
}

func (s *uiServer) toggle(enabled bool) uiResult {
	cmd, fallback := "off", "paused"
	if enabled {
		cmd, fallback = "on", "enabled"
	}
	res, settings := s.mutate([]string{cmd}, "", 10*time.Second)
	if res.failed() {
		return uiResult{Message: res.failure("Timed out toggling next-prompt."), Settings: settings}
	}
	return uiResult{OK: true, Message: firstNonEmpty(res.Stdout, res.Stderr, fallback), Settings: settings}
}

type uiSaveInput struct {
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	BaseURL     string `json:"baseUrl"`
	Protocol    string `json:"protocol"`
	APIKey      string `json:"apiKey"`
	ClearAPIKey bool   `json:"clearApiKey"`
	DualAuth    *bool  `json:"dualAuth"`
	SkipProbe   bool   `json:"skipProbe"`
}

// buildSaveArgs validates browser input and returns setup arguments plus the stdin payload.
func buildSaveArgs(in uiSaveInput) (args []string, stdin, apiKey string, err error) {
	if !slices.Contains(setupProviderOrder, in.Provider) {
		return nil, "", "", fmt.Errorf("unknown provider %q", in.Provider)
	}
	model := strings.TrimSpace(in.Model)
	if model == "" {
		return nil, "", "", errors.New("Model ID is required (for example: deepseek-chat, gpt-4o-mini, or deepseek/deepseek-flash:nothink).")
	}
	if !singleLine(model) {
		return nil, "", "", errors.New("Model ID must be a single line.")
	}
	baseURL := strings.TrimSpace(in.BaseURL)
	if !singleLine(baseURL) {
		return nil, "", "", errors.New("Base URL must be a single line.")
	}
	if in.Protocol != "" && !slices.Contains(uiProtocols, in.Protocol) {
		return nil, "", "", fmt.Errorf("unknown protocol %q", in.Protocol)
	}
	apiKey = strings.TrimSpace(in.APIKey)
	if apiKey != "" && in.ClearAPIKey {
		return nil, "", "", errors.New("Cannot provide a new API key and clear the saved API key at the same time.")
	}
	if !singleLine(apiKey) {
		return nil, "", "", errors.New("API key must be a single line without line breaks.")
	}
	args = []string{"setup", "--provider", in.Provider, "--model", model}
	if in.Protocol != "" {
		args = append(args, "--protocol", in.Protocol)
	}
	if baseURL != "" {
		args = append(args, "--base-url", baseURL)
	}
	if in.Provider == "custom" && in.DualAuth != nil {
		args = append(args, "--dual-auth="+strconv.FormatBool(*in.DualAuth))
	}
	switch {
	case in.ClearAPIKey:
		args = append(args, "--clear-api-key")
	case apiKey != "":
		// Credentials only travel over stdin so they never appear in argv or process listings.
		args = append(args, "--api-key-stdin")
		stdin = apiKey + "\n"
	}
	if in.SkipProbe {
		args = append(args, "--no-probe")
	}
	return args, stdin, apiKey, nil
}

func (s *uiServer) save(in uiSaveInput) uiResult {
	args, stdin, apiKey, err := buildSaveArgs(in)
	if err != nil {
		return uiResult{Message: redactSecret(err.Error(), in.APIKey), Settings: s.settings()}
	}
	timeout := 35 * time.Second
	if in.SkipProbe {
		timeout = 10 * time.Second
	}
	res, settings := s.mutate(args, stdin, timeout)
	if res.failed() {
		msg := res.failure("Timed out waiting for the model probe. Check the Base URL, API key and model ID, or save without testing.")
		if uiBaseURLChanged.MatchString(msg) {
			msg = `Base URL changed to a different host. Enter an API key for the new host, or tick "Clear saved API key".`
		}
		return uiResult{Message: redactSecret(msg, apiKey), Settings: settings}
	}
	summary := "Configuration saved."
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); uiProbeOKLine.MatchString(line) {
			summary = "Saved (" + line + ")"
			break
		}
	}
	return uiResult{OK: true, Message: redactSecret(summary, apiKey), Settings: settings}
}

func (s *uiServer) probe(model string) map[string]any {
	model = strings.TrimSpace(model)
	if !singleLine(model) {
		return map[string]any{"ok": false, "output": "Model ID must be a single line."}
	}
	args := []string{"probe", "--runs", "1"}
	if model != "" {
		args = append(args, "--", model)
	}
	res := s.run(args, "", 55*time.Second)
	if res.TimedOut {
		return map[string]any{"ok": false, "output": "Probe timed out after 55s."}
	}
	fallback := "Probe succeeded."
	if res.failed() {
		fallback = fmt.Sprintf("Probe failed (exit %d).", res.Code)
	}
	return map[string]any{"ok": !res.failed(), "output": firstNonEmpty(res.Stdout, res.Stderr, res.Err, fallback)}
}

func (s *uiServer) nativeClaude(policy string) uiResult {
	if !slices.Contains(uiClaudePolicies, policy) {
		return uiResult{Message: fmt.Sprintf("unknown policy %q", policy), Settings: s.settings()}
	}
	res, settings := s.mutate([]string{"native", "claude", policy}, "", 10*time.Second)
	if res.failed() {
		return uiResult{Message: res.failure("Timed out updating the native policy."), Settings: settings}
	}
	return uiResult{OK: true, Message: firstNonEmpty(res.Stdout, res.Stderr, "Claude policy set to "+policy+"."), Settings: settings}
}

type uiModelChoice struct {
	ID          string `json:"id"`
	DisplayID   string `json:"display_id"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role,omitempty"`
	Redacted    bool   `json:"redacted,omitempty"`
}

func (s *uiServer) models(provider string) map[string]any {
	fail := func(msg string) map[string]any {
		return map[string]any{"ok": false, "error": msg, "models": []uiModelChoice{}}
	}
	if !slices.Contains(setupProviderOrder, provider) {
		return fail(fmt.Sprintf("unknown provider %q", provider))
	}
	res := s.run([]string{"models", "--provider", provider, "--all", "--json"}, "", 20*time.Second)
	if res.failed() {
		return fail(res.failure("Timed out fetching models from the provider."))
	}
	var parsed struct {
		Models []uiModelChoice `json:"models"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &parsed); err != nil || parsed.Models == nil {
		return fail("unexpected models response format")
	}
	if len(parsed.Models) > uiMaxListedModels {
		parsed.Models = parsed.Models[:uiMaxListedModels]
	}
	return map[string]any{"ok": true, "error": "", "models": parsed.Models}
}

func (s *uiServer) updateCheck() map[string]any {
	res := s.run([]string{"update", "--check", "--json"}, "", 15*time.Second)
	if res.failed() {
		return map[string]any{"ok": false, "error": res.failure("Timed out checking for updates.")}
	}
	var parsed updateCheckResult
	if err := json.Unmarshal([]byte(res.Stdout), &parsed); err != nil || parsed.Status == "" {
		return map[string]any{"ok": false, "error": "unexpected update check response format"}
	}
	return map[string]any{"ok": true, "update": json.RawMessage(strings.TrimSpace(res.Stdout))}
}

func (s *uiServer) updateApply() map[string]any {
	res, settings := s.mutate([]string{"update", "--apply", "--json"}, "", uiUpdateApplyTimeout)
	if res.failed() {
		return map[string]any{"ok": false, "error": res.failure("Timed out applying update."), "settings": settings}
	}
	var parsed updateApplyResult
	if err := json.Unmarshal([]byte(res.Stdout), &parsed); err != nil || (parsed.Current == "" && parsed.Previous == "") {
		return map[string]any{"ok": false, "error": "unexpected update apply response format", "settings": settings}
	}
	return map[string]any{"ok": true, "result": json.RawMessage(strings.TrimSpace(res.Stdout)), "settings": settings}
}

func (s *uiServer) refreshIntegrations() map[string]any {
	res, settings := s.mutate([]string{"install", "--refresh"}, "", 30*time.Second)
	if res.failed() {
		return map[string]any{"ok": false, "error": res.failure("Timed out refreshing integrations."), "settings": settings}
	}
	return map[string]any{"ok": true, "output": firstNonEmpty(res.Stdout, res.Stderr, "Integrations refreshed."), "settings": settings}
}

// exitReason reports why the server should stop, or "" to keep serving.
func (s *uiServer) exitReason(now time.Time) string {
	last := time.Unix(0, s.lastSeen.Load())
	if bye := s.byeAt.Load(); bye != 0 && s.lastSeen.Load() <= bye && now.Sub(time.Unix(0, bye)) > uiByeGrace {
		return "the browser page was closed"
	}
	if !s.connected.Load() {
		if now.Sub(last) > uiIdleBeforeConnect {
			return fmt.Sprintf("no browser connected within %s", uiIdleBeforeConnect)
		}
		return ""
	}
	if now.Sub(last) > uiIdleAfterConnect {
		return fmt.Sprintf("no activity from the browser for %s", uiIdleAfterConnect)
	}
	return ""
}

func randomUIToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func browserCommand(goos, url string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{url}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		return "xdg-open", []string{url}
	}
}

func openBrowser(url string) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no graphical session detected")
	}
	name, args := browserCommand(runtime.GOOS, url)
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func runUI(port int, noOpen bool, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate next-prompt binary: %w", err)
	}
	token, err := randomUIToken()
	if err != nil {
		return fmt.Errorf("generate session token: %w", err)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("listen on 127.0.0.1:%d: %w", port, err)
	}
	actual := ln.Addr().(*net.TCPAddr).Port
	s := newUIServer(token, actual, execCoreRunner(exe, uiChildEnv(os.Environ())))
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      uiHTTPWriteTimeout,
		IdleTimeout:       60 * time.Second,
	}
	// The token rides in the fragment, so browsers never send it in requests, logs or Referer headers.
	url := fmt.Sprintf("http://127.0.0.1:%d/#token=%s", actual, token)
	fmt.Fprintln(out, "next-prompt settings UI: "+url)
	fmt.Fprintln(out, "Only this URL can change settings. Press Ctrl+C to stop; the server also exits after the page is closed.")
	if !noOpen {
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(out, "Could not open a browser (%v); open the URL above manually.\n", err)
			fmt.Fprintf(out, "Remote host? Run 'next-prompt ui --port %d --no-open' and forward it with 'ssh -L %d:127.0.0.1:%d <host>'.\n", actual, actual, actual)
		}
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var reason string
	for reason == "" {
		select {
		case err := <-serveErr:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-sig:
			reason = "interrupted"
		case now := <-ticker.C:
			reason = s.exitReason(now)
		}
	}
	fmt.Fprintf(out, "Stopping settings UI: %s.\n", reason)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A probe may still be running; the deadline only bounds how long we wait for it.
	_ = srv.Shutdown(ctx)
	return nil
}
