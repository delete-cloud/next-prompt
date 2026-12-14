package shim

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestACPSourceDerivation(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"/usr/local/bin/npx", []string{"-y", "@scope/pkg@1.2"}, "pkg"},
		{"npx", []string{"--registry", "https://r.example", "-p", "@x/helper", "real-bin"}, "real-bin"},
		{"npx", []string{"--registry=https://r.example", "-y", "@a/b"}, "b"},
		{"npx", []string{"-y"}, "npx"},
		{"uvx", []string{"fast-agent-acp==0.1.0", "-x"}, "fast-agent-acp"},
		{"uvx", []string{"--from", "fast-agent-mcp", "fast-agent-acp"}, "fast-agent-acp"},
		{"/opt/agents/my-agent", []string{"--acp"}, "my-agent"},
		{"goose", []string{"--acp=true"}, "goose"},
		// Windows PATHEXT normalized paths
		{`C:\Program Files\nodejs\npx.cmd`, []string{"-y", "@scope/agent-acp@latest"}, "agent-acp"},
		{`C:\Program Files\nodejs\NPX.CMD`, []string{"-y"}, "npx"},
		{`C:\Users\me\.local\bin\uvx.EXE`, []string{"fast-agent-acp==0.2.0"}, "fast-agent-acp"},
		{`C:\Tools\gemini.cmd`, []string{"--acp"}, "gemini"},
		{`C:\Tools\my-agent.BAT`, []string{"--acp"}, "my-agent"},
		{`C:\Tools\legacy.com`, []string{"--acp"}, "legacy"},
	} {
		if got := defaultACPSource(tc.cmd, tc.args); got != tc.want {
			t.Errorf("defaultACPSource(%q, %v) = %q, want %q", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestNPXCachePathWindowsExtensions(t *testing.T) {
	home := t.TempDir()
	cacheDir := filepath.Join(home, ".lody", "npm-cache")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		"/usr/local/bin/npx",
		`C:\Program Files\nodejs\npx.cmd`,
		`C:\Program Files\nodejs\NPX.EXE`,
		`npx.bat`,
	} {
		if got := npxCachePath(cmd, home, "", ""); got != cacheDir {
			t.Errorf("npxCachePath(%q) = %q, want %q", cmd, got, cacheDir)
		}
	}
	if got := npxCachePath(`C:\Program Files\nodejs\node.exe`, home, "", ""); got != "" {
		t.Errorf("npxCachePath(node.exe) = %q, want empty", got)
	}
	if got := npxCachePath(`C:\Program Files\nodejs\npx.cmd`, home, "", "/existing/cache"); got != "" {
		t.Errorf("npxCachePath with inherited cache = %q, want empty", got)
	}
}

func TestACPCommandHelpFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--help"},
		{"-h"},
		{"--source", "custom", "--help"},
		{"--source=custom", "-h"},
	} {
		var code int
		out, err := testutil.CaptureStdout(t, func() error {
			code = RunACPCommand("np-acp", args)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(out, acpUsage) {
			t.Errorf("runACPCommand(np-acp, %v) = code %d, stdout %q; want code 0 containing %q", args, code, out, acpUsage)
		}
	}
}

func TestACPArgumentParsers(t *testing.T) {
	for _, tc := range []struct {
		input        []string
		source, name string
		rest         []string
		help         bool
	}{
		{[]string{"--source", "g", "--", "goose", "--acp=true"}, "g", "goose", []string{"--acp=true"}, false},
		{[]string{"--source", "g", "goose", "--", "x"}, "g", "goose", []string{"--", "x"}, false},
		{[]string{"--source=g", "goose"}, "g", "goose", []string{}, false},
		{[]string{"--", "--source", "x"}, "", "--source", []string{"x"}, false},
		{[]string{"--help"}, "", "", nil, true},
		{[]string{"-h"}, "", "", nil, true},
		{[]string{"--source", "g", "--help"}, "g", "", nil, true},
		{[]string{"--", "--help"}, "", "--help", []string{}, false},
		{[]string{"goose", "--help"}, "", "goose", []string{"--help"}, false},
		{nil, "", "", nil, false},
	} {
		var opts acpOptions
		f := flag.NewFlagSet("np-acp", flag.ContinueOnError)
		opts.bind(f)
		args, err := parseACP(f, tc.input)
		var name string
		var rest []string
		if len(args) > 0 {
			name, rest = args[0], args[1:]
		}
		if opts.source != tc.source || name != tc.name || !reflect.DeepEqual(rest, tc.rest) || (err == flag.ErrHelp) != tc.help || (err != nil && err != flag.ErrHelp) {
			t.Errorf("parseACP(%v) = %q, %q, %v, %v; want %q, %q, %v, help=%v", tc.input, opts.source, name, rest, err, tc.source, tc.name, tc.rest, tc.help)
		}
	}
	var opts acpOptions
	f := flag.NewFlagSet("acp-shim", flag.ContinueOnError)
	opts.bind(f)
	args, err := parseACP(f, []string{"--source", "g", "--runner=/usr/bin/python3", "--always", "--real", "/tmp/agent.py", "--", "acp", "--", "x"})
	want := acpOptions{source: "g", runner: "/usr/bin/python3", always: true, spec: "/tmp/agent.py"}
	if err != nil || opts != want || !slices.Equal(args, []string{"acp", "--", "x"}) {
		t.Fatalf("parseACP = %+v %v %v, want %+v", opts, args, err, want)
	}
}

func TestManagedACPLauncherRouting(t *testing.T) {
	spec := install.LodyLauncherSpec{Source: "devin", Real: "agent.exe.next-prompt-orig", Always: true}
	args := []string{"acp", "two words", "--always"}
	var opts acpOptions
	f := flag.NewFlagSet("acp-shim", flag.ContinueOnError)
	opts.bind(f)
	rest, err := parseACP(f, spec.Arguments(args))
	if err != nil || opts.source != "devin" || !opts.always || opts.spec != spec.Real || !slices.Equal(rest, args) {
		t.Fatalf("arguments were not routed to original: %+v, %v, %v", opts, rest, err)
	}
}

func TestACPShimAlwaysFlagStrictBool(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		wantAlways bool
		wantRest   []string
		wantErr    bool
	}{
		{
			name:       "bare_always",
			args:       []string{"--always", "acp"},
			wantAlways: true,
			wantRest:   []string{"acp"},
		},
		{
			name:       "always_true",
			args:       []string{"--always=true", "acp"},
			wantAlways: true,
			wantRest:   []string{"acp"},
		},
		{
			name:       "always_false",
			args:       []string{"--always=false", "acp"},
			wantAlways: false,
			wantRest:   []string{"acp"},
		},
		{
			name:       "always_override_to_false",
			args:       []string{"--always", "--always=false", "acp"},
			wantAlways: false,
			wantRest:   []string{"acp"},
		},
		{
			name:    "always_maybe_rejected",
			args:    []string{"--always=maybe", "acp"},
			wantErr: true,
		},
		{
			name:    "always_empty_rejected",
			args:    []string{"--always=", "acp"},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts acpOptions
			f := flag.NewFlagSet("acp-shim", flag.ContinueOnError)
			opts.bind(f)
			rest, err := parseACP(f, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseACP(%v) succeeded with always=%v, want error", tc.args, opts.always)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseACP(%v) unexpected error: %v", tc.args, err)
			}
			if opts.always != tc.wantAlways || !slices.Equal(rest, tc.wantRest) {
				t.Fatalf("parseACP(%v) = always:%v rest:%v, want always:%v rest:%v", tc.args, opts.always, rest, tc.wantAlways, tc.wantRest)
			}
		})
	}

	if code := RunACPCommand("acp-shim", []string{"--always=maybe", "--real", "/nonexistent"}); code != 2 {
		t.Fatalf("RunACPCommand(acp-shim --always=maybe) = %d, want 2", code)
	}
}
