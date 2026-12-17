package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	defaultLatestReleaseURL = "https://github.com/delete-cloud/next-prompt/releases/latest"
	releaseTagBaseURL       = "https://github.com/delete-cloud/next-prompt/releases/tag/"
	homebrewUpgradeCmd      = "brew upgrade --cask delete-cloud/tap/next-prompt"
	goInstallUpgradeCmd     = "go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest"
)

// Overridable in unit tests so version/update checks never hit GitHub in CI.
var (
	latestReleaseURL = defaultLatestReleaseURL
	updateHTTPClient = &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

type semver struct {
	major, minor, patch int
}

// parseStableSemver parses a stable release version like "0.2.2" or "v0.2.2".
// Prereleases ("0.2.3-next"), dev builds ("dev+abc", "0.2.3-dev+abc"), and "ci" return ok=false.
func parseStableSemver(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return semver{}, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if strings.ContainsAny(s, "-+") {
		return semver{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	var nums [3]int
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return semver{}, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return semver{}, false
		}
		nums[i] = n
	}
	return semver{major: nums[0], minor: nums[1], patch: nums[2]}, true
}

func compareSemver(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	return 0
}

func formatSemverTag(v semver) string {
	return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
}

type installOrigin string

const (
	installOriginHomebrew   installOrigin = "homebrew"
	installOriginGoInstall  installOrigin = "go-install"
	installOriginStandalone installOrigin = "standalone"
)

func detectInstallOrigin(exePath, home, gobin, gopath string) installOrigin {
	if exePath == "" {
		return installOriginStandalone
	}
	resolved := exePath
	if eval, err := filepath.EvalSymlinks(exePath); err == nil && eval != "" {
		resolved = eval
	}
	slash := filepath.ToSlash(filepath.Clean(resolved))
	lower := strings.ToLower(slash)
	if strings.Contains(lower, "/caskroom/") || strings.Contains(lower, "/cellar/") {
		return installOriginHomebrew
	}
	dir := filepath.Clean(filepath.Dir(resolved))
	var goBinDirs []string
	if strings.TrimSpace(gobin) != "" {
		goBinDirs = append(goBinDirs, filepath.Clean(gobin))
	}
	for _, entry := range filepath.SplitList(gopath) {
		if strings.TrimSpace(entry) != "" {
			goBinDirs = append(goBinDirs, filepath.Join(filepath.Clean(entry), "bin"))
		}
	}
	if strings.TrimSpace(home) != "" {
		goBinDirs = append(goBinDirs, filepath.Join(filepath.Clean(home), "go", "bin"))
	}
	for _, candidate := range goBinDirs {
		if sameCleanPath(dir, candidate) {
			return installOriginGoInstall
		}
	}
	return installOriginStandalone
}

func sameCleanPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// fetchLatestRelease resolves the latest stable release tag via a single HEAD request to
// GitHub's /releases/latest redirect (avoiding unauthenticated API rate limits and disk writes).
func fetchLatestRelease(ctx context.Context) (string, semver, error) {
	reqURL, err := url.Parse(latestReleaseURL)
	if err != nil {
		return "", semver{}, fmt.Errorf("invalid release check URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestReleaseURL, nil)
	if err != nil {
		return "", semver{}, err
	}
	req.Header.Set("User-Agent", "next-prompt/"+resolveVersion())
	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return "", semver{}, fmt.Errorf("could not check latest release: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", semver{}, fmt.Errorf("unexpected release check response (HTTP %d)", resp.StatusCode)
	}
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" {
		return "", semver{}, errors.New("release redirect missing Location header")
	}
	targetURL, err := reqURL.Parse(loc)
	if err != nil {
		return "", semver{}, fmt.Errorf("invalid release redirect URL: %w", err)
	}
	if !strings.EqualFold(targetURL.Scheme, reqURL.Scheme) {
		return "", semver{}, fmt.Errorf("refusing release redirect scheme change to %q", targetURL.Scheme)
	}
	if !strings.EqualFold(targetURL.Host, reqURL.Host) {
		return "", semver{}, fmt.Errorf("refusing cross-host release redirect to %s", targetURL.Host)
	}
	if !strings.HasSuffix(reqURL.Path, "/latest") {
		return "", semver{}, fmt.Errorf("invalid release check path %q", reqURL.Path)
	}
	expectedPrefix := strings.TrimSuffix(reqURL.Path, "/latest") + "/tag/"
	if !strings.HasPrefix(targetURL.Path, expectedPrefix) {
		return "", semver{}, fmt.Errorf("unexpected release redirect path %q", targetURL.Path)
	}
	rawTag := strings.TrimPrefix(targetURL.Path, expectedPrefix)
	if rawTag == "" || strings.Contains(rawTag, "/") || rawTag == "." || rawTag == ".." || path.Clean("/"+rawTag) != "/"+rawTag {
		return "", semver{}, fmt.Errorf("invalid release tag %q", rawTag)
	}
	ver, ok := parseStableSemver(rawTag)
	if !ok {
		return "", semver{}, fmt.Errorf("latest release tag %q is not a stable semver release", rawTag)
	}
	return formatSemverTag(ver), ver, nil
}

func upgradeGuidance(origin installOrigin, latestTag, exePath string) string {
	switch origin {
	case installOriginHomebrew:
		return homebrewUpgradeCmd + " && next-prompt install --refresh"
	case installOriginGoInstall:
		return goInstallUpgradeCmd + " && next-prompt install --refresh"
	default:
		where := exePath
		if where == "" {
			where = "next-prompt"
		}
		return fmt.Sprintf("download %s from %s%s, replace %s, then run: next-prompt install --refresh",
			latestTag, releaseTagBaseURL, latestTag, where)
	}
}

func runUpdateCheck(out io.Writer, includeDrift bool) error {
	currentRaw := resolveVersion()
	currentVer, isRelease := parseStableSemver(currentRaw)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	latestTag, latestVer, err := fetchLatestRelease(ctx)
	if err != nil {
		return err
	}

	// Always inspect the currently running binary (ignoring NEXT_PROMPT_BIN) so
	// version comparison and upgrade guidance always refer to the same executable.
	exePath, _ := os.Executable()
	home, _ := os.UserHomeDir()
	origin := detectInstallOrigin(exePath, home, os.Getenv("GOBIN"), os.Getenv("GOPATH"))

	switch {
	case !isRelease:
		fmt.Fprintf(out, "current: %s (development build; automatic upgrade check skipped)\n", currentRaw)
		fmt.Fprintf(out, "latest release: %s (%s%s)\n", latestTag, releaseTagBaseURL, latestTag)
	case compareSemver(currentVer, latestVer) < 0:
		fmt.Fprintf(out, "update available: %s -> %s (install method: %s)\n", formatSemverTag(currentVer), latestTag, origin)
		fmt.Fprintf(out, "upgrade: %s\n", upgradeGuidance(origin, latestTag, exePath))
	case compareSemver(currentVer, latestVer) == 0:
		fmt.Fprintf(out, "up to date: %s (install method: %s)\n", formatSemverTag(currentVer), origin)
	default:
		fmt.Fprintf(out, "ahead of latest release: %s (latest release: %s)\n", formatSemverTag(currentVer), latestTag)
	}

	if includeDrift {
		if a, appErr := store.NewApp(); appErr == nil {
			if rtInfo, rtErr := install.InspectRuntime(a); rtErr == nil {
				if line := formatRuntimeDriftHint(rtInfo); line != "" {
					fmt.Fprintln(out, line)
				}
			}
			if hInfo, hErr := install.InspectHerdrMod(a); hErr == nil {
				if line := formatHerdrDriftHint(hInfo); line != "" {
					fmt.Fprintln(out, line)
				}
			}
		}
	}
	return nil
}

func formatRuntimeDriftHint(info install.RuntimeInfo) string {
	switch info.Status {
	case install.RuntimeOutdated, install.RuntimeExeMismatch, install.RuntimeIncomplete:
		return fmt.Sprintf("runtime assets: %s (run 'next-prompt install --refresh')", info.Status)
	case install.RuntimeModified:
		return fmt.Sprintf("runtime assets: modified (%s; move or remove modified files before running 'next-prompt install --refresh')", info.Path)
	case install.RuntimeUnmanaged:
		return fmt.Sprintf("runtime assets: unmanaged (%s; move or remove it if you want next-prompt to manage it)", info.Path)
	default:
		return ""
	}
}

func formatHerdrDriftHint(info install.HerdrModInfo) string {
	switch info.Status {
	case install.HerdrModOutdated:
		return "herdr mod: outdated (run 'next-prompt install --refresh' and restart Herdr)"
	case install.HerdrModIncomplete:
		return "herdr mod: incomplete (run 'next-prompt install --only herdr' to repair)"
	case install.HerdrModModified:
		return fmt.Sprintf("herdr mod: modified (%s; move or remove modified files before running 'next-prompt install --only herdr')", info.Path)
	case install.HerdrModUnmanaged:
		return fmt.Sprintf("herdr mod: unmanaged (%s; move or remove it if you want next-prompt to manage it)", info.Path)
	default:
		return ""
	}
}
