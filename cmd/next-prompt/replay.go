package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type replayOptions struct {
	models, run string
	days        float64
	limit       int
	show, judge bool
}

type replayTurn struct {
	stop, actual string
	predictions  map[string]record
}

func (a app) replay(options replayOptions) error {
	models := commaList(options.models)
	if options.run == "" {
		if len(models) < 2 {
			return errors.New("a new replay needs at least two explicit models: --models a,b")
		}
		lock, err := a.evaluationLock("replay")
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	events, err := a.events(0)
	if err != nil {
		return err
	}
	cfg := a.config()
	pairs, _ := reportPairs(events, timestamp(time.Now())-options.days*86400)
	run := options.run
	var turns []replayTurn
	if run != "" {
		models, turns = storedReplay(events, pairs, run)
		if len(turns) == 0 {
			return fmt.Errorf("no stored replay named %s", run)
		}
	} else {
		run = replayID(events, time.Now())
		turns, err = a.runReplay(events, cfg, pairs, models, run, options.limit)
		if err != nil {
			return err
		}
	}
	judges := loadJudges(events, strings.Join(judgeChain(cfg), ","))
	if options.judge {
		var items []judgeItem
		for _, turn := range turns {
			for _, model := range models {
				rec := turn.predictions[model]
				if !unjudgeable(str(rec["filter"])) {
					items = append(items, judgeItem{judgeID{turn.stop, str(rec["text"])}, turn.actual})
				}
			}
		}
		count, err := a.judgeNew(items, cfg, judges, events)
		if err != nil {
			return err
		}
		fmt.Printf("judged %d new predictions\n", count)
	}
	rows := make([]reportStats, len(models))
	for i, model := range models {
		rows[i].pairs = len(turns)
		for _, turn := range turns {
			rec := turn.predictions[model]
			rows[i].tally(rec, turn.actual, judges[judgeID{turn.stop, str(rec["text"])}], false, 0, true)
		}
	}
	printComparison(fmt.Sprintf("\nreplay %s, same turns and same context:", run), models, rows)
	if options.show {
		fmt.Println()
		for _, turn := range turns {
			fmt.Printf("  actual: %s\n", pythonRepr(runePrefix(cleanPrompt(turn.actual), 90)))
			for _, model := range models {
				rec := turn.predictions[model]
				text, flag := rec["text"], "-"
				switch reason := str(rec["filter"]); {
				case reason != "":
					flag = "FILTERED:" + reason
				case judges[judgeID{turn.stop, str(text)}] != "":
					flag = judges[judgeID{turn.stop, str(text)}]
				case reportMatch(str(text), turn.actual) != "miss":
					flag = "text-hit"
				}
				if text == nil {
					text = rec["error"]
				}
				fmt.Printf("    %-28s %-18s %s\n", runePrefix(model, 28), flag, reportRepr(text))
			}
		}
	}
	return nil
}

func replayID(events []record, now time.Time) string {
	used := make(map[string]bool)
	for _, e := range events {
		if e["kind"] == "replay" {
			used[str(e["run"])] = true
		}
	}
	id := now.Format("20060102-150405")
	for suffix := 2; used[id]; suffix++ {
		id = fmt.Sprintf("%s-%d", now.Format("20060102-150405"), suffix)
	}
	return id
}

func storedReplay(events []record, pairs []reportPair, run string) ([]string, []replayTurn) {
	actuals := make(map[string]string)
	for _, pair := range pairs {
		actuals[str(pair.stop["stop_id"])] = str(pair.prompt["prompt"])
	}
	modelSeen := make(map[string]bool)
	turns := make(map[string]replayTurn)
	var models, ids []string
	for _, e := range events {
		id := str(e["stop_id"])
		actual, matched := actuals[id]
		if e["kind"] != "replay" || e["run"] != run || !matched {
			continue
		}
		turn, exists := turns[id]
		if !exists {
			turn = replayTurn{id, actual, make(map[string]record)}
			turns[id] = turn
			ids = append(ids, id)
		}
		model := str(e["model_id"])
		if !modelSeen[model] {
			modelSeen[model] = true
			models = append(models, model)
		}
		turn.predictions[model] = e
	}
	var complete []replayTurn
	for _, id := range ids {
		if turn := turns[id]; len(turn.predictions) == len(models) {
			complete = append(complete, turn)
		}
	}
	return models, complete
}

func (a app) runReplay(events []record, cfg configuration, pairs []reportPair, models []string, run string, limit int) ([]replayTurn, error) {
	var eligible []reportPair
	for _, pair := range pairs {
		if pair.typed(false) && !truthy(pair.stop["skip"]) && trim(str(pair.stop["assistant"])) != "" {
			eligible = append(eligible, pair)
		}
	}
	todo := recent(eligible, limit)
	fmt.Printf("replaying %d turns x %d models = %d requests\n", len(todo), len(models), len(todo)*len(models))
	var turns []replayTurn
	ctx := context.Background()
	seed := a.styleSeed()
	for _, pair := range todo {
		stop := pair.stop
		when := number(stop["ts"], 0)
		var history []record
		for _, e := range events {
			if number(e["ts"], 0) <= when {
				history = append(history, e)
			}
		}
		id, source, sid := str(stop["stop_id"]), str(stop["source"]), str(stop["sid"])
		reader, messages := a.sessionHistory(ctx, cfg, source, sid, &when)
		user := buildContext(stop, nil, history, messages, seed, "")
		assistant := str(stop["assistant"])
		preds := make([]record, len(models))
		var workers sync.WaitGroup
		for i, model := range models {
			workers.Add(1)
			go func(i int, model string) {
				defer workers.Done()
				preds[i] = predict(ctx, user, assistant, []string{model}, cfg, evaluationTimeout, evaluationAttempts)
			}(i, model)
		}
		workers.Wait()
		turn := replayTurn{id, str(pair.prompt["prompt"]), make(map[string]record)}
		for i, pred := range preds {
			model := models[i]
			pred["v"], pred["kind"], pred["run"], pred["stop_id"] = 1, "replay", run, id
			pred["source"], pred["sid"], pred["ts"] = source, sid, timestamp(time.Now())
			pred["reader"], pred["ctx_chars"], pred["model_id"] = reader, utf8.RuneCountInString(user), model
			turn.predictions[model] = pred
		}
		if err := a.append(preds...); err != nil {
			return nil, err
		}
		turns = append(turns, turn)
		fmt.Print(".")
	}
	fmt.Println()
	return turns, nil
}
