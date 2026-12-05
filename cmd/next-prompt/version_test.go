package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersionFrom(t *testing.T) {
	tests := []struct {
		name    string
		ldflags string
		info    *debug.BuildInfo
		want    string
	}{
		{
			name:    "ldflags takes precedence over build info",
			ldflags: "0.1.0",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.0"},
			},
			want: "0.1.0",
		},
		{
			name:    "go install module version used when ldflags is dev",
			ldflags: "dev",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.0"},
			},
			want: "v0.1.0",
		},
		{
			name:    "go install pseudo-version used when ldflags is empty",
			ldflags: "",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.1.1-0.20261205120000-abcdef123456"},
			},
			want: "v0.1.1-0.20261205120000-abcdef123456",
		},
		{
			name:    "devel build falls back to short vcs revision",
			ldflags: "dev",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "(devel)"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "6564c991234567890"},
					{Key: "vcs.modified", Value: "false"},
				},
			},
			want: "dev+6564c99",
		},
		{
			name:    "devel dirty build appends dirty suffix",
			ldflags: "dev",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "(devel)"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "6564c991234567890"},
					{Key: "vcs.modified", Value: "true"},
				},
			},
			want: "dev+6564c99-dirty",
		},
		{
			name:    "devel build with short vcs revision keeps full revision",
			ldflags: "dev",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "(devel)"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "abcd"},
					{Key: "vcs.modified", Value: "false"},
				},
			},
			want: "dev+abcd",
		},
		{
			name:    "devel build without vcs metadata falls back to dev",
			ldflags: "dev",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "(devel)"},
			},
			want: "dev",
		},
		{
			name:    "nil build info falls back to dev",
			ldflags: "dev",
			info:    nil,
			want:    "dev",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveVersionFrom(tc.ldflags, tc.info); got != tc.want {
				t.Fatalf("resolveVersionFrom(%q, ...) = %q, want %q", tc.ldflags, got, tc.want)
			}
		})
	}
}
