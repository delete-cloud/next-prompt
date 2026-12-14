package main

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Independent inventory catches missing, duplicated and misgrouped commands.
var helpGroups = []struct{ title, names string }{
	{"Setup & Integrations", "setup install uninstall status doctor"},
	{"Daily Controls", "on off native last paste notify"},
	{"Models & History", "model models judge probe history seed"},
	{"Evaluation & Maintenance", "report replay ignore prune version"},
	{"Host Adapters & Internal", "hook worker turn-start turn accepted acp-shim np-acp claude-shim"},
}

func TestGroupedRootHelp(t *testing.T) {
	code, root := runRuntimeCLI(t)
	if code != 0 || !strings.HasPrefix(root, "Usage: next-prompt ") || !strings.Contains(root, "Run 'next-prompt <command> --help' or 'next-prompt help <command>' for flags and examples.") {
		t.Fatalf("bad root help (%d)\n%s", code, root)
	}
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"help", "help"}, {"help", "--help"}, {"help", "-h"}} {
		if code, out := runRuntimeCLI(t, args...); code != 0 || out != root {
			t.Errorf("%q returned %d, %q", args, code, out)
		}
	}
	var got, want []string
	for _, g := range helpGroups {
		want = append(want, g.title)
		want = append(want, strings.Fields(g.names)...)
	}
	for _, line := range strings.Split(root, "\n") {
		if strings.HasPrefix(line, "  ") {
			got = append(got, strings.Fields(line)[0])
		} else if line != "" && !strings.HasPrefix(line, "Usage:") && !strings.HasPrefix(line, "Run ") {
			got = append(got, line)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("root help groups = %q, want %q", got, want)
	}
}

func TestCommandHelpAllForms(t *testing.T) {
	data := filepath.Join(t.TempDir(), "absent")
	t.Setenv("NEXT_PROMPT_HOME", data)
	for _, g := range helpGroups {
		for _, name := range strings.Fields(g.names) {
			t.Run(name, func(t *testing.T) {
				code, want := runRuntimeCLI(t, "help", name)
				if code != 0 || !strings.HasPrefix(want, "Usage: next-prompt "+name) || !strings.Contains(want, "\nFlags:\n") || !strings.Contains(want, "\nExample:\n  next-prompt "+name) {
					t.Fatalf("help %s = %d\n%s", name, code, want)
				}
				if name == "claude-shim" {
					return
				}
				for _, h := range []string{"--help", "-h"} {
					if code, out := runRuntimeCLI(t, name, h); code != 0 || out != want {
						t.Errorf("%s %s = %d\n%s", name, h, code, out)
					}
				}
			})
		}
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("help touched the data directory: %v", err)
	}
}

func TestCommandFlagSets(t *testing.T) {
	allowed := map[string]string{
		"setup":   "api-key api-key-env api-key-stdin base-url clear-api-key dual-auth force install model no-probe protocol provider",
		"install": "only", "uninstall": "only", "doctor": "days probe",
		"last": "json max-age source", "paste": "max-age source", "models": "all provider", "probe": "runs", "seed": "days",
		"report": "all days judge show", "replay": "days judge limit models run scope show since", "ignore": "reason", "prune": "days dry-run",
		"hook": "event marker source", "accepted": "source via", "acp-shim": "always real runner source", "np-acp": "source",
	}
	for _, group := range groups {
		for _, c := range group.commands {
			f := flag.NewFlagSet(c.name, flag.ContinueOnError)
			c.bind(f)
			var names []string
			f.VisitAll(func(v *flag.Flag) { names = append(names, v.Name) })
			if got := strings.Join(names, " "); got != allowed[c.name] {
				t.Errorf("%s flags %q, want %q", c.name, got, allowed[c.name])
			}
		}
	}
	for _, args := range [][]string{{"help", "unknown"}, {"unknown"}, {"help", "setup", "extra"}, {"last", "--days", "3"}, {"paste", "--json"}, {"model", "--provider", "custom"}, {"version", "--all"}, {"status", "--probe"}, {"report", "--limit", "1"}, {"setup", "--bogus"}, {"replay", "--show=15"}} {
		if code, out := runRuntimeCLI(t, args...); code != 2 || out == "" {
			t.Errorf("%q = %d, %q", args, code, out)
		}
	}
}

func TestHelpAfterFlagOrPositional(t *testing.T) {
	for _, args := range [][]string{{"hook", "--source", "codex", "-h"}, {"np-acp", "--source=custom", "--help"}, {"models", "gpt", "-h"}, {"setup", "--api-key", "fixture-secret", "--help"}} {
		_, want := runRuntimeCLI(t, "help", args[0])
		if code, out := runRuntimeCLI(t, args...); code != 0 || out != want {
			t.Errorf("help for %s changed after arguments (code %d)", args[0], code)
		}
	}
}

func TestE2ECommandHelpAndErrors(t *testing.T) {
	s := newE2ESandbox(t, "unused")
	for _, tc := range []struct {
		args string
		want string
		code int
	}{
		{"", "Setup & Integrations", 0}, {"-h", "Daily Controls", 0}, {"--help", "Models & History", 0}, {"help", "Host Adapters & Internal", 0},
		{"help help", "Setup & Integrations", 0}, {"help --help", "Daily Controls", 0}, {"help -h", "Models & History", 0},
		{"help setup", "--api-key-stdin", 0}, {"replay --help", "(default 40)", 0}, {"report -h", "(default 15)", 0},
		{"np-acp -h", "--source", 0}, {"help acp-shim", "--runner", 0}, {"help claude-shim", "stream-json", 0},
		{"help bogus", "unknown command", 2}, {"bogus", "unknown command", 2}, {"setup --days 7", "-days", 2}, {"paste --json", "-json", 2}, {"report --limit 3", "-limit", 2}, {"version --bad", "-bad", 2},
	} {
		code, out, stderr := s.runNP("", strings.Fields(tc.args)...)
		msg, other := out, stderr
		if tc.code != 0 {
			msg, other = stderr, out
		}
		if code != tc.code || other != "" || !strings.Contains(msg, tc.want) {
			t.Errorf("%q returned %d stdout=%q stderr=%q", tc.args, code, out, stderr)
		}
	}

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claudeName := "claude"
	if runtime.GOOS == "windows" {
		claudeName = "claude.exe"
	}
	fakeReal := filepath.Join(s.root, claudeName)
	copyExecutable(t, selfExe, fakeReal)
	for _, flagArg := range []string{"--help", "-h"} {
		code, out, stderr := s.runCommand(15*time.Second, "", s.binary, []string{"claude-shim", flagArg},
			"NEXT_PROMPT_CLAUDE_REAL="+fakeReal,
			"NP_E2E_HELPER=claude-agent",
		)
		want := "fake-claude " + flagArg
		if code != 0 || stderr != "" || out != want {
			t.Errorf("claude-shim %s = %d stdout=%q stderr=%q, want %q", flagArg, code, out, stderr, want)
		}
	}
}
