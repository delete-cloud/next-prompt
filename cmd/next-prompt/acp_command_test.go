package main

import (
	"reflect"
	"testing"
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
	} {
		if got := defaultACPSource(tc.cmd, tc.args); got != tc.want {
			t.Errorf("defaultACPSource(%q, %v) = %q, want %q", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestACPArgumentParsers(t *testing.T) {
	for _, tc := range []struct {
		input        []string
		source, name string
		rest         []string
	}{
		{[]string{"--source", "g", "--", "goose", "--acp=true"}, "g", "goose", []string{"--acp=true"}},
		{[]string{"--source", "g", "goose", "--", "x"}, "g", "goose", []string{"--", "x"}},
		{[]string{"--source=g", "goose"}, "g", "goose", []string{}},
		{[]string{"--", "--source", "x"}, "", "--source", []string{"x"}},
		{nil, "", "", nil},
	} {
		if s, name, rest := parseCustomACP(tc.input); s != tc.source || name != tc.name || !reflect.DeepEqual(rest, tc.rest) {
			t.Errorf("parseCustomACP(%v) = %q, %q, %v, want %q, %q, %v", tc.input, s, name, rest, tc.source, tc.name, tc.rest)
		}
	}
	got, err := parseManagedACP([]string{"--source", "g", "--runner=/usr/bin/python3", "--always", "--real", "/tmp/agent.py", "--", "acp", "--", "x"})
	want := managedACP{source: "g", runner: "/usr/bin/python3", always: true, spec: "/tmp/agent.py", args: []string{"acp", "--", "x"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseManagedACP = %+v, %v, want %+v", got, err, want)
	}
}
