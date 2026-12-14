package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/shim"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func dispatchLodyLauncher(spec install.LodyLauncherSpec, args []string) int {
	if store.Env("SHIM") != "" || store.Env("DISABLE") != "" {
		return platform.Exec(append([]string{spec.Real}, args...))
	}
	return shim.RunACPCommand("acp-shim", spec.Arguments(args))
}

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

func main() {
	name := filepath.Base(os.Args[0])
	if runtime.GOOS == "windows" {
		exe, err := os.Executable()
		if err == nil {
			var spec *install.LodyLauncherSpec
			spec, err = install.ReadLodyLauncherSpec(exe)
			if spec != nil {
				os.Exit(dispatchLodyLauncher(*spec, os.Args[1:]))
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "next-prompt launcher:", err)
			os.Exit(1)
		}
	}
	switch multicallCommand(name) {
	case "claude-shim":
		os.Exit(shim.RunClaude(os.Args[1:]))
	case "np-acp":
		os.Exit(shim.RunACPCommand("np-acp", os.Args[1:]))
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
