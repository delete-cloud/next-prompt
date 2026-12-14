package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

func combineUserContent(prefix, dynamic string) string {
	switch {
	case prefix == "":
		return dynamic
	case dynamic == "":
		return prefix
	default:
		return prefix + "\n\n" + dynamic
	}
}

func requestCacheBlocks(req Request) []string {
	if len(req.CacheBlocks) > 0 {
		blocks := make([]string, 0, len(req.CacheBlocks))
		for _, b := range req.CacheBlocks {
			if b != "" {
				blocks = append(blocks, b)
			}
		}
		return blocks
	}
	if req.CachePrefix != "" {
		return []string{req.CachePrefix}
	}
	return nil
}

func supportsPromptCacheKey(provider string) bool {
	return provider == "openai" || provider == "magpie"
}

func generationRequest(target Target, req Request, noThink bool) (string, map[string]any) {
	body := map[string]any{"model": target.Model, "stream": false}
	cacheBlocks := requestCacheBlocks(req)
	fullUser := combineUserContent(strings.Join(cacheBlocks, "\n\n"), req.User)
	user := map[string]string{"role": "user", "content": fullUser}
	disabled := map[string]string{"type": "disabled"}
	switch target.Protocol {
	case Messages:
		body["system"] = req.System
		if len(cacheBlocks) > 0 && target.Provider == "anthropic" {
			blocks := make([]map[string]any, 0, len(cacheBlocks)+1)
			for i, text := range cacheBlocks {
				blk := map[string]any{"type": "text", "text": text}
				if i == len(cacheBlocks)-1 {
					blk["cache_control"] = map[string]string{"type": "ephemeral"}
				}
				blocks = append(blocks, blk)
			}
			if req.User != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": req.User})
			}
			body["messages"] = []map[string]any{{"role": "user", "content": blocks}}
		} else {
			body["messages"] = []map[string]string{user}
		}
		body["max_tokens"] = req.MaxTokens
		if noThink {
			body["thinking"] = disabled
		}
		return "messages", body
	case Responses:
		body["instructions"] = req.System
		body["input"] = fullUser
		body["max_output_tokens"] = req.MaxTokens
		if req.CacheKey != "" && supportsPromptCacheKey(target.Provider) {
			body["prompt_cache_key"] = req.CacheKey
		}
		if noThink {
			effort := "none"
			if target.Provider == "openai" {
				effort = openAIEffort(target.Model)
			}
			if effort != "" {
				body["reasoning"] = map[string]string{"effort": effort}
			}
		}
		return "responses", body
	case Gemini:
		model := strings.TrimPrefix(target.Model, "models/")
		config := map[string]any{"maxOutputTokens": req.MaxTokens}
		if noThink {
			if thinking := geminiThinking(model); thinking != nil {
				config["thinkingConfig"] = thinking
			}
		}
		return "models/" + url.PathEscape(model) + ":generateContent", map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": req.System}}},
			"contents": []map[string]any{
				{"role": "user", "parts": []map[string]string{{"text": fullUser}}},
			},
			"generationConfig": config,
		}
	default: // Chat
		body["messages"] = []map[string]string{{"role": "system", "content": req.System}, user}
		limit := "max_tokens"
		if target.Provider == "openai" && openAIReasoningModel(target.Model) {
			limit = "max_completion_tokens"
		}
		body[limit] = req.MaxTokens
		if req.CacheKey != "" && supportsPromptCacheKey(target.Provider) {
			body["prompt_cache_key"] = req.CacheKey
		}
		if noThink {
			switch target.Provider {
			case "openai":
				if effort := openAIEffort(target.Model); effort != "" {
					body["reasoning_effort"] = effort
				}
			case "deepseek", "zai":
				body["thinking"] = disabled
			case "moonshot":
				if strings.HasPrefix(target.Model, "kimi-k2.") && !strings.Contains(target.Model, "thinking") {
					body["thinking"] = disabled
				}
			case "openrouter":
				body["reasoning"] = map[string]bool{"enabled": false}
			case "ollama":
				body["think"] = false
			case "magpie":
				// Magpie passes the OpenAI field on to whichever upstream serves the model.
				body["reasoning_effort"] = "none"
			}
		}
		return "chat/completions", body
	}
}

func openAIReasoningModel(model string) bool {
	return strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") ||
		strings.HasPrefix(model, "o4") || strings.HasPrefix(model, "gpt-5") ||
		strings.HasPrefix(model, "gpt-6")
}

func openAIEffort(model string) string {
	// These variants have separate effort constraints or require reasoning.
	if strings.Contains(model, "-chat") || strings.Contains(model, "-codex") || strings.Contains(model, "-pro") {
		return ""
	}
	switch {
	case strings.HasPrefix(model, "gpt-5.1"), strings.HasPrefix(model, "gpt-5.2"),
		strings.HasPrefix(model, "gpt-5.4"), strings.HasPrefix(model, "gpt-5.5"):
		return "none"
	case model == "gpt-5", strings.HasPrefix(model, "gpt-5-"):
		return "minimal"
	default:
		return ""
	}
}

func geminiThinking(model string) map[string]any {
	switch {
	case strings.HasPrefix(model, "gemini-2.5-flash"):
		return map[string]any{"thinkingBudget": 0}
	case strings.HasPrefix(model, "gemini-3-flash"), strings.HasPrefix(model, "gemini-3.1-flash-lite"),
		strings.HasPrefix(model, "gemini-3.5-flash-lite"), strings.HasPrefix(model, "gemini-3.6-flash"):
		return map[string]any{"thinkingLevel": "MINIMAL"}
	case strings.HasPrefix(model, "gemini-3-pro"), strings.HasPrefix(model, "gemini-3.1-pro"),
		strings.HasPrefix(model, "gemini-3.8-flash"), strings.HasPrefix(model, "gemini-4-"):
		return map[string]any{"thinkingLevel": "LOW"}
	default:
		return nil
	}
}

type textBlock struct {
	Type    string
	Text    string
	Thought bool
}

type tokenDetails struct {
	CachedTokens     *int `json:"cached_tokens"`
	CacheWriteTokens int  `json:"cache_write_tokens"`
}

type generationResponse struct {
	Type              string
	Error             json.RawMessage
	Model             string
	ModelVersion      string
	StopReason        string `json:"stop_reason"`
	Status            string
	IncompleteDetails struct{ Reason string } `json:"incomplete_details"`
	Content           []textBlock
	Choices           []struct {
		Message *struct {
			Content *string
			Refusal *string
		}
		FinishReason string `json:"finish_reason"`
	}
	Output []struct {
		Type    string
		Content []textBlock
	}
	Usage struct {
		Usage
		PromptTokens         int          `json:"prompt_tokens"`
		CompletionTokens     int          `json:"completion_tokens"`
		PromptCacheHitTokens int          `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails  tokenDetails `json:"prompt_tokens_details"`
		InputTokensDetails   tokenDetails `json:"input_tokens_details"`
	}
	PromptFeedback struct{ BlockReason string }
	Candidates     []struct {
		FinishReason string
		Content      struct{ Parts []textBlock }
	}
	UsageMetadata struct {
		PromptTokenCount        int
		CachedContentTokenCount int
		CandidatesTokenCount    int
		ThoughtsTokenCount      int
	}
}

func payloadErrorMessage(raw json.RawMessage, apiKey string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		asString = strings.TrimSpace(asString)
		if asString == "" {
			return ""
		}
		return errorSummary(asString, apiKey, 240)
	}
	var rawObj map[string]any
	if json.Unmarshal(trimmed, &rawObj) == nil && len(rawObj) == 0 {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Status  string `json:"status"`
		Code    any    `json:"code"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		if msg := strings.TrimSpace(obj.Message); msg != "" {
			return errorSummary(msg, apiKey, 240)
		}
		if obj.Type != "" || obj.Status != "" || obj.Code != nil {
			return errorSummary(string(trimmed), apiKey, 240)
		}
	}
	return errorSummary(string(trimmed), apiKey, 240)
}

func (r generationResponse) validate(target Target) error {
	if msg := payloadErrorMessage(r.Error, target.APIKey); msg != "" {
		return fmt.Errorf("llm %s: %s", target.Provider, msg)
	}
	if strings.EqualFold(r.Type, "error") {
		return fmt.Errorf("llm %s: API error response", target.Provider)
	}
	switch target.Protocol {
	case Chat:
		if len(r.Choices) == 0 {
			return fmt.Errorf("llm %s: empty chat completion response (no choices)", target.Provider)
		}
		first := r.Choices[0]
		hasText := first.Message != nil && first.Message.Content != nil && strings.TrimSpace(*first.Message.Content) != ""
		hasRefusal := first.Message != nil && first.Message.Refusal != nil && strings.TrimSpace(*first.Message.Refusal) != ""
		if !hasText && !hasRefusal {
			if first.FinishReason == "" {
				return fmt.Errorf("llm %s: empty chat choice (missing message and finish_reason)", target.Provider)
			}
			if first.FinishReason != "length" && first.FinishReason != "content_filter" {
				return fmt.Errorf("llm %s: empty chat completion text (finish_reason=%q)", target.Provider, first.FinishReason)
			}
		}
	case Messages:
		hasBlock := false
		hasText := false
		for _, b := range r.Content {
			if b.Type != "" {
				hasBlock = true
			}
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				hasText = true
			}
		}
		if !hasBlock && r.StopReason == "" {
			return fmt.Errorf("llm %s: empty messages response", target.Provider)
		}
		if !hasText && r.StopReason != "max_tokens" && r.StopReason != "refusal" {
			return fmt.Errorf("llm %s: empty messages response text (stop_reason=%q)", target.Provider, r.StopReason)
		}
	case Responses:
		if r.Status == "failed" || r.Status == "cancelled" {
			return fmt.Errorf("llm %s: response status %s", target.Provider, r.Status)
		}
		hasOutput := false
		hasText := false
		hasRefusal := false
		for _, item := range r.Output {
			if item.Type != "" {
				hasOutput = true
			}
			if item.Type != "message" {
				continue
			}
			for _, block := range item.Content {
				if block.Type == "output_text" && strings.TrimSpace(block.Text) != "" {
					hasText = true
				}
				if block.Type == "refusal" {
					hasRefusal = true
				}
			}
		}
		if !hasOutput && r.Status == "" {
			return fmt.Errorf("llm %s: empty responses payload", target.Provider)
		}
		allowedEmpty := r.Status == "incomplete" &&
			(r.IncompleteDetails.Reason == "max_output_tokens" || r.IncompleteDetails.Reason == "content_filter")
		if !hasText && !hasRefusal && !allowedEmpty {
			return fmt.Errorf("llm %s: empty responses output (status=%q)", target.Provider, r.Status)
		}
	case Gemini:
		if len(r.Candidates) == 0 {
			if r.PromptFeedback.BlockReason == "" {
				return fmt.Errorf("llm %s: empty gemini response (no candidates)", target.Provider)
			}
			return nil
		}
		first := r.Candidates[0]
		hasText := false
		for _, part := range first.Content.Parts {
			if !part.Thought && strings.TrimSpace(part.Text) != "" {
				hasText = true
				break
			}
		}
		if !hasText && r.PromptFeedback.BlockReason == "" {
			if first.FinishReason == "" {
				return fmt.Errorf("llm %s: empty gemini candidate (missing text and finish_reason)", target.Provider)
			}
			switch first.FinishReason {
			case "MAX_TOKENS", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
			default:
				return fmt.Errorf("llm %s: empty gemini candidate text (finishReason=%q)", target.Provider, first.FinishReason)
			}
		}
	}
	return nil
}

func (r generationResponse) normalize(protocol Protocol) Response {
	out := Response{Model: r.Model, Usage: r.Usage.Usage}
	var text strings.Builder
	switch protocol {
	case Messages:
		for _, block := range r.Content {
			if block.Type == "text" {
				text.WriteString(block.Text)
			}
		}
		out.StopReason = r.StopReason
		out.Truncated = out.StopReason == "max_tokens"
	case Chat:
		if len(r.Choices) > 0 {
			first := r.Choices[0]
			if first.Message != nil && first.Message.Content != nil {
				text.WriteString(*first.Message.Content)
			}
			out.StopReason = first.FinishReason
		}
		out.Truncated = out.StopReason == "length"
		out.Usage = normalizeInput(r.Usage.PromptTokens, r.Usage.CompletionTokens,
			r.Usage.PromptTokensDetails, r.Usage.PromptCacheHitTokens)
	case Responses:
		for _, item := range r.Output {
			if item.Type != "message" {
				continue
			}
			for _, block := range item.Content {
				if block.Type == "output_text" {
					text.WriteString(block.Text)
				}
			}
		}
		out.StopReason = r.Status
		if r.Status == "incomplete" && r.IncompleteDetails.Reason != "" {
			out.StopReason = r.IncompleteDetails.Reason
			out.Truncated = out.StopReason == "max_output_tokens"
		}
		out.Usage = normalizeInput(out.Usage.InputTokens, out.Usage.OutputTokens, r.Usage.InputTokensDetails, 0)
	case Gemini:
		out.Model = r.ModelVersion
		out.StopReason = r.PromptFeedback.BlockReason
		if len(r.Candidates) > 0 {
			first := r.Candidates[0]
			for _, part := range first.Content.Parts {
				if !part.Thought {
					text.WriteString(part.Text)
				}
			}
			if first.FinishReason != "" {
				out.StopReason = first.FinishReason
			}
		}
		out.Truncated = out.StopReason == "MAX_TOKENS"
		u := r.UsageMetadata
		out.Usage = Usage{
			InputTokens:     max(0, u.PromptTokenCount-u.CachedContentTokenCount),
			OutputTokens:    u.CandidatesTokenCount + u.ThoughtsTokenCount,
			CacheReadTokens: u.CachedContentTokenCount,
		}
	}
	out.Text = text.String()
	return out
}

func normalizeInput(input, output int, details tokenDetails, cacheRead int) Usage {
	if details.CachedTokens != nil {
		cacheRead = *details.CachedTokens
	}
	return Usage{
		InputTokens:         max(0, input-cacheRead-details.CacheWriteTokens),
		OutputTokens:        output,
		CacheReadTokens:     cacheRead,
		CacheCreationTokens: details.CacheWriteTokens,
	}
}
