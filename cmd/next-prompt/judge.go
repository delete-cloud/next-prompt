package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/delete-cloud/next-prompt/internal/llm"
)

const (
	judgeVersion       = 2
	judgeWorkers       = 6
	evaluationTimeout  = 45 * time.Second
	evaluationAttempts = 2
)

type judgeID struct {
	stop, text string
}

type judgeItem struct {
	judgeID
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
	return includes([]string{"none", "empty", "api_error", "daily_cap", "truncated", "no_assistant", "stale"}, reason)
}

func canonicalJudge(key string) string {
	ids := commaList(key)
	for i, id := range ids {
		provider, _, hasPrefix := strings.Cut(strings.TrimSuffix(id, ":nothink"), ":")
		if _, known := llm.Providers[provider]; !hasPrefix || !known {
			ids[i] = "magpie:" + id
		}
	}
	return strings.Join(ids, ",")
}

func loadJudges(events []record, key string) map[judgeID]string {
	judges := make(map[judgeID]string)
	key = canonicalJudge(key)
	for _, e := range events {
		if e["kind"] == "judge" && number(e["jv"], 1) == judgeVersion && canonicalJudge(str(e["judge"])) == key {
			judges[judgeID{str(e["stop_id"]), str(e["text"])}] = str(e["verdict"])
		}
	}
	return judges
}

func judgeContexts(events []record) map[string]judgeContext {
	contexts := make(map[string]judgeContext)
	prompts := make(map[string]string)
	for _, e := range events {
		sid := str(e["sid"])
		switch e["kind"] {
		case "prompt":
			prompts[sid] = str(e["prompt"])
		case "start":
			delete(prompts, sid)
		case "stop":
			contexts[str(e["stop_id"])] = judgeContext{prompts[sid], str(e["assistant"])}
			if !nonSupersedingStop(e) && !truthy(e["continuation"]) {
				delete(prompts, sid)
			}
		}
	}
	return contexts
}

func judgeInput(item judgeItem, ctx judgeContext) string {
	return fmt.Sprintf("<user_message_that_started_the_turn>\n%s\n</user_message_that_started_the_turn>\n\n"+
		"<agent_final_reply>\n%s\n</agent_final_reply>\n\nPREDICTED: %s\nACTUAL: %s",
		stringOr(clip(cleanPrompt(ctx.user), 500, 300), "(not recorded)"),
		stringOr(trim(ctx.assistant), "(not recorded)"),
		item.text, runePrefix(cleanPrompt(item.actual), 600))
}

func (a app) judgeOne(ctx context.Context, cfg configuration, chain []string, input string) judgeResult {
	request := llm.Request{System: judgeSystem, User: input, MaxTokens: 400}
	for _, model := range chain {
		result, err := askModel(ctx, model, cfg, request, evaluationTimeout, evaluationAttempts)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			a.logError("judge", err)
			continue
		}
		verdicts := verdictPattern.FindAllString(strings.ToUpper(result.Text), -1)
		if len(verdicts) > 0 {
			return judgeResult{verdicts[len(verdicts)-1], stringOr(result.Model, model)}
		}
		a.logError("judge", fmt.Errorf("%s: no verdict in judge response", model))
	}
	return judgeResult{}
}

func (a app) evaluationLock(name string) (*os.File, error) {
	return a.acquireLock("." + name + ".lock")
}

func (a app) judgeNew(items []judgeItem, cfg configuration, judges map[judgeID]string, events []record) (int, error) {
	chain := judgeChain(cfg)
	if len(items) == 0 || len(chain) == 0 {
		return 0, nil
	}
	lock, err := a.evaluationLock("judge")
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	_, latest, err := a.eventsWithEval()
	if err != nil {
		return 0, err
	}
	key := strings.Join(chain, ",")
	for id, verdict := range loadJudges(latest, key) {
		judges[id] = verdict
	}
	seen := make(map[judgeID]bool)
	var todo []judgeItem
	for _, item := range items {
		if item.text == "" || judges[item.judgeID] != "" || seen[item.judgeID] {
			continue
		}
		seen[item.judgeID] = true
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
				results[i] <- a.judgeOne(ctx, cfg, chain, judgeInput(item, contexts[item.stop]))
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
		event := record{"v": 1, "kind": "judge", "jv": judgeVersion, "stop_id": item.stop, "ts": timestamp(time.Now()),
			"text": item.text, "verdict": result.verdict, "judge": key, "judge_model": result.model,
			"ctx": contexts[item.stop].assistant != ""}
		if err := a.appendEval(event); err != nil {
			return count, err
		}
		judges[item.judgeID] = result.verdict
		count++
	}
	if len(todo) > count {
		fmt.Fprintf(os.Stderr, "warning: %d of %d predictions could not be judged\n", len(todo)-count, len(todo))
	}
	return count, nil
}
