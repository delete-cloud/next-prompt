package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestGoreleaserChangelogExcludeRegex(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var pattern string
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- '^(") && strings.HasSuffix(trimmed, "'") {
			pattern = strings.TrimSuffix(strings.TrimPrefix(trimmed, "- '"), "'")
			break
		}
	}
	if pattern == "" {
		t.Fatalf("expected conventional-commit exclude pattern in .goreleaser.yaml")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("invalid regex %q: %v", pattern, err)
	}
	for _, excluded := range []string{"docs: update", "docs(setup): add magpie", "test(unit): add cases", "chore!: bump", "ci(release): update actions"} {
		if !re.MatchString(excluded) {
			t.Errorf("expected %q to be excluded by %q", excluded, pattern)
		}
	}
	for _, included := range []string{"feat: add doctor", "fix(hook): skip confer", "perf: faster tail", "refactor(report): split shadow", "build: go 1.27"} {
		if re.MatchString(included) {
			t.Errorf("expected %q to be included in changelog, matched %q", included, pattern)
		}
	}
}

func TestWorkflowsPinnedActionV7AndGo127(t *testing.T) {
	for _, rel := range []string{".github/workflows/ci.yml", ".github/workflows/release.yml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, forbidden := range []string{"actions/checkout@v4", "actions/setup-go@v5", "actions/setup-node@v4", "goreleaser/goreleaser-action@v6", "go-version: stable"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s still contains %q", rel, forbidden)
			}
		}
		for _, required := range []string{"actions/checkout@v7", "actions/setup-go@v7", "actions/setup-node@v7", "goreleaser/goreleaser-action@v7", "go-version: '1.27.x'"} {
			if !strings.Contains(text, required) {
				t.Errorf("%s missing expected %q", rel, required)
			}
		}
	}
	gomod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gomod), "go 1.21") {
		t.Errorf("go.mod should keep go 1.21 minimum compatibility")
	}
}

func TestV019WindowsE2EScriptClearsLodyOverrides(t *testing.T) {
	scriptPath := filepath.Join("..", "..", ".github", "scripts", "test-windows-e2e.ps1")
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", scriptPath, err)
	}
	text := string(data)
	for _, envVar := range []string{
		"Env:NEXT_PROMPT_LODY_RUNTIMES",
		"Env:NEXT_PROMPT_LODY_ACP_BIN",
		"Env:NP_SHADOW_LODY_RUNTIMES",
		"Env:NP_SHADOW_LODY_ACP_BIN",
	} {
		if !strings.Contains(text, envVar) {
			t.Errorf("%s does not clear %s", scriptPath, envVar)
		}
	}
}

func TestCIReleaseAndWindowsE2EGates(t *testing.T) {
	readRepoFile := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}

	ci := readRepoFile(".github/workflows/ci.yml")
	if strings.Contains(ci, "bin/agy") || strings.Contains(ci, "paste-next-prompt.sh.in") {
		t.Errorf("ci.yml still references removed legacy scripts:\n%s", ci)
	}
	for _, want := range []string{
		`workflow_dispatch:`,
		`gofmt -l .`,
		`for f in bin/np-t3 raycast/paste-next-prompt.sh tests/run.sh; do`,
		`sh -n "$f"`,
		`node tests/test_t3_patch.mjs .`,
		`github.event.pull_request.head.repo.full_name == github.repository`,
		`fromJSON('["self-hosted","macOS","ARM64"]')`,
		`|| 'macos-latest'`,
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml missing %q", want)
		}
	}

	release := readRepoFile(".github/workflows/release.yml")
	for _, want := range []string{
		`for f in bin/np-t3 raycast/paste-next-prompt.sh tests/run.sh; do`,
		`sh -n "$f"`,
		`sh tests/run.sh`,
	} {
		if !strings.Contains(release, want) {
			t.Errorf("release.yml missing %q", want)
		}
	}

	ps1 := readRepoFile(".github/scripts/test-windows-e2e.ps1")
	for _, want := range []string{
		`finally`,
		`savedEnv`,
		`cmd.exe`,
		`win-cmd-devin`,
		`runtime\launchers\lody\agy.cmd`,
		`runtime\launchers\lody\devin.cmd`,
		`runtime\launchers\np-claude.cmd`,
		`runtime\launchers\np-acp.cmd`,
		`runtime\launchers\agy.cmd`,
		`runtime\launchers\devin.cmd`,
		`runtime\launchers\claude-np.cmd`,
		`NEXT_PROMPT_DISABLE`,
	} {
		if !strings.Contains(ps1, want) {
			t.Errorf("test-windows-e2e.ps1 missing %q", want)
		}
	}
}
