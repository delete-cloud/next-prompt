// Package shim proxies ACP and Claude streams while preserving child process behavior.
package shim

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const acpUsage = "usage: np-acp [--source NAME] [--] CMD [ARGS...]"

var nonACPArgs = []string{"--login", "--list-extensions", "--version", "-V", "--help", "-h"}

type acpOptions struct {
	source, spec, runner string
	always               bool
}

func (o *acpOptions) bind(f *flag.FlagSet) {
	if f.Name() == "acp-shim" {
		f.StringVar(&o.source, "source", "acp", "agent source name")
		f.StringVar(&o.spec, "real", "", "path or search pattern for the real agent")
		f.StringVar(&o.runner, "runner", "", "executable used to run the agent")
		f.BoolVar(&o.always, "always", false, "proxy even without an acp subcommand")
	} else {
		f.StringVar(&o.source, "source", "", "agent name (inferred from the command by default)")
	}
}

// Only consume known wrapper options. The first command or unrecognized
// argument begins the child argv, which may contain flags meant for the agent.
func parseACP(f *flag.FlagSet, args []string) ([]string, error) {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			return args[1:], nil
		}
		if f.Name() == "np-acp" && (arg == "--help" || arg == "-h") {
			return nil, flag.ErrHelp
		}
		opt, value, inline := strings.Cut(arg, "=")
		name, ok := strings.CutPrefix(opt, "--")
		if !ok || f.Lookup(name) == nil {
			break
		}
		if name == "always" {
			if !inline {
				value = "true"
			} else {
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					return nil, fmt.Errorf("invalid boolean value %q for %s: %w", value, opt, err)
				}
				value = strconv.FormatBool(parsed)
			}
		} else if !inline {
			if len(args) < 2 {
				if f.Name() == "np-acp" {
					break
				}
				return nil, fmt.Errorf("%s requires a value", opt)
			}
			args = args[1:]
			value = args[0]
		}
		if err := f.Set(name, value); err != nil {
			return nil, err
		}
		args = args[1:]
	}
	return args, nil
}

var (
	packageOption = []string{"-p", "--package", "--registry", "--from", "--with", "--python", "--index", "--index-url", "-c", "--call"}
	packageSuffix = regexp.MustCompile(`[@<>!~=\[;\s]`)
	versionDigits = regexp.MustCompile(`[0-9]+`)
)

func defaultACPSource(command string, args []string) string {
	if command == "" {
		return "acp"
	}
	base := platform.BaseCommandName(command)
	if base == "" {
		return "acp"
	}
	lower := strings.ToLower(base)
	if lower != "npx" && lower != "uvx" {
		return base
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if slices.Contains(packageOption, arg) {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if strings.HasPrefix(arg, "@") && strings.Contains(arg, "/") {
			_, arg, _ = strings.Cut(arg, "/")
		}
		if part := packageSuffix.FindStringIndex(arg); part != nil {
			arg = arg[:part[0]]
		}
		if arg != "" {
			return arg
		}
	}
	return lower
}

func expandACPPath(path string) string {
	if !strings.HasPrefix(path, "~") {
		return path
	}
	name, rest := path[1:], ""
	if i := strings.IndexFunc(name, func(r rune) bool { return r == '/' || runtime.GOOS == "windows" && r == '\\' }); i >= 0 {
		name, rest = name[:i], name[i+1:]
	}
	var home string
	if name == "" {
		home, _ = os.UserHomeDir()
	} else if account, err := user.Lookup(name); err == nil {
		home = account.HomeDir
	}
	if home == "" {
		return path
	}
	return filepath.Join(home, rest)
}

func acpOwnBinary(path string, self os.FileInfo) bool {
	if info, err := os.Stat(path); err == nil && self != nil && os.SameFile(info, self) {
		return true
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return slices.Contains([]string{"np-acp", "np_acp_shim.py"}, strings.ToLower(platform.BaseCommandName(real)))
}

func compareACPVersion(left, right string) int {
	return slices.CompareFunc(versionDigits.FindAllString(left, -1), versionDigits.FindAllString(right, -1), func(a, b string) int {
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
}

func isRegularACP(path string, needExec bool) bool {
	if needExec {
		return platform.IsExecutableFile(path)
	}
	return platform.CheckRegularFile(path) == nil
}

func isManagedACPFile(path string, needExec bool) bool {
	// CreateProcess can launch a PE image by its exact path regardless of
	// extension. Only managed backups can bypass the normal PATHEXT check.
	if runtime.GOOS == "windows" && install.NativeLodyPath(strings.TrimSuffix(path, ".next-prompt-orig")) &&
		strings.HasSuffix(path, ".next-prompt-orig") {
		return platform.CheckRegularFile(path) == nil
	}
	return isRegularACP(path, needExec)
}

func resolveManagedACP(spec string, needExec bool, self os.FileInfo) string {
	for _, entry := range filepath.SplitList(spec) {
		pattern := expandACPPath(entry)
		allowOriginal := strings.Contains(filepath.Base(pattern), ".next-prompt-orig")
		hits, _ := filepath.Glob(pattern)
		slices.SortStableFunc(hits, compareACPVersion)
		for i := len(hits) - 1; i >= 0; i-- {
			path := hits[i]
			name := filepath.Base(path)
			if strings.Contains(name, ".next-prompt.tmp") ||
				(!allowOriginal && strings.Contains(name, ".next-prompt-orig")) ||
				!isManagedACPFile(path, needExec) || acpOwnBinary(path, self) {
				continue
			}
			launcher, err := install.IsACPLauncher(path)
			if err != nil && install.NativeLodyPath(path) {
				fmt.Fprintln(os.Stderr, "np-acp-shim:", err)
				return ""
			}
			if launcher {
				path = install.OriginalACPPath(path)
				if !isManagedACPFile(path, needExec) || acpOwnBinary(path, self) {
					continue
				}
			}
			absolute, _ := filepath.Abs(path)
			return absolute
		}
	}
	return ""
}

func findCustomACP(name string, self os.FileInfo) (path string, unavailable int) {
	if name == "" {
		return "", 127
	}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	explicit := platform.IsExplicitCommand(name)
	if explicit {
		dirs = []string{""}
	}
	status := 127
	var denied string
	for _, dir := range dirs {
		candidate := expandACPPath(name)
		if !explicit {
			candidate = filepath.Join(expandACPPath(dir), name)
		}
		for _, candidate := range platform.ACPPathCandidates(candidate) {
			if !isRegularACP(candidate, false) || acpOwnBinary(candidate, self) {
				continue
			}
			if !platform.IsExecutableFile(candidate) {
				denied, status = candidate, 126
				continue
			}
			if launcher, err := install.IsACPLauncher(candidate); launcher || (!explicit && err != nil) {
				continue
			}
			absolute, err := filepath.Abs(candidate)
			if err == nil {
				return absolute, 0
			}
		}
	}
	return denied, status
}

func npxCachePath(command, home, lody, inherited string) string {
	if !strings.EqualFold(platform.BaseCommandName(command), "npx") || inherited != "" {
		return ""
	}
	if lody == "" {
		lody = filepath.Join(home, ".lody")
	}
	cache := filepath.Join(lody, "npm-cache")
	if info, err := os.Stat(cache); err == nil && info.IsDir() {
		return cache
	}
	return ""
}

// RunACPCommand also serves argv[0] aliases and Windows launcher sidecars.
func RunACPCommand(command string, args []string) int {
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.Usage = func() { fmt.Fprintln(os.Stdout, acpUsage) }
	return BindACP(f)(args)
}

func BindACP(f *flag.FlagSet) func([]string) int {
	var opts acpOptions
	opts.bind(f)
	return func(args []string) int {
		rest, err := parseACP(f, args)
		if err == flag.ErrHelp {
			f.Usage()
			return 0
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "np-acp-shim:", err)
			return 2
		}
		return opts.run(f.Name(), rest)
	}
}

func (opts acpOptions) run(command string, args []string) int {
	selfPath, _ := platform.ResolvedExecutablePath()
	self, _ := os.Stat(selfPath)
	if command == "acp-shim" {
		path := resolveManagedACP(opts.spec, opts.runner == "", self)
		if path == "" {
			value := "None"
			if opts.spec != "" {
				value = store.PythonRepr(opts.spec)
			}
			fmt.Fprintf(os.Stderr, "np-acp-shim: real agent binary not found: %s\n", value)
			return 127
		}
		argv := []string{path}
		if opts.runner != "" {
			runner := expandACPPath(opts.runner)
			if !platform.IsExplicitCommand(runner) {
				resolved, err := exec.LookPath(runner)
				if err != nil {
					fmt.Fprintln(os.Stderr, "np-acp-shim:", err)
					return 127
				}
				runner = resolved
			}
			argv = []string{runner, path}
		}
		return runACP(opts.source, append(argv, args...), args, opts.always)
	}

	source, name, rest := opts.source, "", []string(nil)
	if len(args) > 0 {
		name, rest = args[0], args[1:]
	}
	path, status := findCustomACP(name, self)
	switch status {
	case 127:
		fmt.Fprintf(os.Stderr, "np-acp: command not found: %s\n", name)
		if name == "" {
			fmt.Fprintln(os.Stderr, acpUsage)
		}
		return status
	case 126:
		fmt.Fprintf(os.Stderr, "np-acp: permission denied: %s\n", path)
		return status
	}
	if source == "" {
		source = defaultACPSource(path, rest)
	}
	home, _ := os.UserHomeDir()
	if cache := npxCachePath(path, home, os.Getenv("LODY_DATA_DIR"), os.Getenv("npm_config_cache")); cache != "" {
		_ = os.Setenv("npm_config_cache", cache)
		_ = os.Setenv("NPM_CONFIG_CACHE", cache)
	}
	return runACP(source, append([]string{path}, rest...), rest, true)
}

func skipACP(args []string, always bool) bool {
	if !always && (len(args) == 0 || args[0] != "acp") || store.Env("SHIM") != "" ||
		store.Env("DISABLE") != "" || os.Getenv("LODY_TITLE_AGENT") != "" {
		return true
	}
	for _, arg := range args {
		if slices.Contains(nonACPArgs, arg) {
			return true
		}
	}
	return false
}

func runACP(source string, argv, args []string, always bool) int {
	if skipACP(args, always) {
		return passthroughExec(argv)
	}
	a, err := store.NewApp()
	if err != nil || a.Paused() {
		return passthroughExec(argv)
	}
	_, host := store.HostInfo(source)
	if store.IsOrchestrated(host) {
		return passthroughExec(argv)
	}
	// Only an explicit respect skips the proxy: an agent's own suggestions are negotiated per
	// connection in initialize. The data directory is created on the proxy's first write.
	cfg, _ := a.LoadConfig()
	if policy, origin := store.ResolveNativePolicy(cfg, store.EntryACP, source, host); origin == "config" && policy == store.NativeRespect {
		return passthroughExec(argv)
	}
	return proxyACP(a, source, argv, host)
}

var passthroughExec = platform.Exec
