package engine

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/delete-cloud/next-prompt/internal/store"
)

const adapterPredictionLimit = 18 * time.Second

func adapterInput(input io.Reader) (store.Record, error) {
	turn, err := store.ReadObject(input, false)
	if err != nil {
		return nil, err
	}
	host := store.CopyRecord(store.Object(turn["host"]))
	host["adapter"] = true
	turn["host"] = host
	return turn, nil
}

func AdapterStart(a store.App, input io.Reader, output io.Writer) {
	if a.Paused() {
		return
	}
	a.LogError("turn-start", handleAdapterStart(a, input, output))
}

func isOrchestratedAdapter(turn store.Record) bool {
	if store.IsOrchestrated(store.Object(turn["host"])) {
		return true
	}
	// Primary Confer ancestry coverage lives in hooks and shims; checking procHost here
	// also guards direct Confer-spawned adapter CLI invocations whose JSON omits chain.
	_, procHost := store.HostInfo(store.Str(turn["source"]))
	return store.IsOrchestrated(procHost)
}

func handleAdapterStart(a store.App, input io.Reader, output io.Writer) error {
	turn, err := adapterInput(input)
	if err != nil {
		return err
	}
	sid := store.StringOr(turn["sid"], "unknown")
	if isOrchestratedAdapter(turn) {
		return store.WriteJSON(output, clear(sid, "orchestrated"))
	}
	cfg, _ := a.LoadConfig()
	if policy, _ := store.ResolveNativePolicy(cfg, store.EntryAdapter, store.Str(turn["source"]), store.Object(turn["host"])); policy == store.NativeRespect {
		// Zero writes: even a failed reply is not logged.
		_ = store.WriteJSON(output, clear(sid, "native_respected"))
		return nil
	}
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	message, err := TurnStarted(a, turn)
	if err != nil {
		return err
	}
	return store.WriteJSON(output, message)
}

func AdapterEnd(a store.App, input io.Reader, output *os.File) {
	sent := false
	deliver := func(message store.Record) (bool, error) {
		if err := store.WriteJSON(output, message); err != nil {
			return false, err
		}
		sent = true
		_ = output.Close()
		return message["type"] == "suggestion", nil
	}
	if a.Paused() {
		_, _ = deliver(clear(nil, "disabled"))
		return
	}
	var sid any
	err := handleAdapterEnd(a, input, &sid, deliver)
	a.LogError("turn", err)
	if !sent {
		_, _ = deliver(clear(sid, "error"))
	}
}

func handleAdapterEnd(a store.App, input io.Reader, sid *any, deliver DeliverMessage) error {
	turn, err := adapterInput(input)
	if err != nil {
		return err
	}
	*sid = store.StringOr(turn["sid"], "unknown")
	if a.Paused() {
		_, err := deliver(clear(*sid, "disabled"))
		return err
	}
	if isOrchestratedAdapter(turn) {
		_, err := deliver(clear(*sid, "orchestrated"))
		return err
	}
	source := store.Str(turn["source"])
	host := store.Object(turn["host"])
	silent, _ := a.LoadConfig()
	policy, _ := store.ResolveNativePolicy(silent, store.EntryAdapter, source, host)
	if policy == store.NativeRespect {
		// Zero writes and no model call: even a failed reply is not logged.
		_, _ = deliver(clear(*sid, "native_respected"))
		return nil
	}
	if err := a.EnsureDirs(); err != nil {
		return err
	}
	cfg := a.Config()
	stop, err := RecordTurnEnd(a, turn, cfg)
	if err != nil {
		return err
	}
	// Claim only a prediction-ready didReceive. A turn-start alone cannot
	// tell us whether the plugin will still be active when the turn ends.
	if source == "alma" && !store.Truthy(stop["skip"]) {
		if id := store.Str(host["message_id"]); id != "" && store.Str(turn["sid"]) != "" {
			defer cleanupWorkerFiles(a, "dedupe") // plugin-only installs may never run a worker
			if duplicateAlmaTurn(a, store.Str(turn["sid"])+"--"+id) {
				_, err := deliver(clear(*sid, "duplicate"))
				return err
			}
		}
	}
	var transcript []string
	for _, prompt := range store.List(turn["transcript_prompts"]) {
		if text := store.Str(prompt); text != "" {
			transcript = append(transcript, text)
		}
	}
	history := messageRecords(store.List(turn["history"]), true)
	if policy == store.NativeShadow {
		// The host keeps its own UI: reply at once and predict in a detached worker.
		if !store.Truthy(stop["skip"]) {
			a.LogError("turn.shadow_worker", startWorker(a, Job{Stop: stop, Transcript: transcript, History: history, Shadow: true}))
		}
		_, err := deliver(clear(*sid, "native_shadow"))
		return err
	}
	currentPolicy := func() store.NativePolicy {
		liveCfg, _ := a.LoadConfig()
		p, _ := store.ResolveNativePolicy(liveCfg, store.EntryAdapter, source, host)
		return p
	}
	policyAbort := store.PredictionAbort(policy, currentPolicy)
	shouldAbort := func() bool {
		return a.Paused() || policyAbort()
	}
	ctx, cancel := context.WithTimeout(context.Background(), adapterPredictionLimit)
	defer cancel()
	err = Suggest(a, ctx, stop, cfg, transcript, history, DeliveryUI, deliver, shouldAbort)
	if store.QuietPredictionError(err, shouldAbort) {
		reason := "policy_suppressed"
		switch {
		case a.Paused():
			reason = "disabled"
		case currentPolicy() == store.NativeRespect:
			reason = "native_respected"
		case currentPolicy() == store.NativeShadow:
			reason = "native_shadow"
		}
		_, _ = deliver(clear(*sid, reason))
		return nil
	}
	return err
}
