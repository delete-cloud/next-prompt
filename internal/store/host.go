package store

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	hostEnvValues = strings.Fields("LODY_SESSION_ID LODY_PARENT_SESSION_ID LODY_WORKSPACE_SESSION_ID PASEO_TERMINAL_ID HERDR_ENV HERDR_PANE_ID HC_TERMINAL_ID CLAUDE_CODE_ENTRYPOINT CLAUDE_CODE_CHILD_SESSION CLAUDE_CODE_SESSION_ATTENDED GROK_SESSION_ID TERM_PROGRAM")
	hostEnvNames  = strings.Fields("T3 CONFER DEVIN CODEX AGY ANTIGRAVITY PASEO LODY HERDR")
	harnessBins   = strings.Fields("claude codex devin grok agy gemini")
	hosts         = [][2]string{
		{"confer", "confer"},
		{"t3code", "t3 code"}, {"lody", "lody"}, {"paseo", "paseo"}, {"herdr", "herdr-core"}, {"herdr", "herdr"},
		{"vscode", "code helper"}, {"vscode", "visual studio code"}, {"antigravity", "antigravity.app"},
		{"ghostty", "ghostty"}, {"warp", "warp"}, {"tmux", "tmux"}, {"terminal", "terminal.app"}, {"iterm", "iterm"},
	}
	ProcessAncestry = ancestry
)

func ancestry() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return nil
	}
	type process struct {
		parent int
		name   string
	}
	procs := make(map[int]process)
	for _, raw := range strings.Split(string(output), "\n") {
		fields := strings.Fields(raw)
		if len(fields) < 3 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		ppid, ppidErr := strconv.Atoi(fields[1])
		if pidErr != nil || ppidErr != nil {
			continue
		}
		name := Trim(strings.TrimPrefix(Trim(strings.TrimPrefix(Trim(raw), fields[0])), fields[1]))
		procs[pid] = process{ppid, name}
	}
	chain := []string{}
	for pid := os.Getppid(); pid > 1 && len(chain) < 12; {
		proc, ok := procs[pid]
		if !ok {
			break
		}
		chain = append(chain, proc.name)
		pid = proc.parent
	}
	return chain
}

func hostFromChain(chain []string) string {
	for _, entry := range hosts {
		for _, path := range chain {
			if strings.Contains(strings.ToLower(path), entry[1]) {
				return entry[0]
			}
		}
	}
	return ""
}

func hasHerdrEnv(values map[string]string) bool {
	return values["HERDR_ENV"] != "" || values["HERDR_PANE_ID"] != "" || values["HC_TERMINAL_ID"] != "" ||
		strings.EqualFold(values["TERM_PROGRAM"], "herdr")
}

func isOuterTerminalHost(host string) bool {
	switch host {
	case "ghostty", "warp", "tmux", "terminal", "iterm":
		return true
	default:
		return false
	}
}

func hostFromEnv(values map[string]string) string {
	switch {
	case hasHerdrEnv(values):
		return "herdr"
	case values["LODY_SESSION_ID"] != "" || values["LODY_WORKSPACE_SESSION_ID"] != "":
		return "lody"
	case values["PASEO_TERMINAL_ID"] != "":
		return "paseo"
	default:
		return ""
	}
}

// IsOrchestrated reports whether host belongs to a non-interactive peer orchestrator (Confer).
// Live hostInfo scans up to 12 ancestry levels on Unix via /bin/ps before truncating stored
// chain to 8 entries / 40-char basenames; on Windows ancestry() is unavailable and orchestrated
// runs use NEXT_PROMPT_DISABLE=1.
func IsOrchestrated(host Record) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(Str(host["host"]), "confer") {
		return true
	}
	switch chain := host["chain"].(type) {
	case []string:
		for _, entry := range chain {
			if strings.Contains(strings.ToLower(entry), "confer") {
				return true
			}
		}
	case []any:
		for _, entry := range chain {
			if strings.Contains(strings.ToLower(Str(entry)), "confer") {
				return true
			}
		}
	}
	return false
}

func HostInfo(source string) (string, Record) {
	chain := ProcessAncestry()
	var harness string
	for _, path := range chain {
		path = strings.ToLower(path)
		base := filepath.Base(path)
		for _, name := range harnessBins {
			if base == name || strings.HasPrefix(base, name+"-") ||
				strings.Contains(path, "/"+name+"/") || strings.Contains(path, "/"+name+"-code/") {
				harness = name
				break
			}
		}
		if harness != "" {
			break
		}
	}
	values := make(map[string]string)
	for _, name := range hostEnvValues {
		if value := os.Getenv(name); value != "" {
			values[name] = value
		}
	}
	host := hostFromChain(chain)
	if host == "" {
		host = hostFromEnv(values)
	} else if isOuterTerminalHost(host) && hasHerdrEnv(values) {
		host = "herdr"
	}
	names := []string{}
	for _, item := range os.Environ() {
		name, _, _ := strings.Cut(item, "=")
		if values[name] == "" && HasPrefix(name, hostEnvNames...) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	chain = chain[:min(8, len(chain))]
	for i, path := range chain {
		chain[i] = RunePrefix(filepath.Base(path), 40)
	}
	if os.Getenv("GROK_SESSION_ID") != "" || os.Getenv("GROK_HOOK_EVENT") != "" {
		source = "grok"
	} else if source == "claude" && slices.Contains([]string{"devin", "grok", "codex"}, harness) {
		source = harness
	}
	return source, Record{"host": Optional(host), "harness_bin": Optional(harness), "chain": chain,
		"env": values, "env_names": names[:min(40, len(names))]}
}
