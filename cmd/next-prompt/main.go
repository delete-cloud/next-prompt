package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

const adapterPredictionLimit = 18 * time.Second

var version = "dev"

func resolveVersion() string {
	info, _ := debug.ReadBuildInfo()
	return resolveVersionFrom(version, info)
}

func resolveVersionFrom(ldflagsVersion string, info *debug.BuildInfo) string {
	if v := strings.TrimSpace(ldflagsVersion); v != "" && v != "dev" {
		return v
	}
	if info != nil {
		if v := strings.TrimSpace(info.Main.Version); v != "" && v != "(devel)" {
			return v
		}
		var rev string
		var dirty bool
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = strings.TrimSpace(s.Value)
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if rev != "" {
			if len(rev) > 7 {
				rev = rev[:7]
			}
			if dirty {
				return "dev+" + rev + "-dirty"
			}
			return "dev+" + rev
		}
	}
	return "dev"
}

const commands = "setup, hook, worker, turn-start, turn, accepted, last, paste, off, on, notify, history, model, models, probe, acp-shim, np-acp, claude-shim, install, uninstall, status, doctor, native, report, replay, judge, ignore, prune, seed, version"

func main() {
	name := filepath.Base(os.Args[0])
	if runtime.GOOS == "windows" {
		exe, err := os.Executable()
		if err == nil {
			var spec *lodyLauncherSpec
			spec, err = readLodyLauncherSpec(exe)
			if spec != nil {
				os.Exit(dispatchLodyLauncher(*spec, os.Args[1:]))
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "next-prompt launcher:", err)
			os.Exit(1)
		}
		name = multicallCommand(name)
	}
	switch name {
	case "claude-shim":
		os.Exit(runClaude(os.Args[1:]))
	case "np-acp":
		os.Exit(runACPCommand("np-acp", os.Args[1:]))
	}
	os.Exit(run(os.Args[1:]))
}

func multicallCommand(argv0 string) string {
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(argv0)), ".exe")
	switch base {
	case "claude-np", "np-claude":
		return "claude-shim"
	case "np-acp":
		return "np-acp"
	default:
		return ""
	}
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("usage: next-prompt [command]\n\nCommands: " + commands)
		return 0
	}
	cmd := args[0]
	if cmd == "claude-shim" {
		return runClaude(args[1:])
	}
	if cmd == "acp-shim" || cmd == "np-acp" {
		return runACPCommand(cmd, args[1:])
	}
	if !includes(strings.Split(commands, ", "), cmd) {
		fmt.Fprintf(os.Stderr, "next-prompt: error: unknown command %q\n", cmd)
		return 2
	}

	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	var source, event, via, only, provider string
	var reportDays float64
	var show int
	var maxAge float64
	var asJSON, all, judge, doctorProbe, dryRun bool
	var replay replayOptions
	var setupOpts setupOptions
	var reason string
	var seedDays float64
	runs, minimum, maximum := 1, 0, 0
	switch cmd {
	case "setup":
		flags.StringVar(&setupOpts.provider, "provider", "", "model provider (magpie, custom, openai, anthropic, deepseek, openrouter, google, moonshot, zai, ollama)")
		flags.StringVar(&setupOpts.protocol, "protocol", "", "wire protocol (chat, messages, responses, gemini)")
		flags.StringVar(&setupOpts.baseURL, "base-url", "", "endpoint base URL")
		flags.StringVar(&setupOpts.apiKey, "api-key", "", "API key (stored in 0600 config.json)")
		flags.StringVar(&setupOpts.apiKeyEnv, "api-key-env", "", "read API key from this environment variable and save to config.json")
		flags.BoolVar(&setupOpts.apiKeyStdin, "api-key-stdin", false, "read API key from stdin (avoids shell history/argv)")
		flags.BoolVar(&setupOpts.clearAPIKey, "clear-api-key", false, "clear any saved API key for this provider")
		flags.BoolVar(&setupOpts.dualAuth, "dual-auth", false, "send both Authorization Bearer and x-api-key headers")
		flags.StringVar(&setupOpts.model, "model", "", "model ID or comma-separated fallback chain")
		flags.BoolVar(&setupOpts.noProbe, "no-probe", false, "skip the live test prediction before saving")
		flags.BoolVar(&setupOpts.force, "force", false, "save configuration even if the live probe fails")
		flags.BoolVar(&setupOpts.install, "install", false, "run next-prompt install after saving configuration")
	case "install", "uninstall":
		flags.StringVar(&only, "only", "", "comma-separated install targets")
	case "doctor":
		flags.BoolVar(&doctorProbe, "probe", false, "run a live test prediction against the configured model")
		flags.Float64Var(&reportDays, "days", 7, "days of history to inspect")
	case "report":
		flags.BoolVar(&judge, "judge", false, "grade predictions with a model")
		flags.Float64Var(&reportDays, "days", 7, "days to include")
		flags.IntVar(&show, "show", 15, "latest pairs to print")
		flags.BoolVar(&all, "all", false, "include headless runs")
	case "replay":
		flags.StringVar(&replay.models, "models", "", "comma-separated model IDs for a new replay")
		flags.StringVar(&replay.run, "run", "", "read an existing run")
		flags.StringVar(&replay.scope, "scope", "all", "turn selection scope: all or shadow")
		flags.StringVar(&replay.since, "since", "", "earliest stop timestamp (RFC3339, YYYY-MM-DD, or unix seconds; intersects with explicit --days)")
		flags.Float64Var(&replay.days, "days", 30, "days to include")
		flags.IntVar(&replay.limit, "limit", 40, "newest turns to replay")
		flags.BoolVar(&replay.show, "show", false, "show each turn")
		flags.BoolVar(&replay.judge, "judge", false, "grade predictions with a model")
	case "ignore":
		minimum, maximum = 1, len(args)
		flags.StringVar(&reason, "reason", "test", "why to exclude the session")
	case "prune":
		flags.Float64Var(&reportDays, "days", 90, "drop events older than this many days (always keeps ignore records)")
		flags.BoolVar(&dryRun, "dry-run", false, "preview how many events would be dropped without modifying files")
	case "seed":
		flags.Float64Var(&seedDays, "days", 30, "days of Claude Code transcripts to scan")
	case "hook":
		flags.StringVar(&source, "source", "", "harness name")
		flags.StringVar(&event, "event", "", "hook event override")
		flags.String("marker", "", "installed hook marker")
	case "worker", "notify":
		minimum, maximum = 1, 1
	case "accepted":
		minimum, maximum = 1, 1
		flags.StringVar(&via, "via", "", "how the suggestion was taken")
		flags.StringVar(&source, "source", "", "known source")
	case "last", "paste":
		flags.StringVar(&source, "source", "", "only show this source")
		flags.Float64Var(&maxAge, "max-age", 1800, "maximum age in seconds")
		if cmd == "last" {
			flags.BoolVar(&asJSON, "json", false, "print a JSON object")
		}
	case "history", "model", "judge":
		maximum = 1
	case "native":
		maximum = len(args)
	case "models":
		maximum = 1
		flags.StringVar(&provider, "provider", "", "list models from a specific provider (e.g. magpie, custom, openai)")
		flags.BoolVar(&all, "all", false, "show all models")
	case "probe":
		maximum = len(args)
		flags.IntVar(&runs, "runs", 1, "number of predictions per model")
	}
	positional, err := parseOptions(flags, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(commandUsage(cmd))
		flags.SetOutput(os.Stdout)
		flags.PrintDefaults()
		return 0
	}
	if err == nil {
		switch {
		case len(positional) < minimum || len(positional) > maximum:
			err = fmt.Errorf("unexpected number of positional arguments")
		case cmd == "hook" && !setFlag(flags, "source"):
			err = fmt.Errorf("the following arguments are required: --source")
		case (cmd == "install" || cmd == "uninstall") && setFlag(flags, "only") && len(commaList(only)) == 0:
			err = fmt.Errorf("--only requires at least one target")
		case cmd == "notify" && !includes([]string{"on", "off"}, positional[0]):
			err = fmt.Errorf("notify state must be on or off")
		case cmd == "native":
			err = validNativeCommand(positional)
		case (cmd == "prune" || cmd == "doctor" || cmd == "report") && validatePositiveDays(reportDays) != nil:
			err = validatePositiveDays(reportDays)
		case cmd == "report" && validateNonNegativeInt("show", show) != nil:
			err = validateNonNegativeInt("show", show)
		case cmd == "seed" && validatePositiveDays(seedDays) != nil:
			err = validatePositiveDays(seedDays)
		case cmd == "replay" && validatePositiveDays(replay.days) != nil:
			err = validatePositiveDays(replay.days)
		case cmd == "replay" && validateNonNegativeInt("limit", replay.limit) != nil:
			err = validateNonNegativeInt("limit", replay.limit)
		case cmd == "probe" && runs <= 0:
			err = fmt.Errorf("--runs must be a positive integer, got %d", runs)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "next-prompt %s: error: %s\n", cmd, err)
		return 2
	}
	if cmd == "version" {
		fmt.Println("next-prompt", resolveVersion())
		return 0
	}

	a, err := newApp()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	status := 0
	switch cmd {
	case "setup":
		setupOpts.dualAuthSet = setFlag(flags, "dual-auth")
		err = a.setup(setupOpts)
	case "install", "uninstall":
		err = a.install(only, cmd == "uninstall")
	case "status":
		err = a.status()
	case "doctor":
		status, err = a.doctor(reportDays, doctorProbe)
	case "native":
		err = a.native(positional)
	case "report":
		err = a.report(reportDays, show, all, judge)
	case "replay":
		replay.daysSet = setFlag(flags, "days")
		err = a.replay(replay)
	case "ignore":
		err = a.ignore(positional, reason)
	case "prune":
		err = a.prune(reportDays, dryRun)
	case "seed":
		err = a.seed(seedDays)
	case "hook":
		a.hook(source, event, os.Stdin, os.Stdout)
	case "worker":
		a.worker(positional[0])
	case "turn-start":
		a.adapterStart(os.Stdin, os.Stdout)
	case "turn":
		a.adapterEnd(os.Stdin, os.Stdout)
	case "accepted":
		err = a.accepted(positional[0], via, source)
	case "last":
		status, err = a.last(maxAge, source, asJSON)
	case "paste":
		status, err = a.paste(maxAge, source)
	case "off", "on":
		err = a.toggle("disabled", cmd == "off")
		if err == nil {
			if cmd == "off" {
				fmt.Println("paused")
			} else if _, _, envVar := a.pauseDetail(); envVar != "" {
				fmt.Printf("enabled (warning: %s is still set in the environment, so next-prompt remains paused until it is unset)\n", envVar)
			} else {
				fmt.Println("enabled")
			}
		}
	case "notify":
		err = a.toggle("notify", positional[0] == "on")
		if err == nil {
			fmt.Println(notifyStatusLine(runtime.GOOS, positional[0]))
		}
	case "history":
		err = a.history(positional)
	case "model", "judge":
		err = a.model(cmd, positional)
	case "models":
		err = a.models(positional, provider, all)
	case "probe":
		err = a.probe(positional, runs)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return status
}

// Python's CLI accepts named options before or after positional arguments.
func parseOptions(flags *flag.FlagSet, args []string) ([]string, error) {
	var options, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		options = append(options, arg)
		name, _, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		f := flags.Lookup(name)
		if f == nil || inline {
			continue
		}
		if isBool, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && isBool.IsBoolFlag() {
			continue
		}
		if i+1 == len(args) {
			return nil, fmt.Errorf("argument %s: expected one argument", arg)
		}
		i++
		options = append(options, args[i])
	}
	return positional, flags.Parse(options)
}

func commandUsage(cmd string) string {
	switch cmd {
	case "native":
		return "usage: next-prompt native [<source> <respect|shadow|override|default>]"
	case "notify":
		return "usage: next-prompt notify <on|off>"
	case "ignore":
		return "usage: next-prompt ignore [options] <session-id>..."
	case "accepted":
		return "usage: next-prompt accepted [options] <stop-id>"
	case "model":
		return "usage: next-prompt model [<id[,fallback...]|default|off|none>]"
	case "judge":
		return "usage: next-prompt judge [<id[,fallback...]|default|off|none>]"
	case "history":
		return "usage: next-prompt history [<recall|none|hook>]"
	case "models":
		return "usage: next-prompt models [options] [<filter>]"
	case "probe":
		return "usage: next-prompt probe [options] [<id>...]"
	case "worker":
		return "usage: next-prompt worker <job-file>"
	default:
		return fmt.Sprintf("usage: next-prompt %s [options]", cmd)
	}
}

func notifyStatusLine(goos, state string) string {
	if goos == "windows" && state == "on" {
		return "notifications on (warning: desktop notifications are not supported on Windows and have no effect)"
	}
	return "notifications " + state
}

func validatePositiveDays(days float64) error {
	if math.IsNaN(days) || math.IsInf(days, 0) || days <= 0 {
		return fmt.Errorf("--days must be a finite positive number, got %v", days)
	}
	return nil
}

func validateNonNegativeInt(name string, v int) error {
	if v < 0 {
		return fmt.Errorf("--%s must be non-negative, got %d", name, v)
	}
	return nil
}

func dedupeStrings(items []string) []string {
	if len(items) <= 1 {
		return items
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func setFlag(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func adapterInput(input io.Reader) (record, error) {
	turn, err := readObject(input, false)
	if err != nil {
		return nil, err
	}
	host := copyRecord(object(turn["host"]))
	host["adapter"] = true
	turn["host"] = host
	return turn, nil
}

func (a app) adapterStart(input io.Reader, output io.Writer) {
	if a.paused() {
		return
	}
	a.logError("turn-start", a.handleAdapterStart(input, output))
}

func isOrchestratedAdapter(turn record) bool {
	if isOrchestrated(object(turn["host"])) {
		return true
	}
	// Primary Confer ancestry coverage lives in hooks and shims; checking procHost here
	// also guards direct Confer-spawned adapter CLI invocations whose JSON omits chain.
	_, procHost := hostInfo(str(turn["source"]))
	return isOrchestrated(procHost)
}

func (a app) handleAdapterStart(input io.Reader, output io.Writer) error {
	turn, err := adapterInput(input)
	if err != nil {
		return err
	}
	sid := stringOr(turn["sid"], "unknown")
	if isOrchestratedAdapter(turn) {
		return writeJSON(output, clear(sid, "orchestrated"))
	}
	cfg, _ := a.loadConfig()
	if policy, _ := resolveNativePolicy(cfg, entryAdapter, str(turn["source"]), object(turn["host"])); policy == nativeRespect {
		// Zero writes: even a failed reply is not logged.
		_ = writeJSON(output, clear(sid, "native_respected"))
		return nil
	}
	if err := a.ensureDirs(); err != nil {
		return err
	}
	message, err := a.turnStarted(turn)
	if err != nil {
		return err
	}
	return writeJSON(output, message)
}

func (a app) adapterEnd(input io.Reader, output *os.File) {
	sent := false
	deliver := func(message record) (bool, error) {
		if err := writeJSON(output, message); err != nil {
			return false, err
		}
		sent = true
		_ = output.Close()
		return message["type"] == "suggestion", nil
	}
	if a.paused() {
		_, _ = deliver(clear(nil, "disabled"))
		return
	}
	var sid any
	err := a.handleAdapterEnd(input, &sid, deliver)
	a.logError("turn", err)
	if !sent {
		_, _ = deliver(clear(sid, "error"))
	}
}

func (a app) handleAdapterEnd(input io.Reader, sid *any, deliver deliverMessage) error {
	turn, err := adapterInput(input)
	if err != nil {
		return err
	}
	*sid = stringOr(turn["sid"], "unknown")
	if isOrchestratedAdapter(turn) {
		_, err := deliver(clear(*sid, "orchestrated"))
		return err
	}
	silent, _ := a.loadConfig()
	policy, _ := resolveNativePolicy(silent, entryAdapter, str(turn["source"]), object(turn["host"]))
	if policy == nativeRespect {
		// Zero writes and no model call: even a failed reply is not logged.
		_, _ = deliver(clear(*sid, "native_respected"))
		return nil
	}
	if err := a.ensureDirs(); err != nil {
		return err
	}
	cfg := a.config()
	stop, err := a.recordTurnEnd(turn, cfg)
	if err != nil {
		return err
	}
	var transcript []string
	for _, prompt := range list(turn["transcript_prompts"]) {
		if text := str(prompt); text != "" {
			transcript = append(transcript, text)
		}
	}
	history := messageRecords(list(turn["history"]), true)
	if policy == nativeShadow {
		// The host keeps its own UI: reply at once and predict in a detached worker.
		if !truthy(stop["skip"]) {
			a.logError("turn.shadow_worker", a.startWorker(job{Stop: stop, Transcript: transcript, History: history, Shadow: true}))
		}
		_, err := deliver(clear(*sid, "native_shadow"))
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), adapterPredictionLimit)
	defer cancel()
	return a.suggest(ctx, stop, cfg, transcript, history, deliveryUI, deliver, nil)
}

func (a app) history(order []string) error {
	if len(order) > 0 {
		var providers []string
		if !includes([]string{"none", "hook", ""}, strings.ToLower(trim(order[0]))) {
			providers = dedupeStrings(commaList(order[0]))
			if len(providers) == 0 {
				return errors.New("invalid history provider list (expected recall, none, or hook)")
			}
			var unknown []string
			for _, name := range providers {
				if name != "recall" {
					unknown = append(unknown, name)
				}
			}
			if len(unknown) > 0 {
				return fmt.Errorf("unknown provider(s): %s (known: recall)", strings.Join(unknown, ", "))
			}
		}
		if providers == nil {
			providers = []string{}
		}
		if err := a.updateConfig("history", providers); err != nil {
			return err
		}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	fmt.Println("session history: " + strings.Join(append(historyOrder(cfg), "the hooks' own log"), ", "))
	return nil
}
