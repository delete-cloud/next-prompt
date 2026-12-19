package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

const (
	defaultLatestReleaseURL   = "https://github.com/delete-cloud/next-prompt/releases/latest"
	defaultReleaseDownloadURL = "https://github.com/delete-cloud/next-prompt/releases/download/"
	releaseTagBaseURL         = "https://github.com/delete-cloud/next-prompt/releases/tag/"
	homebrewUpgradeCmd        = "brew upgrade --cask delete-cloud/tap/next-prompt"
	goInstallUpgradeCmd       = "go install github.com/delete-cloud/next-prompt/cmd/next-prompt@latest"
	maxChecksumsBytes         = 128 << 10
	maxReleaseArchiveBytes    = 64 << 20
	maxExtractedBinaryBytes   = 64 << 20
)

// Overridable in unit tests so version/update checks never hit GitHub in CI.
var (
	latestReleaseURL       = defaultLatestReleaseURL
	releaseDownloadBaseURL = defaultReleaseDownloadURL
	updateExecutablePath   = os.Executable
	updateGOOS             = runtime.GOOS
	updateGOARCH           = runtime.GOARCH
	updateHTTPClient       = &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	updateDownloadClient = &http.Client{
		Timeout: 60 * time.Second,
	}
	updateRefreshExec = func(ctx context.Context, exePath string) (string, error) {
		cmd := exec.CommandContext(ctx, exePath, "install", "--refresh")
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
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

type updateCheckResult struct {
	Current        string        `json:"current"`
	CurrentRaw     string        `json:"current_raw"`
	Latest         string        `json:"latest"`
	Status         string        `json:"status"`
	InstallOrigin  installOrigin `json:"install_origin"`
	CanSelfUpdate  bool          `json:"can_self_update"`
	UpgradeCommand string        `json:"upgrade_command"`
	ReleaseURL     string        `json:"release_url"`
	RuntimeStatus  string        `json:"runtime_status,omitempty"`
	HerdrStatus    string        `json:"herdr_status,omitempty"`
}

type updateApplyResult struct {
	Updated        bool          `json:"updated"`
	Previous       string        `json:"previous"`
	Current        string        `json:"current"`
	InstallOrigin  installOrigin `json:"install_origin"`
	ExecutablePath string        `json:"executable_path,omitempty"`
	RefreshOutput  string        `json:"refresh_output,omitempty"`
	RestartNote    string        `json:"restart_note,omitempty"`
}

func inspectUpdateStatus(ctx context.Context, includeDrift bool) (updateCheckResult, string, install.RuntimeInfo, install.HerdrModInfo, error) {
	currentRaw := resolveVersion()
	currentVer, isRelease := parseStableSemver(currentRaw)

	latestTag, latestVer, err := fetchLatestRelease(ctx)
	if err != nil {
		return updateCheckResult{}, "", install.RuntimeInfo{}, install.HerdrModInfo{}, err
	}

	// Always inspect the currently running binary (ignoring NEXT_PROMPT_BIN) so
	// version comparison and upgrade guidance always refer to the same executable.
	exePath, _ := updateExecutablePath()
	home, _ := os.UserHomeDir()
	origin := detectInstallOrigin(exePath, home, os.Getenv("GOBIN"), os.Getenv("GOPATH"))

	res := updateCheckResult{
		Current:        currentRaw,
		CurrentRaw:     currentRaw,
		Latest:         latestTag,
		InstallOrigin:  origin,
		UpgradeCommand: upgradeGuidance(origin, latestTag, exePath),
		ReleaseURL:     releaseTagBaseURL + latestTag,
	}
	switch {
	case !isRelease:
		res.Status = "dev_build"
	case compareSemver(currentVer, latestVer) < 0:
		res.Current = formatSemverTag(currentVer)
		res.Status = "update_available"
		res.CanSelfUpdate = origin == installOriginStandalone
	case compareSemver(currentVer, latestVer) == 0:
		res.Current = formatSemverTag(currentVer)
		res.Status = "up_to_date"
	default:
		res.Current = formatSemverTag(currentVer)
		res.Status = "ahead"
	}

	var rtInfo install.RuntimeInfo
	var hInfo install.HerdrModInfo
	if includeDrift {
		if a, appErr := store.NewApp(); appErr == nil {
			if info, rtErr := install.InspectRuntime(a); rtErr == nil {
				rtInfo = info
				if info.Status != install.RuntimeNotInstalled && info.Status != install.RuntimeCurrent {
					res.RuntimeStatus = string(info.Status)
				}
			}
			if info, hErr := install.InspectHerdrMod(a); hErr == nil {
				hInfo = info
				if info.Status != install.HerdrModNotInstalled && info.Status != install.HerdrModInstalled {
					res.HerdrStatus = string(info.Status)
				}
			}
		}
	}
	return res, exePath, rtInfo, hInfo, nil
}

func runUpdateCheck(out io.Writer, includeDrift bool) error {
	return runUpdateCheckWithFormat(out, includeDrift, false)
}

func runUpdateCheckWithFormat(out io.Writer, includeDrift, jsonOut bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	res, _, rtInfo, hInfo, err := inspectUpdateStatus(ctx, includeDrift)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		return enc.Encode(res)
	}

	switch res.Status {
	case "dev_build":
		fmt.Fprintf(out, "current: %s (development build; automatic upgrade check skipped)\n", res.CurrentRaw)
		fmt.Fprintf(out, "latest release: %s (%s)\n", res.Latest, res.ReleaseURL)
	case "update_available":
		fmt.Fprintf(out, "update available: %s -> %s (install method: %s)\n", res.Current, res.Latest, res.InstallOrigin)
		if res.CanSelfUpdate {
			fmt.Fprintf(out, "upgrade: next-prompt update --apply  (or: %s)\n", res.UpgradeCommand)
		} else {
			fmt.Fprintf(out, "upgrade: %s\n", res.UpgradeCommand)
		}
	case "up_to_date":
		fmt.Fprintf(out, "up to date: %s (install method: %s)\n", res.Current, res.InstallOrigin)
	default:
		fmt.Fprintf(out, "ahead of latest release: %s (latest release: %s)\n", res.Current, res.Latest)
	}

	if includeDrift {
		if line := formatRuntimeDriftHint(rtInfo); line != "" {
			fmt.Fprintln(out, line)
		}
		if line := formatHerdrDriftHint(hInfo); line != "" {
			fmt.Fprintln(out, line)
		}
	}
	return nil
}

func releaseAssetName(tag, goos, goarch string) (string, string, error) {
	ver, ok := parseStableSemver(tag)
	if !ok {
		return "", "", fmt.Errorf("invalid release tag %q", tag)
	}
	num := fmt.Sprintf("%d.%d.%d", ver.major, ver.minor, ver.patch)
	switch goos {
	case "darwin", "linux":
		if goarch != "amd64" && goarch != "arm64" {
			return "", "", fmt.Errorf("unsupported platform %s/%s for self-update", goos, goarch)
		}
		return fmt.Sprintf("next-prompt_%s_%s_%s.tar.gz", num, goos, goarch), "next-prompt", nil
	case "windows":
		if goarch != "amd64" && goarch != "arm64" {
			return "", "", fmt.Errorf("unsupported platform %s/%s for self-update", goos, goarch)
		}
		return fmt.Sprintf("next-prompt_%s_windows_%s.zip", num, goarch), "next-prompt.exe", nil
	default:
		return "", "", fmt.Errorf("unsupported platform %s/%s for self-update", goos, goarch)
	}
}

func allowedReleaseAssetHost(host, originHost string) bool {
	if strings.EqualFold(host, originHost) {
		return true
	}
	switch strings.ToLower(host) {
	case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	default:
		return false
	}
}

func downloadReleaseAsset(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	originURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid download URL: %w", err)
	}
	client := *updateDownloadClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects downloading release asset")
		}
		if !strings.EqualFold(req.URL.Scheme, originURL.Scheme) {
			return fmt.Errorf("refusing download redirect scheme change to %q", req.URL.Scheme)
		}
		if !allowedReleaseAssetHost(req.URL.Host, originURL.Host) {
			return fmt.Errorf("refusing download redirect to untrusted host %s", req.URL.Host)
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "next-prompt/"+resolveVersion())
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading download failed: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("release asset exceeds %d byte limit", maxBytes)
	}
	return data, nil
}

func parseChecksumForFile(checksumsText, assetName string) (string, error) {
	var found string
	for _, line := range strings.Split(checksumsText, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) != 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if name != assetName {
			continue
		}
		if len(sum) != 64 {
			return "", fmt.Errorf("invalid SHA-256 length in checksums.txt for %s", assetName)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", fmt.Errorf("invalid SHA-256 hex in checksums.txt for %s", assetName)
		}
		if found != "" && found != sum {
			return "", fmt.Errorf("conflicting SHA-256 entries in checksums.txt for %s", assetName)
		}
		found = sum
	}
	if found == "" {
		return "", fmt.Errorf("checksums.txt does not contain an entry for %s", assetName)
	}
	return found, nil
}

func extractBinaryFromTarGz(archive []byte, binaryName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid tar archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if clean != binaryName {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxExtractedBinaryBytes+1))
		if err != nil {
			return nil, fmt.Errorf("extracting %s failed: %w", binaryName, err)
		}
		if int64(len(data)) > maxExtractedBinaryBytes {
			return nil, fmt.Errorf("extracted binary %s exceeds size limit", binaryName)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("extracted binary %s is empty", binaryName)
		}
		return data, nil
	}
	return nil, fmt.Errorf("release archive does not contain %s", binaryName)
}

func extractBinaryFromZip(archive []byte, binaryName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("invalid zip archive: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./"))
		if clean != binaryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("opening %s in zip failed: %w", binaryName, err)
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, maxExtractedBinaryBytes+1))
		_ = rc.Close()
		if rerr != nil {
			return nil, fmt.Errorf("extracting %s failed: %w", binaryName, rerr)
		}
		if int64(len(data)) > maxExtractedBinaryBytes {
			return nil, fmt.Errorf("extracted binary %s exceeds size limit", binaryName)
		}
		if len(data) < 2 || data[0] != 'M' || data[1] != 'Z' {
			return nil, fmt.Errorf("extracted %s is not a valid Windows PE executable", binaryName)
		}
		return data, nil
	}
	return nil, fmt.Errorf("release archive does not contain %s", binaryName)
}

func replaceExecutableBinary(exePath string, binaryBytes []byte, goos string) (string, error) {
	if exePath == "" {
		return "", errors.New("could not resolve current executable path")
	}
	realPath := exePath
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		realPath = resolved
	}
	info, err := os.Lstat(realPath)
	if err != nil {
		return "", fmt.Errorf("cannot inspect executable %s: %w", realPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("executable %s is not a regular file", realPath)
	}
	staged, err := platform.StagedFile(realPath, binaryBytes, 0755)
	if err != nil {
		return "", fmt.Errorf("cannot stage updated binary in %s: %w", filepath.Dir(realPath), err)
	}
	defer os.Remove(staged)

	if goos == "windows" {
		backupPath := realPath + ".old"
		_ = os.Remove(backupPath)
		if err := os.Rename(realPath, backupPath); err != nil {
			return "", fmt.Errorf("cannot move running executable aside: %w", err)
		}
		if err := platform.ReplaceFile(staged, realPath); err != nil {
			_ = os.Rename(backupPath, realPath)
			return "", fmt.Errorf("cannot install updated executable: %w", err)
		}
		_ = os.Remove(backupPath)
		return realPath, nil
	}
	if err := platform.ReplaceFile(staged, realPath); err != nil {
		return "", fmt.Errorf("cannot replace executable %s: %w", realPath, err)
	}
	return realPath, nil
}

func runUpdateApply(out io.Writer, jsonOut bool) error {
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer checkCancel()

	status, exePath, _, _, err := inspectUpdateStatus(checkCtx, false)
	if err != nil {
		return err
	}
	switch status.Status {
	case "up_to_date":
		res := updateApplyResult{
			Updated:        false,
			Previous:       status.Current,
			Current:        status.Current,
			InstallOrigin:  status.InstallOrigin,
			ExecutablePath: exePath,
		}
		if jsonOut {
			enc := json.NewEncoder(out)
			enc.SetEscapeHTML(false)
			return enc.Encode(res)
		}
		fmt.Fprintf(out, "up to date: %s (install method: %s)\n", status.Current, status.InstallOrigin)
		return nil
	case "ahead":
		return fmt.Errorf("current version %s is ahead of latest release %s; skipping self-update", status.Current, status.Latest)
	case "dev_build":
		return fmt.Errorf("refusing to overwrite development build (%s); install release %s manually from %s", status.CurrentRaw, status.Latest, status.ReleaseURL)
	}
	if status.InstallOrigin != installOriginStandalone {
		return fmt.Errorf("self-update is only supported for standalone binaries (detected %s); run: %s", status.InstallOrigin, status.UpgradeCommand)
	}

	assetName, binaryName, err := releaseAssetName(status.Latest, updateGOOS, updateGOARCH)
	if err != nil {
		return err
	}
	dlBase := strings.TrimRight(releaseDownloadBaseURL, "/") + "/" + status.Latest + "/"

	dlCtx, dlCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer dlCancel()
	checksumBytes, err := downloadReleaseAsset(dlCtx, dlBase+"checksums.txt", maxChecksumsBytes)
	if err != nil {
		return fmt.Errorf("fetch checksums.txt: %w", err)
	}
	expectedSum, err := parseChecksumForFile(string(checksumBytes), assetName)
	if err != nil {
		return err
	}
	archiveBytes, err := downloadReleaseAsset(dlCtx, dlBase+assetName, maxReleaseArchiveBytes)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", assetName, err)
	}
	actualSum := store.SHA256Hex(archiveBytes)
	if subtle.ConstantTimeCompare([]byte(actualSum), []byte(expectedSum)) != 1 {
		return fmt.Errorf("SHA-256 checksum mismatch for %s (got %s, want %s)", assetName, actualSum, expectedSum)
	}

	var binaryBytes []byte
	if strings.HasSuffix(assetName, ".zip") {
		binaryBytes, err = extractBinaryFromZip(archiveBytes, binaryName)
	} else {
		binaryBytes, err = extractBinaryFromTarGz(archiveBytes, binaryName)
	}
	if err != nil {
		return err
	}

	realPath, err := replaceExecutableBinary(exePath, binaryBytes, updateGOOS)
	if err != nil {
		return err
	}

	refreshCtx, refreshCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer refreshCancel()
	refreshOut, refreshErr := updateRefreshExec(refreshCtx, realPath)
	if refreshErr != nil {
		return fmt.Errorf("updated binary to %s (%s), but 'next-prompt install --refresh' failed: %w (%s)", status.Latest, realPath, refreshErr, refreshOut)
	}

	res := updateApplyResult{
		Updated:        true,
		Previous:       status.Current,
		Current:        status.Latest,
		InstallOrigin:  status.InstallOrigin,
		ExecutablePath: realPath,
		RefreshOutput:  refreshOut,
		RestartNote:    "Reload Paseo plugin or restart T3 / Herdr if active.",
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		return enc.Encode(res)
	}
	fmt.Fprintf(out, "updated: %s -> %s (%s)\n", res.Previous, res.Current, res.ExecutablePath)
	if res.RefreshOutput != "" {
		fmt.Fprintln(out, res.RefreshOutput)
	}
	fmt.Fprintln(out, res.RestartNote)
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
