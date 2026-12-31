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

	"github.com/delete-cloud/next-prompt/internal/store"
)

// Independent inventory catches missing, duplicated and misgrouped commands.
var helpGroups = []struct{ title, names string }{
	{"Setup & Integrations", "setup ui install uninstall status doctor"},
	{"Daily Controls", "on off native last paste notify"},
	{"Models & History", "model models judge probe history seed"},
	{"Evaluation & Maintenance", "report experience replay ignore prune version update"},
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
	for _, cmd := range []string{"install", "uninstall"} {
		code, out := runRuntimeCLI(t, cmd, "--help")
		if code != 0 || !strings.Contains(out, "herdr,alma") {
			t.Errorf("%s --help missing herdr or alma target (code=%d):\n%s", cmd, code, out)
		}
	}
}

func TestCommandFlagSets(t *testing.T) {
	allowed := map[string]string{
		"setup":   "api-key api-key-env api-key-stdin base-url clear-api-key dual-auth force install model no-probe protocol provider",
		"install": "only refresh", "uninstall": "only", "status": "json", "doctor": "days probe",
		"last": "json max-age source terminal", "paste": "clipboard-only max-age source terminal", "models": "all json provider", "probe": "runs", "seed": "days",
		"report": "all days judge show", "experience": "days html split", "replay": "days judge limit models run scope show since", "ignore": "reason", "prune": "days dry-run", "version": "check", "update": "apply check json",
		"hook": "event marker source", "accepted": "source via", "acp-shim": "always real runner source", "np-acp": "source", "ui": "no-open port",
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
	for _, args := range [][]string{{"help", "unknown"}, {"unknown"}, {"help", "setup", "extra"}, {"last", "--days", "3"}, {"last", "--clipboard-only"}, {"paste", "--json"}, {"model", "--provider", "custom"}, {"version", "--all"}, {"update", "--all"}, {"update", "--check", "--apply"}, {"uninstall", "--refresh"}, {"status", "--probe"}, {"report", "--limit", "1"}, {"experience", "--split", "bad"}, {"experience", "--html="}, {"setup", "--bogus"}, {"replay", "--show=15"}} {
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

func TestSuggestionMaxAgeValidation(t *testing.T) {
	data := filepath.Join(t.TempDir(), "absent")
	t.Setenv("NEXT_PROMPT_HOME", data)
	for _, cmd := range []string{"last", "paste"} {
		for _, bad := range []string{"NaN", "Inf", "+Inf", "-Inf", "0", "-1", "-0.5"} {
			t.Run(cmd+"_"+bad, func(t *testing.T) {
				code, out := runRuntimeCLI(t, cmd, "--max-age", bad)
				if code != 2 || !strings.Contains(out, "--max-age must be a finite positive number") {
					t.Fatalf("%s --max-age %s = (code %d, %q), want exit 2 with finite positive error", cmd, bad, code, out)
				}
			})
		}
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("invalid --max-age touched the data directory: %v", err)
	}
}

func TestLastAndPasteTerminalFlagsCLI(t *testing.T) {
	data := t.TempDir()
	t.Setenv("NEXT_PROMPT_HOME", data)
	t.Setenv("NEXT_PROMPT_DISABLE", "")
	t.Setenv("NP_SHADOW_DISABLE", "")

	// Seed two terminals in events.jsonl via store.App.
	a := store.App{Home: t.TempDir(), Data: data}
	if err := a.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := store.Timestamp(time.Now())
	if err := a.Append(
		store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s1", "stop_id": "st-t1", "ts": now - 10,
			"cwd": "/repo/one", "assistant": "done 1", "host": store.Record{"host": "herdr", "env": map[string]any{"HC_TERMINAL_ID": "t1"}}},
		store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s1", "stop_id": "st-t1", "ts": now - 9, "text": "suggestion for t1"},
		store.Record{"v": 1, "kind": "stop", "source": "codex", "sid": "s2", "stop_id": "st-t2", "ts": now - 5,
			"cwd": "/repo/two", "assistant": "done 2", "host": store.Record{"host": "herdr", "env": map[string]any{"HERDR_PANE_ID": "t2"}}},
		store.Record{"v": 1, "kind": "prediction", "source": "codex", "sid": "s2", "stop_id": "st-t2", "ts": now - 4, "text": "suggestion for t2"},
	); err != nil {
		t.Fatal(err)
	}

	if code, out := runRuntimeCLI(t, "last", "--terminal", "t1"); code != 0 || strings.TrimSpace(out) != "suggestion for t1" {
		t.Fatalf("last --terminal t1 = (%d, %q), want (0, %q)", code, out, "suggestion for t1")
	}
	if code, out := runRuntimeCLI(t, "last", "--terminal", "t2", "--json"); code != 0 || !strings.Contains(out, `"text": "suggestion for t2"`) || !strings.Contains(out, `"/repo/two"`) {
		t.Fatalf("last --terminal t2 --json = (%d, %q)", code, out)
	}
	if code, out := runRuntimeCLI(t, "last", "--terminal", "t-missing"); code != 1 || out != "" {
		t.Fatalf("last --terminal t-missing = (%d, %q), want (1, empty)", code, out)
	}
	if code, out := runRuntimeCLI(t, "paste", "--terminal", "t-missing", "--clipboard-only"); code != 1 || !strings.Contains(out, "no fresh suggestion") {
		t.Fatalf("paste --terminal t-missing --clipboard-only = (%d, %q), want (1, no fresh suggestion)", code, out)
	}

	// Verify off/on syncs herdr/state.json paused flag when state.json exists.
	herdrDir := filepath.Join(data, "herdr")
	if err := os.MkdirAll(herdrDir, 0700); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(herdrDir, "state.json")
	if err := os.WriteFile(statePath, []byte(`{"v":1,"updated_at":1,"paused":false,"terminals":{}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out := runRuntimeCLI(t, "off"); code != 0 || strings.TrimSpace(out) != "paused" {
		t.Fatalf("off = (%d, %q)", code, out)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil || !strings.Contains(string(raw), `"paused": true`) {
		t.Fatalf("expected paused=true after off, err=%v raw=%q", err, string(raw))
	}
	if code, out := runRuntimeCLI(t, "on"); code != 0 || strings.TrimSpace(out) != "enabled" {
		t.Fatalf("on = (%d, %q)", code, out)
	}
	raw, err = os.ReadFile(statePath)
	if err != nil || !strings.Contains(string(raw), `"paused": false`) {
		t.Fatalf("expected paused=false after on, err=%v raw=%q", err, string(raw))
	}
}

func TestGoreleaserArchiveIncludesDocsAndAssets(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(repoRoot, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Parse entries under archives -> files.
	var patterns []string
	inArchives := false
	inFiles := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inArchives = trimmed == "archives:"
			inFiles = false
			continue
		}
		if inArchives && trimmed == "files:" {
			inFiles = true
			continue
		}
		if inFiles {
			if strings.HasPrefix(trimmed, "- ") {
				entry := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")), `"'`)
				patterns = append(patterns, entry)
			} else if strings.HasSuffix(trimmed, ":") {
				inFiles = false
			}
		}
	}
	if len(patterns) == 0 {
		t.Fatal("failed to parse archives.files from .goreleaser.yaml")
	}

	matched := make(map[string]int)
	for _, pat := range patterns {
		hits, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(pat)))
		if err != nil {
			t.Fatalf("invalid glob %q: %v", pat, err)
		}
		if len(hits) == 0 {
			t.Errorf("archives.files pattern %q matched no files", pat)
		}
		for _, h := range hits {
			rel, err := filepath.Rel(repoRoot, h)
			if err != nil {
				t.Fatal(err)
			}
			matched[filepath.ToSlash(rel)]++
		}
	}

	wantFiles := []string{
		"LICENSE",
		"README.md",
		"CHANGELOG.md",
		"docs/AGENT_SETUP.md",
		"docs/ARCHITECTURE.md",
		"docs/HOSTS.md",
		"docs/REFERENCE.md",
		"docs/assets/logo-dark.svg",
		"docs/assets/logo-light.svg",
		"docs/assets/preview-dark.svg",
		"docs/assets/preview-light.svg",
	}
	for _, want := range wantFiles {
		if matched[want] == 0 {
			t.Errorf(".goreleaser.yaml archives.files missing %q (patterns=%v)", want, patterns)
		}
		if matched[want] > 1 {
			t.Errorf(".goreleaser.yaml archives.files matched %q %d times (overlapping globs: %v)", want, matched[want], patterns)
		}
	}
}

func TestExperienceReadOnlyCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NEXT_PROMPT_HOME", dir)
	log := filepath.Join(dir, "events.jsonl")
	ignored := filepath.Join(dir, "ignored.json")
	data := `{"kind":"stop","stop_id":"a","sid":"excluded","ts":1}
{"kind":"stop","stop_id":"b","sid":"kept","ts":1}
{"kind":"prediction","stop_id":"b","filter":"none","ts":2}
`
	files := map[string]string{log: data, ignored: `{"v":1,"sids":["excluded"]}`}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	html := filepath.Join(t.TempDir(), "out.html")
	code, out := runRuntimeCLI(t, "experience", "--days", "100000", "--split", "2025-01-01T00:00:00Z", "--html", html)
	if code != 0 || !strings.Contains(out, "Stops 1 -> prediction 1") || !strings.Contains(out, "before/unversioned") {
		t.Fatalf("experience (%d) %s", code, out)
	}
	if b, err := os.ReadFile(html); err != nil || !strings.Contains(string(b), "silence/none") {
		t.Fatalf("export: %v", err)
	}
	if code, _ := runRuntimeCLI(t, "experience", "--html", log); code != 1 {
		t.Fatalf("log overwrite exit %d", code)
	}
	for path, body := range files {
		if b, err := os.ReadFile(path); err != nil || string(b) != body {
			t.Fatalf("changed %s: %v", path, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(files) {
		t.Fatalf("unexpected writes %v, %v", entries, err)
	}
}
