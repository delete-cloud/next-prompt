package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/engine"
	"github.com/delete-cloud/next-prompt/internal/eval"
	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/shim"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type invocation struct {
	min, max int // positional bounds, -1 means no upper bound
	validate func([]string) error
	run      func(store.App, []string) (int, error)
	forward  func([]string) int // proxies own everything after the wrapper options
}

func simple(fn func(store.App) error) invocation {
	return invocation{run: func(a store.App, _ []string) (int, error) { return 0, fn(a) }}
}

func statusCommand(f *flag.FlagSet) invocation {
	jsonOut := f.Bool("json", false, "print machine-readable status and provider configuration (never prints API keys)")
	return simple(func(a store.App) error {
		if *jsonOut {
			return statusJSON(a)
		}
		return status(a)
	})
}

func setupCommand(flags *flag.FlagSet) invocation {
	var opts setupOptions
	flags.StringVar(&opts.provider, "provider", "", "model provider (magpie, custom, openai, anthropic, deepseek, openrouter, google, moonshot, zai, ollama)")
	flags.StringVar(&opts.protocol, "protocol", "", "wire protocol (chat, messages, responses, gemini)")
	flags.StringVar(&opts.baseURL, "base-url", "", "endpoint base URL")
	flags.StringVar(&opts.apiKey, "api-key", "", "API key (stored in 0600 config.json)")
	flags.StringVar(&opts.apiKeyEnv, "api-key-env", "", "save the key from this environment variable")
	flags.BoolVar(&opts.apiKeyStdin, "api-key-stdin", false, "read API key from stdin (avoids shell history/argv)")
	flags.BoolVar(&opts.clearAPIKey, "clear-api-key", false, "clear any saved API key for this provider")
	flags.BoolVar(&opts.dualAuth, "dual-auth", false, "send both Authorization Bearer and x-api-key headers")
	flags.StringVar(&opts.model, "model", "", "model ID or comma-separated fallback chain")
	flags.BoolVar(&opts.noProbe, "no-probe", false, "skip the live test prediction before saving")
	flags.BoolVar(&opts.force, "force", false, "save configuration even if the live probe fails")
	flags.BoolVar(&opts.install, "install", false, "run next-prompt install after saving configuration")
	return simple(func(a store.App) error {
		opts.dualAuthSet = setFlag(flags, "dual-auth")
		return setup(a, opts)
	})
}

func installCommand(f *flag.FlagSet) invocation {
	only := f.String("only", "", "comma-separated install targets (claude,codex,devin,agy,lody,paseo,herdr,alma,t3,runtime)")
	isUninstall := f.Name() == "uninstall"
	var refresh *bool
	if !isUninstall {
		refresh = f.Bool("refresh", false, "refresh only already-installed managed integrations without enabling new hosts")
	}
	return invocation{
		validate: func([]string) error {
			if setFlag(f, "only") && len(store.CommaList(*only)) == 0 {
				return errors.New("--only requires at least one target")
			}
			return nil
		},
		run: func(a store.App, _ []string) (int, error) {
			if refresh != nil && *refresh {
				return 0, install.Refresh(a, *only)
			}
			return 0, install.Install(a, *only, isUninstall)
		},
	}
}

func checkDays(days *float64) func([]string) error {
	return func([]string) error { return eval.ValidatePositiveDays(*days) }
}

func doctorCommand(f *flag.FlagSet) invocation {
	probe := f.Bool("probe", false, "run a live test prediction against the configured model")
	days := f.Float64("days", 7, "days of history to inspect")
	return invocation{validate: checkDays(days), run: func(a store.App, _ []string) (int, error) { return doctor(a, *days, *probe) }}
}

func toggleCommand(f *flag.FlagSet) invocation {
	cmd := f.Name()
	return simple(func(a store.App) error {
		err := a.Toggle("disabled", cmd == "off")
		if err == nil {
			engine.SyncHerdrPaused(a)
			if cmd == "off" {
				fmt.Println("paused")
			} else if _, _, envVar := pauseDetail(a); envVar != "" {
				fmt.Printf("enabled (warning: %s is still set in the environment, so next-prompt remains paused until it is unset)\n", envVar)
			} else {
				fmt.Println("enabled")
			}
		}
		return err
	})
}

func nativeCommand(*flag.FlagSet) invocation {
	return invocation{max: -1, validate: store.ValidNativeCommand, run: func(a store.App, args []string) (int, error) { return 0, a.Native(args) }}
}

func checkMaxAge(age *float64) func([]string) error {
	return func([]string) error {
		if math.IsNaN(*age) || math.IsInf(*age, 0) || *age <= 0 {
			return fmt.Errorf("--max-age must be a finite positive number, got %v", *age)
		}
		return nil
	}
}

func suggestionCommand(f *flag.FlagSet) invocation {
	source := f.String("source", "", "only show this source")
	terminal := f.String("terminal", "", "only match suggestions from this Herdr terminal/pane ID")
	age := f.Float64("max-age", 1800, "maximum age in seconds")
	if f.Name() == "paste" {
		clipboardOnly := f.Bool("clipboard-only", false, "copy to clipboard and record acceptance without pressing Cmd+V")
		return invocation{validate: checkMaxAge(age), run: func(a store.App, _ []string) (int, error) {
			return engine.PasteWithOptions(a, *age, *source, *terminal, *clipboardOnly)
		}}
	}
	json := f.Bool("json", false, "print a JSON object")
	return invocation{validate: checkMaxAge(age), run: func(a store.App, _ []string) (int, error) {
		return engine.LastForTerminal(a, *age, *source, *terminal, *json)
	}}
}

func notifyCommand(*flag.FlagSet) invocation {
	return invocation{min: 1, max: 1, validate: func(args []string) error {
		if args[0] != "on" && args[0] != "off" {
			return errors.New("notify state must be on or off")
		}
		return nil
	}, run: func(a store.App, args []string) (int, error) {
		err := a.Toggle("notify", args[0] == "on")
		if err == nil {
			fmt.Println(notifyStatusLine(runtime.GOOS, args[0]))
		}
		return 0, err
	}}
}

func modelCommand(f *flag.FlagSet) invocation {
	return invocation{max: 1, run: func(a store.App, args []string) (int, error) { return 0, engine.Model(a, f.Name(), args) }}
}

func modelsCommand(f *flag.FlagSet) invocation {
	provider := f.String("provider", "", "list models from a specific provider")
	all := f.Bool("all", false, "show all models")
	jsonOut := f.Bool("json", false, "print a JSON object")
	return invocation{max: 1, run: func(a store.App, args []string) (int, error) {
		return 0, engine.ModelsWithJSON(a, args, *provider, *all, *jsonOut)
	}}
}

func probeCommand(f *flag.FlagSet) invocation {
	runs := f.Int("runs", 1, "number of predictions per model")
	return invocation{max: -1, validate: func([]string) error {
		if *runs <= 0 {
			return fmt.Errorf("--runs must be a positive integer, got %d", *runs)
		}
		return nil
	}, run: func(a store.App, args []string) (int, error) { return 0, engine.Probe(a, args, *runs) }}
}

func historyCommand(*flag.FlagSet) invocation {
	return invocation{max: 1, run: func(a store.App, args []string) (int, error) { return 0, history(a, args) }}
}

func seedCommand(f *flag.FlagSet) invocation {
	days := f.Float64("days", 30, "days of Claude Code transcripts to scan")
	return invocation{validate: checkDays(days), run: func(a store.App, _ []string) (int, error) { return 0, engine.Seed(a, *days) }}
}

func reportCommand(f *flag.FlagSet) invocation {
	judge := f.Bool("judge", false, "grade predictions with a model")
	days := f.Float64("days", 7, "days to include")
	show := f.Int("show", 15, "latest pairs to print")
	all := f.Bool("all", false, "include headless runs")
	return invocation{validate: func([]string) error {
		if err := eval.ValidatePositiveDays(*days); err != nil {
			return err
		}
		return eval.ValidateNonNegativeInt("show", *show)
	}, run: func(a store.App, _ []string) (int, error) { return 0, eval.Report(a, *days, *show, *all, *judge) }}
}

func experienceCommand(f *flag.FlagSet) invocation {
	days := f.Float64("days", 7, "days of stops to include")
	html := f.String("html", "", "export anonymous aggregates to a new HTML file")
	cut := f.String("split", "", "split each filter version by stop time (RFC3339)")
	var split time.Time
	return invocation{validate: func([]string) error {
		if setFlag(f, "split") {
			t, err := time.Parse(time.RFC3339, *cut)
			if err != nil || t.IsZero() {
				return errors.New("--split requires an RFC3339 timestamp")
			}
			split = t
		}
		if setFlag(f, "html") && strings.TrimSpace(*html) == "" {
			return errors.New("--html requires a path")
		}
		return eval.ValidatePositiveDays(*days)
	}, run: func(a store.App, _ []string) (int, error) {
		return 0, eval.Experience(a, *days, split, *html)
	}}
}

func replayCommand(flags *flag.FlagSet) invocation {
	var opts eval.ReplayOptions
	flags.StringVar(&opts.Models, "models", "", "comma-separated model IDs for a new replay")
	flags.StringVar(&opts.Run, "run", "", "read an existing run")
	flags.StringVar(&opts.Scope, "scope", "all", "turn selection scope: all or shadow")
	flags.StringVar(&opts.Since, "since", "", "start at RFC3339, YYYY-MM-DD or Unix seconds (intersects with explicit --days)")
	flags.Float64Var(&opts.Days, "days", 30, "days to include")
	flags.IntVar(&opts.Limit, "limit", 40, "newest turns to replay")
	flags.BoolVar(&opts.Show, "show", false, "show each turn")
	flags.BoolVar(&opts.Judge, "judge", false, "grade predictions with a model")
	return invocation{validate: func([]string) error {
		if err := eval.ValidatePositiveDays(opts.Days); err != nil {
			return err
		}
		return eval.ValidateNonNegativeInt("limit", opts.Limit)
	}, run: func(a store.App, _ []string) (int, error) {
		opts.DaysSet = setFlag(flags, "days")
		return 0, eval.Replay(a, opts)
	}}
}

func ignoreCommand(f *flag.FlagSet) invocation {
	reason := f.String("reason", "test", "why to exclude the session")
	return invocation{min: 1, max: -1, run: func(a store.App, args []string) (int, error) { return 0, a.Ignore(args, *reason) }}
}

func pruneCommand(f *flag.FlagSet) invocation {
	days := f.Float64("days", 90, "drop older events and keep all ignore records")
	dry := f.Bool("dry-run", false, "preview changes without modifying files")
	return invocation{validate: checkDays(days), run: func(a store.App, _ []string) (int, error) { return 0, a.Prune(*days, *dry) }}
}

func versionCommand(f *flag.FlagSet) invocation {
	check := f.Bool("check", false, "check GitHub Releases for a newer version (read-only)")
	return invocation{run: func(store.App, []string) (int, error) {
		fmt.Println("next-prompt", resolveVersion())
		if *check {
			if err := runUpdateCheck(os.Stdout, false); err != nil {
				return 1, err
			}
		}
		return 0, nil
	}}
}

func updateCommand(f *flag.FlagSet) invocation {
	check := f.Bool("check", false, "check GitHub Releases for a newer version without modifying files (default)")
	apply := f.Bool("apply", false, "download, verify SHA-256 checksum, replace standalone binary, and refresh integrations")
	jsonOut := f.Bool("json", false, "print machine-readable JSON output")
	return invocation{
		validate: func([]string) error {
			if *check && *apply {
				return errors.New("cannot combine --check and --apply")
			}
			return nil
		},
		run: func(store.App, []string) (int, error) {
			if *apply {
				if err := runUpdateApply(os.Stdout, *jsonOut); err != nil {
					return 1, err
				}
				return 0, nil
			}
			if err := runUpdateCheckWithFormat(os.Stdout, true, *jsonOut); err != nil {
				return 1, err
			}
			return 0, nil
		},
	}
}

func hookCommand(f *flag.FlagSet) invocation {
	source := f.String("source", "", "harness name (required)")
	event := f.String("event", "", "hook event override")
	f.String("marker", "", "installed hook marker")
	return invocation{validate: func([]string) error {
		if !setFlag(f, "source") {
			return errors.New("the following arguments are required: --source")
		}
		return nil
	}, run: func(a store.App, _ []string) (int, error) {
		engine.Hook(a, *source, *event, os.Stdin, os.Stdout)
		return 0, nil
	}}
}

func workerCommand(*flag.FlagSet) invocation {
	return invocation{min: 1, max: 1, run: func(a store.App, args []string) (int, error) { engine.Worker(a, args[0]); return 0, nil }}
}

func turnCommand(f *flag.FlagSet) invocation {
	return invocation{run: func(a store.App, _ []string) (int, error) {
		if f.Name() == "turn-start" {
			engine.AdapterStart(a, os.Stdin, os.Stdout)
		} else {
			engine.AdapterEnd(a, os.Stdin, os.Stdout)
		}
		return 0, nil
	}}
}

func acceptedCommand(f *flag.FlagSet) invocation {
	via := f.String("via", "", "how the suggestion was taken")
	source := f.String("source", "", "known source")
	return invocation{min: 1, max: 1, run: func(a store.App, args []string) (int, error) { return 0, engine.Accepted(a, args[0], *via, *source) }}
}

func proxyCommand(f *flag.FlagSet) invocation {
	if f.Name() == "claude-shim" {
		return invocation{forward: shim.RunClaude}
	}
	return invocation{forward: shim.BindACP(f)}
}

func notifyStatusLine(goos, state string) string {
	if goos == "windows" && state == "on" {
		return "notifications on (warning: desktop notifications are not supported on Windows and have no effect)"
	}
	return "notifications " + state
}

func history(a store.App, order []string) error {
	if len(order) > 0 {
		var providers []string
		if !slices.Contains([]string{"none", "hook", ""}, strings.ToLower(store.Trim(order[0]))) {
			providers = store.DedupeStrings(store.CommaList(order[0]))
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
		if err := a.UpdateConfig("history", providers); err != nil {
			return err
		}
	}
	cfg, err := a.LoadConfig()
	if err != nil {
		return err
	}
	fmt.Println("session history: " + strings.Join(append(engine.HistoryOrder(cfg), "the hooks' own log"), ", "))
	return nil
}
