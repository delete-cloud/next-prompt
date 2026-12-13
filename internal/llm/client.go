package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Request struct {
	System string
	// CachePrefix is an optional stable user-turn prefix placed before User.
	// When CacheBlocks is set, it takes precedence over CachePrefix.
	CachePrefix string
	// CacheBlocks is an optional ordered list of immutable cacheable user-turn blocks
	// (e.g. frozen style_samples followed by append-only <turn> blocks). On Anthropic
	// Messages each non-empty block is emitted as its own content block with an ephemeral
	// cache_control breakpoint on the last block (within Anthropic's 20-block lookback);
	// on all other protocols blocks are joined with "\n\n" before User.
	CacheBlocks []string
	User        string
	// CacheKey optionally identifies a session/prefix for sticky prompt-cache routing
	// on providers that support prompt_cache_key (OpenAI, Magpie).
	CacheKey  string
	MaxTokens int
}

type Usage struct {
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	CacheReadTokens     int `json:"cache_read_input_tokens"`
	CacheCreationTokens int `json:"cache_creation_input_tokens"`
}

type Response struct {
	Text       string
	Model      string
	Truncated  bool
	Usage      Usage
	StopReason string
}

var (
	clientMu       sync.RWMutex
	client         = newHTTPClient(0)
	timeoutClients = make(map[time.Duration]*http.Client)
)

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func newTransport(connectTimeout time.Duration) *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   connectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
}

func newHTTPClient(connectTimeout time.Duration) *http.Client {
	return &http.Client{
		Transport: newTransport(connectTimeout),
		// A gateway may use a nonstandard authentication header. Keep it on
		// the requested endpoint, and report redirects as non-2xx responses.
		CheckRedirect: noRedirect,
	}
}

func normalizeConnectTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	if d >= time.Second {
		return d.Truncate(100 * time.Millisecond)
	}
	if d >= 10*time.Millisecond {
		return d.Truncate(10 * time.Millisecond)
	}
	return d
}

// clientFor returns a pooled *http.Client whose *http.Transport is reused across
// calls with the same ConnectTimeout so TCP/TLS connections stay warm.
func clientFor(connectTimeout time.Duration) *http.Client {
	key := normalizeConnectTimeout(connectTimeout)
	if key <= 0 {
		return client
	}
	clientMu.RLock()
	c := timeoutClients[key]
	clientMu.RUnlock()
	if c != nil {
		return c
	}
	clientMu.Lock()
	defer clientMu.Unlock()
	if c = timeoutClients[key]; c != nil {
		return c
	}
	c = newHTTPClient(key)
	timeoutClients[key] = c
	return c
}

// Call sends one non-streaming generation request under the caller's context.
func Call(ctx context.Context, target Target, req Request) (Response, error) {
	target, base, noThink, err := resolve(target)
	if err != nil {
		return Response{}, err
	}
	if target.Model == "" || req.MaxTokens <= 0 {
		return Response{}, fmt.Errorf("llm: model and positive MaxTokens are required")
	}
	path, body := generationRequest(target, req, noThink)
	var reply generationResponse
	if err := exchange(ctx, target, base.JoinPath(path), body, &reply); err != nil {
		return Response{}, err
	}
	if err := reply.validate(target); err != nil {
		return Response{}, err
	}
	return reply.normalize(target.Protocol), nil
}

// Model is a model advertised by a provider's models listing.
type Model struct {
	ID          string
	DisplayName string `json:"display_name"`
}

// Models returns the IDs and display names advertised by the endpoint.
func Models(ctx context.Context, target Target) ([]Model, error) {
	target, base, _, err := resolve(target)
	if err != nil {
		return nil, err
	}
	endpoint := base.JoinPath("models")
	query := endpoint.Query()
	switch target.Protocol {
	case Messages:
		query.Set("limit", "1000")
	case Gemini:
		query.Set("pageSize", "1000")
	}
	endpoint.RawQuery = query.Encode()
	var reply struct {
		Type   string
		Error  json.RawMessage
		Data   []Model
		Models []struct{ Name, DisplayName string }
	}
	if err := exchange(ctx, target, endpoint, nil, &reply); err != nil {
		return nil, err
	}
	if msg := payloadErrorMessage(reply.Error, target.APIKey); msg != "" {
		return nil, fmt.Errorf("llm %s: %s", target.Provider, msg)
	}
	if strings.EqualFold(reply.Type, "error") {
		return nil, fmt.Errorf("llm %s: API error response", target.Provider)
	}
	if reply.Data == nil && reply.Models == nil {
		return nil, fmt.Errorf("llm %s: empty models response (missing data/models list)", target.Provider)
	}
	models := make([]Model, 0, len(reply.Data)+len(reply.Models))
	for _, model := range reply.Data {
		if model.ID != "" {
			models = append(models, model)
		}
	}
	for _, model := range reply.Models {
		if name := strings.TrimPrefix(model.Name, "models/"); name != "" {
			models = append(models, Model{ID: name, DisplayName: model.DisplayName})
		}
	}
	return models, nil
}

func exchange(ctx context.Context, target Target, endpoint *url.URL, body map[string]any, reply any) error {
	method := http.MethodGet
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method, payload = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), payload)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if target.Protocol == Messages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	if target.APIKey != "" {
		switch {
		case target.DualAuth:
			req.Header.Set("Authorization", "Bearer "+target.APIKey)
			req.Header.Set("x-api-key", target.APIKey)
		case target.Protocol == Messages:
			req.Header.Set("x-api-key", target.APIKey)
		case target.Protocol == Gemini:
			req.Header.Set("x-goog-api-key", target.APIKey)
		default:
			req.Header.Set("Authorization", "Bearer "+target.APIKey)
		}
	}
	requestClient := clientFor(target.ConnectTimeout)
	resp, err := requestClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		const summaryLimit = 240
		// Read one key length past the limit, so a key that starts before the
		// cut is redacted whole instead of leaking the part before the cut.
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, int64(summaryLimit+len(target.APIKey)+1)))
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		message := errorSummary(string(raw), target.APIKey, summaryLimit)
		return fmt.Errorf("llm %s HTTP %d: %s", target.Provider, resp.StatusCode, strings.TrimSpace(message))
	}
	if err := json.NewDecoder(resp.Body).Decode(reply); err != nil {
		return fmt.Errorf("llm %s: decode response: %w", target.Provider, err)
	}
	// Drain trailing whitespace/newline so HTTP/1.1 keep-alive returns the connection to the pool.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

// errorSummary keeps the first limit bytes of an upstream error body, with
// every copy of key replaced by [redacted]. Redaction runs before the cut, so
// a key straddling the limit never leaves a fragment, and the cut never splits
// a UTF-8 character. An ellipsis marks a body that went on.
func errorSummary(body, key string, limit int) string {
	var b strings.Builder
	i := 0
	for i < limit && i < len(body) {
		next := -1
		if key != "" {
			if j := strings.Index(body[i:], key); j >= 0 {
				next = i + j
			}
		}
		if next >= 0 && next < limit {
			b.WriteString(body[i:next])
			b.WriteString("[redacted]")
			i = next + len(key)
			continue
		}
		end := min(limit, len(body))
		for end > i && end < len(body) && !utf8.RuneStart(body[end]) {
			end--
		}
		b.WriteString(body[i:end])
		i = end
		break
	}
	if i < len(body) {
		b.WriteString("…")
	}
	return b.String()
}
