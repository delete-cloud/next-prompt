package eval

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/llm"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	judgeVersion       = 2
	judgeWorkers       = 6
	evaluationTimeout  = 45 * time.Second
	evaluationAttempts = 2
)

type JudgeID struct {
	Stop, Text string
}

type judgeItem struct {
	JudgeID
	actual string
}

type judgeContext struct {
	user, assistant string
}

type judgeResult struct {
	verdict string
	model   string
}

var verdictPattern = regexp.MustCompile(`\b(?:SAME|PARTIAL|DIFFERENT)\b`)

func unjudgeable(reason string) bool {
	return slices.Contains([]string{"none", "empty", "api_error", "daily_cap", "truncated", "no_assistant", "stale"}, reason)
}

func canonicalJudge(key string) string {
	ids := store.CommaList(key)
	for i, id := range ids {
		provider, _, hasPrefix := strings.Cut(strings.TrimSuffix(id, ":nothink"), ":")
		if _, known := llm.Providers[provider]; !hasPrefix || !known {
			ids[i] = "magpie:" + id
		}
	}
	return strings.Join(ids, ",")
}

func LoadJudges(events []store.Record, key string) map[JudgeID]string {
	judges := make(map[JudgeID]string)
	key = canonicalJudge(key)
	for _, e := range events {
		if e["kind"] == "judge" && store.Number(e["jv"], 1) == judgeVersion && canonicalJudge(store.Str(e["judge"])) == key {
			judges[JudgeID{store.Str(e["stop_id"]), store.Str(e["text"])}] = store.Str(e["verdict"])
		}
	}
	return judges
}

func judgeContexts(events []store.Record) map[string]judgeContext {
	contexts := make(map[string]judgeContext)
	prompts := make(map[string]string)
	for _, e := range events {
		sid := store.Str(e["sid"])
		switch e["kind"] {
		case "prompt":
			prompts[sid] = store.Str(e["prompt"])
		case "start":
			delete(prompts, sid)
		case "stop":
			contexts[store.Str(e["stop_id"])] = judgeContext{prompts[sid], store.Str(e["assistant"])}
			if !engine.NonSupersedingStop(e) && !store.Truthy(e["continuation"]) {
				delete(prompts, sid)
			}
		}
	}
	return contexts
}

func judgeInput(item judgeItem, ctx judgeContext) string {
	return fmt.Sprintf("<user_message_that_started_the_turn>\n%s\n</user_message_that_started_the_turn>\n\n"+
		"<agent_final_reply>\n%s\n</agent_final_reply>\n\nPREDICTED: %s\nACTUAL: %s",
		store.StringOr(engine.Clip(engine.CleanPrompt(ctx.user), 500, 300), "(not recorded)"),
		store.StringOr(store.Trim(ctx.assistant), "(not recorded)"),
		item.Text, store.RunePrefix(engine.CleanPrompt(item.actual), 600))
}

func judgeOne(a store.App, ctx context.Context, cfg store.Configuration, chain []string, input string) judgeResult {
	request := llm.Request{System: judgeSystem, User: input, MaxTokens: 400}
	for _, model := range chain {
		result, err := engine.AskModel(ctx, model, cfg, request, evaluationTimeout, evaluationAttempts)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			a.LogError("judge", err)
			continue
		}
		verdicts := verdictPattern.FindAllString(strings.ToUpper(result.Text), -1)
		if len(verdicts) > 0 {
			return judgeResult{verdicts[len(verdicts)-1], store.StringOr(result.Model, model)}
		}
		a.LogError("judge", fmt.Errorf("%s: no verdict in judge response", model))
	}
	return judgeResult{}
}

func judgeNew(a store.App, items []judgeItem, cfg store.Configuration, judges map[JudgeID]string, events []store.Record) (int, error) {
	chain := engine.JudgeChain(cfg)
	if len(items) == 0 || len(chain) == 0 {
		return 0, nil
	}
	lock, err := a.EvaluationLock("judge")
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	_, latest, err := a.EventsWithEval()
	if err != nil {
		return 0, err
	}
	key := strings.Join(chain, ",")
	for id, verdict := range LoadJudges(latest, key) {
		judges[id] = verdict
	}
	seen := make(map[JudgeID]bool)
	var todo []judgeItem
	for _, item := range items {
		if item.Text == "" || judges[item.JudgeID] != "" || seen[item.JudgeID] {
			continue
		}
		seen[item.JudgeID] = true
		todo = append(todo, item)
	}
	contexts := judgeContexts(events)
	ctx, cancel := context.WithCancel(context.Background())
	jobs := make(chan int, len(todo))
	results := make([]chan judgeResult, len(todo))
	for i := range results {
		results[i] = make(chan judgeResult, 1)
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for i := 0; i < min(judgeWorkers, len(todo)); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				item := todo[i]
				results[i] <- judgeOne(a, ctx, cfg, chain, judgeInput(item, contexts[item.Stop]))
			}
		}()
	}
	defer func() {
		cancel()
		workers.Wait()
	}()
	count := 0
	for i, item := range todo {
		result := <-results[i]
		if result.verdict == "" {
			continue
		}
		event := store.Record{"v": 1, "kind": "judge", "jv": judgeVersion, "stop_id": item.Stop, "ts": store.Timestamp(time.Now()),
			"text": item.Text, "verdict": result.verdict, "judge": key, "judge_model": result.model,
			"ctx": contexts[item.Stop].assistant != ""}
		if err := a.AppendEval(event); err != nil {
			return count, err
		}
		judges[item.JudgeID] = result.verdict
		count++
	}
	if len(todo) > count {
		fmt.Fprintf(os.Stderr, "warning: %d of %d predictions could not be judged\n", len(todo)-count, len(todo))
	}
	return count, nil
}
