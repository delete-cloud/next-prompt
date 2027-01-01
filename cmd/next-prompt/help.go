package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
)

type command struct {
	name, usage, summary, example string
	bind                          func(*flag.FlagSet) invocation
}

type commandGroup struct {
	title    string
	commands []command
}

var groups = []commandGroup{
	{"Setup & Integrations", []command{
		{"setup", "[options]", "Configure a provider, credentials and prediction model.", "setup --provider openai --api-key-stdin --model gpt-4o-mini", setupCommand},
		{"ui", "[--port <n>] [--no-open]", "Open a local browser UI for providers, API keys and models.", "ui --port 7777 --no-open", uiCommand},
		{"install", "[--only <targets>] [--refresh]", "Install hooks, launchers, plugins and mods (or refresh installed ones).", "install --refresh", installCommand},
		{"uninstall", "[--only <targets>]", "Remove managed integrations and restore wrapped agents.", "uninstall --only codex,herdr", installCommand},
		{"status", "[--json]", "Show active settings, integrations and recent activity.", "status --json", statusCommand},
		{"doctor", "[options]", "Check configuration, integrations and delivery.", "doctor --days 14 --probe", doctorCommand},
	}},
	{"Daily Controls", []command{
		{"on", "", "Resume suggestions.", "on", toggleCommand},
		{"off", "", "Pause suggestions.", "off", toggleCommand},
		{"native", "[<source> <respect|shadow|override|default>]", "Inspect or set a source's native suggestion policy.", "native claude shadow", nativeCommand},
		{"last", "[options]", "Print the latest fresh suggestion.", "last --json --source codex --terminal t7", suggestionCommand},
		{"paste", "[options]", "Copy the latest suggestion and paste it on macOS.", "paste --terminal t7 --clipboard-only", suggestionCommand},
		{"notify", "<on|off>", "Toggle desktop notifications for hooks.", "notify on", notifyCommand},
	}},
	{"Models & History", []command{
		{"model", "[<id[,fallback...]|default|off|none>]", "Show or change the prediction model chain.", "model openai:gpt-4o-mini", modelCommand},
		{"models", "[options] [<filter>]", "List available models, optionally filtered by name.", "models --provider openai gpt", modelsCommand},
		{"judge", "[<id[,fallback...]|default|off|none>]", "Show or change the evaluation model chain.", "judge default", modelCommand},
		{"probe", "[options] [<id>...]", "Test prediction quality and latency.", "probe --runs 3", probeCommand},
		{"history", "[<recall|none|hook>]", "Show or change the session history source.", "history recall", historyCommand},
		{"seed", "[options]", "Collect writing samples from Claude Code transcripts.", "seed --days 14", seedCommand},
	}},
	{"Evaluation & Maintenance", []command{
		{"report", "[options]", "Summarize prediction accuracy, usage and acceptance.", "report --days 14 --show 10", reportCommand},
		{"experience", "[options]", "Review handoff, text matches, fallback, latency and filters offline.", "experience --days 14 --html experience.html", experienceCommand},
		{"replay", "(--models <a,b> | --run <name>) [options]", "Compare models on past turns or inspect a saved run.", "replay --models openai:gpt-4o-mini,openai:gpt-4o --limit 10", replayCommand},
		{"ignore", "[options] <session-id>...", "Exclude sessions from style samples and evaluation.", "ignore --reason demo 3f4b2a", ignoreCommand},
		{"prune", "[options]", "Compact old events while preserving ignore records.", "prune --days 90 --dry-run", pruneCommand},
		{"version", "[--check]", "Print the binary version (optionally check for updates).", "version --check", versionCommand},
		{"update", "[--check | --apply] [--json]", "Check for a newer release, or verify and apply a standalone update.", "update --check", updateCommand},
	}},
	{"Host Adapters & Internal", []command{
		{"hook", "--source <name> [options]", "Read a host hook event from stdin.", "hook --source codex < event.json", hookCommand},
		{"worker", "<job-file>", "Run a detached prediction job.", "worker job.json", workerCommand},
		{"turn-start", "", "Read a turn start from stdin and clear the prior suggestion.", "turn-start < start.json", turnCommand},
		{"turn", "", "Read a completed turn from stdin and return a suggestion or clear event.", "turn < turn.json", turnCommand},
		{"accepted", "[options] <stop-id>", "Record acceptance of a suggestion.", "accepted 9ec3fa --via paste", acceptedCommand},
		{"acp-shim", "--real <path> [options] [--] [args...]", "Launch a managed ACP agent.", "acp-shim --real /opt/bin/agent -- acp", proxyCommand},
		{"np-acp", "[--source <name>] [--] <command> [args...]", "Run a custom ACP agent through the proxy.", "np-acp --source goose -- goose acp", proxyCommand},
		{"claude-shim", "[args...]", "Proxy Claude Code stream-json and forward other arguments.", "claude-shim --version", proxyCommand},
	}},
}

func rootHelp(w io.Writer) {
	fmt.Fprintln(w, "Usage: next-prompt <command> [options]")
	for _, group := range groups {
		fmt.Fprintf(w, "\n%s\n", group.title)
		for _, cmd := range group.commands {
			fmt.Fprintf(w, "  %-13s %s\n", cmd.name, cmd.summary)
		}
	}
	fmt.Fprintln(w, "\nRun 'next-prompt <command> --help' or 'next-prompt help <command>' for flags and examples.")
}

func (c command) help(w io.Writer, flags *flag.FlagSet) {
	fmt.Fprintf(w, "Usage: %s\n\n%s\n", strings.TrimSpace("next-prompt "+c.name+" "+c.usage), c.summary)
	fmt.Fprintln(w, "\nFlags:")
	flags.VisitAll(func(f *flag.Flag) {
		name, usage := flag.UnquoteUsage(f)
		if name != "" {
			name = " " + name
		}
		if f.DefValue != "" && f.DefValue != "false" {
			usage += " (default " + f.DefValue + ")"
		}
		label := "--" + f.Name + name
		line := ""
		for _, word := range strings.Fields(usage) {
			if len(line)+1+len(word) > 53 {
				fmt.Fprintf(w, "  %-24s %s\n", label, line)
				label, line = "", ""
			}
			if line != "" {
				line += " "
			}
			line += word
		}
		fmt.Fprintf(w, "  %-24s %s\n", label, line)
	})
	if c.name == "claude-shim" {
		fmt.Fprintln(w, "  (all arguments are forwarded to Claude Code; use 'next-prompt help claude-shim' for this help)")
	} else {
		fmt.Fprintln(w, "  -h, --help               Show this help.")
	}
	fmt.Fprintf(w, "\nExample:\n  next-prompt %s\n", c.example)
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || (args[0] == "help" && len(args) == 1) {
		rootHelp(os.Stdout)
		return 0
	}
	help := args[0] == "help"
	if help {
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: next-prompt help <command>")
			return 2
		}
		if args[1] == "help" || args[1] == "--help" || args[1] == "-h" {
			rootHelp(os.Stdout)
			return 0
		}
		args = args[1:]
	}
	for _, group := range groups {
		for _, cmd := range group.commands {
			if cmd.name == args[0] {
				return cmd.execute(args[1:], help)
			}
		}
	}
	fmt.Fprintf(os.Stderr, "next-prompt: error: unknown command %q\n", args[0])
	return 2
}

// Bind a fresh flag set and its captured options for each invocation. Help and
// validation finish before opening the data directory or launching an agent.
func (c command) execute(args []string, help bool) int {
	flags := flag.NewFlagSet(c.name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	inv := c.bind(flags)
	if help || (c.name != "claude-shim" && len(args) > 0 && (args[0] == "--help" || args[0] == "-h")) {
		c.help(os.Stdout, flags)
		return 0
	}
	if inv.forward != nil {
		flags.Usage = func() { c.help(os.Stdout, flags) }
		return inv.forward(args)
	}
	positional, err := parseOptions(flags, args)
	if errors.Is(err, flag.ErrHelp) {
		c.help(os.Stdout, flags)
		return 0
	}
	if err == nil {
		if len(positional) < inv.min || inv.max >= 0 && len(positional) > inv.max {
			err = errors.New("unexpected number of positional arguments")
		} else if inv.validate != nil {
			err = inv.validate(positional)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "next-prompt %s: error: %s\n", c.name, err)
		return 2
	}
	install.BuildVersion = resolveVersion()
	var a store.App
	if c.name != "version" && c.name != "update" {
		a, err = store.NewApp()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	code, err := inv.run(a, positional)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return code
}

// Accept named options before or after positional arguments.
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

func setFlag(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
