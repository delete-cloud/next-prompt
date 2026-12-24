package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/install"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestParseStableSemver(t *testing.T) {
	valid := []struct {
		raw string
		tag string
	}{
		{"0.2.2", "v0.2.2"},
		{"v0.2.2", "v0.2.2"},
		{"V1.10.0", "v1.10.0"},
		{" 0.0.1 ", "v0.0.1"},
	}
	for _, tc := range valid {
		v, ok := parseStableSemver(tc.raw)
		if !ok || formatSemverTag(v) != tc.tag {
			t.Errorf("parseStableSemver(%q) = (%v, %v), want %s", tc.raw, v, ok, tc.tag)
		}
	}
	invalid := []string{"", "dev", "dev+abc1234", "0.2.3-dev+abc1234", "0.2.3-next", "v0.2.3-rc.1", "ci", "0.2", "v01.2.3", "0.2.3.4"}
	for _, raw := range invalid {
		if v, ok := parseStableSemver(raw); ok {
			t.Errorf("parseStableSemver(%q) unexpectedly succeeded: %+v", raw, v)
		}
	}
}

func TestDetectInstallOrigin(t *testing.T) {
	cases := []struct {
		name   string
		exe    string
		home   string
		gobin  string
		gopath string
		want   installOrigin
	}{
		{"homebrew caskroom", "/opt/homebrew/Caskroom/next-prompt/0.2.2/next-prompt", "/Users/u", "", "", installOriginHomebrew},
		{"homebrew cellar", "/usr/local/Cellar/next-prompt/0.2.2/bin/next-prompt", "/Users/u", "", "", installOriginHomebrew},
		{"gobin", "/custom/gobin/next-prompt", "/Users/u", "/custom/gobin", "", installOriginGoInstall},
		{"gopath bin", "/work/gopath/bin/next-prompt", "/Users/u", "", "/work/gopath", installOriginGoInstall},
		{"default home go bin", "/Users/u/go/bin/next-prompt", "/Users/u", "", "", installOriginGoInstall},
		{"standalone local bin", "/Users/u/.local/bin/next-prompt", "/Users/u", "", "", installOriginStandalone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectInstallOrigin(tc.exe, tc.home, tc.gobin, tc.gopath); got != tc.want {
				t.Fatalf("detectInstallOrigin(%q) = %q, want %q", tc.exe, got, tc.want)
			}
		})
	}
}

func TestUpdateCheckAgainstLocalServer(t *testing.T) {
	withReleaseServer := func(t *testing.T, handler http.HandlerFunc) {
		t.Helper()
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)

		prevURL := latestReleaseURL
		prevClient := updateHTTPClient
		latestReleaseURL = srv.URL + "/delete-cloud/next-prompt/releases/latest"
		updateHTTPClient = &http.Client{
			Transport: srv.Client().Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		t.Cleanup(func() {
			latestReleaseURL = prevURL
			updateHTTPClient = prevClient
		})
	}

	withVersion := func(t *testing.T, v string) {
		t.Helper()
		prev := version
		version = v
		t.Cleanup(func() { version = prev })
	}

	t.Run("update available with zero disk writes when data dir absent", func(t *testing.T) {
		absent := filepath.Join(t.TempDir(), "absent-home")
		t.Setenv("NEXT_PROMPT_HOME", absent)
		withVersion(t, "0.2.2")
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("expected HEAD request, got %s", r.Method)
			}
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.2.3")
			w.WriteHeader(http.StatusFound)
		})

		code, out := runRuntimeCLI(t, "version", "--check")
		if code != 0 {
			t.Fatalf("version --check failed (%d):\n%s", code, out)
		}
		for _, want := range []string{"next-prompt 0.2.2", "update available: v0.2.2 -> v0.2.3", "install --refresh"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}

		code, out = runRuntimeCLI(t, "update", "--check")
		if code != 0 || !strings.Contains(out, "update available: v0.2.2 -> v0.2.3") {
			t.Fatalf("update --check = (%d, %q)", code, out)
		}
		if _, err := os.Stat(absent); !os.IsNotExist(err) {
			t.Fatalf("version/update --check created absent NEXT_PROMPT_HOME: %v", err)
		}
	})

	t.Run("up to date", func(t *testing.T) {
		withVersion(t, "v0.2.3")
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.2.3")
			w.WriteHeader(http.StatusFound)
		})
		var buf bytes.Buffer
		if err := runUpdateCheck(&buf, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "up to date: v0.2.3") {
			t.Fatalf("unexpected output: %q", buf.String())
		}
	})

	t.Run("dev build reports development notice", func(t *testing.T) {
		withVersion(t, "0.2.3-dev+abc1234")
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.2.3")
			w.WriteHeader(http.StatusFound)
		})
		var buf bytes.Buffer
		if err := runUpdateCheck(&buf, false); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if !strings.Contains(out, "development build") || !strings.Contains(out, "latest release: v0.2.3") {
			t.Fatalf("unexpected dev build output: %q", out)
		}
	})

	t.Run("rejects cross-host redirect", func(t *testing.T) {
		withVersion(t, "0.2.2")
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://evil.example/delete-cloud/next-prompt/releases/tag/v9.9.9")
			w.WriteHeader(http.StatusFound)
		})
		var buf bytes.Buffer
		err := runUpdateCheck(&buf, false)
		if err == nil || !strings.Contains(err.Error(), "cross-host") {
			t.Fatalf("expected cross-host error, got %v", err)
		}
	})

	t.Run("rejects prerelease tag", func(t *testing.T) {
		withVersion(t, "0.2.2")
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.3.0-rc.1")
			w.WriteHeader(http.StatusFound)
		})
		var buf bytes.Buffer
		err := runUpdateCheck(&buf, false)
		if err == nil || !strings.Contains(err.Error(), "stable semver") {
			t.Fatalf("expected stable semver error, got %v", err)
		}
	})

	t.Run("rejects unrelated repo path, scheme change, non-redirect 304, and extra path segments", func(t *testing.T) {
		withVersion(t, "0.2.2")
		cases := []struct {
			name   string
			status int
			loc    string
			want   string
		}{
			{"unrelated repo", http.StatusFound, "/other/repo/releases/tag/v99.0.0", "unexpected release redirect path"},
			{"scheme change", http.StatusFound, "https://127.0.0.1/delete-cloud/next-prompt/releases/tag/v99.0.0", "scheme change"},
			{"non-redirect 304", http.StatusNotModified, "/delete-cloud/next-prompt/releases/tag/v0.2.3", "HTTP 304"},
			{"extra path segment", http.StatusFound, "/delete-cloud/next-prompt/releases/tag/v0.2.3/extra", "invalid release tag"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", tc.loc)
					w.WriteHeader(tc.status)
				})
				var buf bytes.Buffer
				err := runUpdateCheck(&buf, false)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("case %s: err = %v, want substring %q", tc.name, err, tc.want)
				}
			})
		}
	})

	t.Run("ignores NEXT_PROMPT_BIN when determining install origin and upgrade path", func(t *testing.T) {
		withVersion(t, "0.2.2")
		// Create a real executable inside a simulated Caskroom directory so InstallExecutablePath()
		// would actually accept it if runUpdateCheck mistakenly consulted NEXT_PROMPT_BIN.
		fakeBinName := "next-prompt"
		if runtime.GOOS == "windows" {
			fakeBinName = "next-prompt.exe"
		}
		fakeCaskBin := filepath.Join(t.TempDir(), "Caskroom", "next-prompt", "0.2.2", fakeBinName)
		if err := os.MkdirAll(filepath.Dir(fakeCaskBin), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fakeCaskBin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("NEXT_PROMPT_BIN", fakeCaskBin)
		withReleaseServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.2.3")
			w.WriteHeader(http.StatusFound)
		})
		var buf bytes.Buffer
		if err := runUpdateCheck(&buf, false); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if strings.Contains(out, "Caskroom") || strings.Contains(out, "brew upgrade") {
			t.Fatalf("NEXT_PROMPT_BIN hijacked upgrade guidance:\n%s", out)
		}
	})

	t.Run("accurate drift hints for modified and unmanaged states", func(t *testing.T) {
		if got := formatRuntimeDriftHint(install.RuntimeInfo{Status: install.RuntimeModified, Path: "/tmp/rt"}); !strings.Contains(got, "move or remove modified files") {
			t.Fatalf("unexpected modified runtime hint: %q", got)
		}
		if got := formatRuntimeDriftHint(install.RuntimeInfo{Status: install.RuntimeUnmanaged, Path: "/tmp/rt"}); strings.Contains(got, "install --refresh") || !strings.Contains(got, "move or remove") {
			t.Fatalf("unexpected unmanaged runtime hint: %q", got)
		}
		if got := formatModDriftHint("herdr mod", "herdr", "Herdr", install.ModInfo{Status: install.HerdrModModified, Path: "/tmp/hm"}); !strings.Contains(got, "move or remove modified files") || !strings.Contains(got, "--only herdr") {
			t.Fatalf("unexpected modified herdr hint: %q", got)
		}
		if got := formatModDriftHint("herdr mod", "herdr", "Herdr", install.ModInfo{Status: install.HerdrModUnmanaged, Path: "/tmp/hm"}); strings.Contains(got, "install --refresh") || !strings.Contains(got, "move or remove") {
			t.Fatalf("unexpected unmanaged herdr hint: %q", got)
		}
	})
}

func TestDoctorAndStatusReportRuntimeAndHerdrOutdatedAsWarnings(t *testing.T) {
	testutil.ClearModelEnv(t)
	a := testutil.ScratchApp(t)
	t.Setenv("NEXT_PROMPT_HOME", a.Data)
	t.Setenv("PASEO_HOME", filepath.Join(a.Home, "no-paseo"))
	t.Setenv("HERDR_APP_HOME", filepath.Join(a.Home, "herdr-home"))
	t.Setenv("NEXT_PROMPT_T3_STATE", filepath.Join(a.Home, "no-t3"))
	t.Setenv("LODY_DATA_DIR", filepath.Join(a.Home, "no-lody"))

	if err := a.UpdateConfig("model", []string{"magpie:stub"}); err != nil {
		t.Fatal(err)
	}
	if _, err := testutil.CaptureStdout(t, func() error {
		return install.Install(a, "runtime,herdr", false)
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate older runtime manifest + older herdr manifest (3-way outdated).
	staleRuntime := []byte("// stale runtime\n")
	rtTarget := filepath.Join(a.Path("runtime"), "paseo-plugin", "paseo-plugin.json")
	if err := os.WriteFile(rtTarget, staleRuntime, 0644); err != nil {
		t.Fatal(err)
	}
	rtManifestPath := filepath.Join(a.Path("runtime"), ".manifest.json")
	rawRT, err := os.ReadFile(rtManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var rtManifest map[string]any
	if err := json.Unmarshal(rawRT, &rtManifest); err != nil {
		t.Fatal(err)
	}
	rtManifest["files"].(map[string]any)["paseo-plugin/paseo-plugin.json"] = store.SHA256Hex(staleRuntime)
	updatedRT, _ := json.MarshalIndent(rtManifest, "", "  ")
	if err := os.WriteFile(rtManifestPath, append(updatedRT, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	herdrDir := filepath.Join(a.Home, "herdr-home", "mods", "next-prompt")
	staleHerdr := []byte("// stale herdr\n")
	if err := os.WriteFile(filepath.Join(herdrDir, "main.js"), staleHerdr, 0644); err != nil {
		t.Fatal(err)
	}
	herdrManifestPath := filepath.Join(herdrDir, ".manifest.json")
	rawH, err := os.ReadFile(herdrManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var hManifest map[string]any
	if err := json.Unmarshal(rawH, &hManifest); err != nil {
		t.Fatal(err)
	}
	hManifest["files"].(map[string]any)["main.js"] = store.SHA256Hex(staleHerdr)
	updatedH, _ := json.MarshalIndent(hManifest, "", "  ")
	if err := os.WriteFile(herdrManifestPath, append(updatedH, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	// doctor must stay exit 0 (warnings only, never hard errors).
	var doctorCode int
	doctorOut, err := testutil.CaptureStdout(t, func() error {
		var derr error
		doctorCode, derr = doctor(a, 7, false)
		return derr
	})
	if err != nil {
		t.Fatal(err)
	}
	if doctorCode != 0 {
		t.Fatalf("doctor code = %d, want 0:\n%s", doctorCode, doctorOut)
	}
	for _, want := range []string{"runtime assets are outdated", "herdr mod is outdated", "next-prompt install --refresh", "status: OK (2 warning(s))"} {
		if !strings.Contains(doctorOut, want) {
			t.Errorf("doctor missing %q:\n%s", want, doctorOut)
		}
	}

	// status text + status --json report both drift states.
	statusOut, err := testutil.CaptureStdout(t, func() error {
		return status(a)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"runtime assets outdated (run 'next-prompt install --refresh')", "herdr mod      outdated (run 'next-prompt install --refresh')"} {
		if !strings.Contains(statusOut, want) {
			t.Errorf("status missing %q:\n%s", want, statusOut)
		}
	}

	jsonOut, err := testutil.CaptureStdout(t, func() error {
		return statusJSON(a)
	})
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		RuntimeStatus string `json:"runtime_status"`
		HerdrStatus   string `json:"herdr_status"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.RuntimeStatus != "outdated" || snap.HerdrStatus != "outdated" {
		t.Fatalf("status --json drift = (runtime=%q, herdr=%q), want (outdated, outdated)", snap.RuntimeStatus, snap.HerdrStatus)
	}
}

func makeTestTarGz(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestZip(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUpdateCheckJSONAndSelfUpdateApply(t *testing.T) {
	newBinBytes := []byte("#!/bin/sh\necho updated-v0.2.9\n")
	winPEBytes := append([]byte("MZ"), []byte("fake-pe-v0.2.9")...)
	unixAsset := "next-prompt_0.2.9_darwin_arm64.tar.gz"
	winAsset := "next-prompt_0.2.9_windows_amd64.zip"
	unixTar := makeTestTarGz(t, "next-prompt", newBinBytes)
	winZip := makeTestZip(t, "next-prompt.exe", winPEBytes)
	unixSum := store.SHA256Hex(unixTar)
	winSum := store.SHA256Hex(winZip)

	var badChecksum bool
	var badRedirect bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/delete-cloud/next-prompt/releases/latest":
			w.Header().Set("Location", "/delete-cloud/next-prompt/releases/tag/v0.2.9")
			w.WriteHeader(http.StatusFound)
		case "/delete-cloud/next-prompt/releases/download/v0.2.9/checksums.txt":
			sum := unixSum
			if badChecksum {
				sum = strings.Repeat("0", 64)
			}
			fmt.Fprintf(w, "%s  %s\n%s  %s\n", sum, unixAsset, winSum, winAsset)
		case "/delete-cloud/next-prompt/releases/download/v0.2.9/" + unixAsset:
			if badRedirect {
				w.Header().Set("Location", "http://evil.example/evil.tar.gz")
				w.WriteHeader(http.StatusFound)
				return
			}
			_, _ = w.Write(unixTar)
		case "/delete-cloud/next-prompt/releases/download/v0.2.9/" + winAsset:
			_, _ = w.Write(winZip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	prevLatest, prevDL := latestReleaseURL, releaseDownloadBaseURL
	prevClient, prevDLClient := updateHTTPClient, updateDownloadClient
	prevVer, prevExe := version, updateExecutablePath
	prevGOOS, prevGOARCH := updateGOOS, updateGOARCH
	prevRefresh := updateRefreshExec
	t.Cleanup(func() {
		latestReleaseURL, releaseDownloadBaseURL = prevLatest, prevDL
		updateHTTPClient, updateDownloadClient = prevClient, prevDLClient
		version, updateExecutablePath = prevVer, prevExe
		updateGOOS, updateGOARCH = prevGOOS, prevGOARCH
		updateRefreshExec = prevRefresh
	})

	latestReleaseURL = srv.URL + "/delete-cloud/next-prompt/releases/latest"
	releaseDownloadBaseURL = srv.URL + "/delete-cloud/next-prompt/releases/download/"
	updateHTTPClient = &http.Client{
		Transport:     srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	updateDownloadClient = srv.Client()

	// 1. update --check --json reports structured update_available + can_self_update for standalone
	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "next-prompt")
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\necho old-v0.2.8\n"), 0755); err != nil {
		t.Fatal(err)
	}
	version = "0.2.8"
	updateExecutablePath = func() (string, error) { return fakeExe, nil }
	updateGOOS, updateGOARCH = "darwin", "arm64"

	var buf bytes.Buffer
	if err := runUpdateCheckWithFormat(&buf, false, true); err != nil {
		t.Fatal(err)
	}
	var chk updateCheckResult
	if err := json.Unmarshal(buf.Bytes(), &chk); err != nil {
		t.Fatalf("unmarshal update --check --json: %v (raw=%q)", err, buf.String())
	}
	if chk.Status != "update_available" || chk.Current != "v0.2.8" || chk.Latest != "v0.2.9" ||
		chk.InstallOrigin != installOriginStandalone || !chk.CanSelfUpdate {
		t.Fatalf("unexpected update --check --json: %+v", chk)
	}

	// 2. Rejects checksum mismatch without touching the binary
	badChecksum = true
	buf.Reset()
	err := runUpdateApply(&buf, true)
	badChecksum = false
	if err == nil || !strings.Contains(err.Error(), "SHA-256 checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	if got, _ := os.ReadFile(fakeExe); !strings.Contains(string(got), "old-v0.2.8") {
		t.Fatalf("binary modified on checksum mismatch: %q", string(got))
	}

	// 3. Rejects untrusted download redirect host
	badRedirect = true
	buf.Reset()
	err = runUpdateApply(&buf, true)
	badRedirect = false
	if err == nil || !strings.Contains(err.Error(), "untrusted host") {
		t.Fatalf("expected untrusted host error, got %v", err)
	}

	// 4. Rejects non-standalone (Homebrew) install
	caskExe := filepath.Join(t.TempDir(), "Caskroom", "next-prompt", "0.2.8", "next-prompt")
	if err := os.MkdirAll(filepath.Dir(caskExe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caskExe, []byte("brew-bin"), 0755); err != nil {
		t.Fatal(err)
	}
	updateExecutablePath = func() (string, error) { return caskExe, nil }
	buf.Reset()
	if err := runUpdateApply(&buf, true); err == nil || !strings.Contains(err.Error(), "only supported for standalone") {
		t.Fatalf("expected standalone-only error for Homebrew, got %v", err)
	}

	// 5. Rejects dev build
	updateExecutablePath = func() (string, error) { return fakeExe, nil }
	version = "0.2.9-dev+abc1234"
	buf.Reset()
	if err := runUpdateApply(&buf, true); err == nil || !strings.Contains(err.Error(), "development build") {
		t.Fatalf("expected dev build rejection, got %v", err)
	}

	// 6. Successful standalone self-update replaces binary and runs install --refresh
	version = "0.2.8"
	refreshedExe := ""
	updateRefreshExec = func(_ context.Context, exe string) (string, error) {
		refreshedExe = exe
		return "runtime refreshed", nil
	}
	buf.Reset()
	if err := runUpdateApply(&buf, true); err != nil {
		t.Fatalf("runUpdateApply failed: %v", err)
	}
	var applied updateApplyResult
	if err := json.Unmarshal(buf.Bytes(), &applied); err != nil {
		t.Fatalf("unmarshal update --apply --json: %v", err)
	}
	if !applied.Updated || applied.Previous != "v0.2.8" || applied.Current != "v0.2.9" || applied.RefreshOutput != "runtime refreshed" {
		t.Fatalf("unexpected apply result: %+v", applied)
	}
	if refreshedExe == "" {
		t.Fatal("expected install --refresh to be invoked with replaced executable")
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newBinBytes) {
		t.Fatalf("binary not replaced: got %q, want %q", string(got), string(newBinBytes))
	}

	// 7. Windows zip extraction & PE validation
	gotWin, err := extractBinaryFromZip(context.Background(), winZip, "next-prompt.exe")
	if err != nil || !bytes.Equal(gotWin, winPEBytes) {
		t.Fatalf("extractBinaryFromZip = (%q, %v), want %q", string(gotWin), err, string(winPEBytes))
	}
}

func TestUpdateSecurityAndEdgeCases(t *testing.T) {
	// 1. Timeout budget invariant: inner CLI budget < outer Web UI timeout < HTTP WriteTimeout
	if !(updateApplyTotalBudget < uiUpdateApplyTimeout && uiUpdateApplyTimeout < uiHTTPWriteTimeout) {
		t.Fatalf("timeout budgets out of order: cli=%v ui=%v http=%v",
			updateApplyTotalBudget, uiUpdateApplyTimeout, uiHTTPWriteTimeout)
	}

	// 2. Symlinked GOBIN is still classified as go-install (not standalone)
	if runtime.GOOS != "windows" {
		root := t.TempDir()
		realGobin := filepath.Join(root, "real-gobin")
		linkGobin := filepath.Join(root, "link-gobin")
		if err := os.MkdirAll(realGobin, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realGobin, linkGobin); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(realGobin, "next-prompt")
		if err := os.WriteFile(exe, []byte("bin"), 0755); err != nil {
			t.Fatal(err)
		}
		if got := detectInstallOrigin(exe, "", linkGobin, ""); got != installOriginGoInstall {
			t.Fatalf("detectInstallOrigin(symlinked GOBIN) = %q, want %q", got, installOriginGoInstall)
		}
	}

	// 3. Tar/Zip reject normalized aliases (sub/../next-prompt), duplicates, and non-regular zip entries
	ctx := context.Background()
	aliasTar := makeTestTarGz(t, "sub/../next-prompt", []byte("evil"))
	if _, err := extractBinaryFromTarGz(ctx, aliasTar, "next-prompt"); err == nil {
		t.Fatal("expected tar extractor to reject sub/../next-prompt")
	}

	// Duplicate entries in tar.gz
	var dupTarBuf bytes.Buffer
	gz := gzip.NewWriter(&dupTarBuf)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"next-prompt", "./next-prompt"} {
		body := []byte("v1-" + name)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	if _, err := extractBinaryFromTarGz(ctx, dupTarBuf.Bytes(), "next-prompt"); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate tar entry error, got %v", err)
	}

	// Alias & symlink & duplicate entries in zip
	aliasZip := makeTestZip(t, "sub/../next-prompt.exe", []byte("MZevil"))
	if _, err := extractBinaryFromZip(ctx, aliasZip, "next-prompt.exe"); err == nil {
		t.Fatal("expected zip extractor to reject sub/../next-prompt.exe")
	}

	var symZipBuf bytes.Buffer
	zw := zip.NewWriter(&symZipBuf)
	hdr := &zip.FileHeader{Name: "next-prompt.exe", Method: zip.Deflate}
	hdr.SetMode(os.ModeSymlink | 0777)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("/etc/passwd"))
	_ = zw.Close()
	if _, err := extractBinaryFromZip(ctx, symZipBuf.Bytes(), "next-prompt.exe"); err == nil {
		t.Fatal("expected zip extractor to reject symlink entry")
	}

	var dupZipBuf bytes.Buffer
	zw2 := zip.NewWriter(&dupZipBuf)
	for _, name := range []string{"next-prompt.exe", "./next-prompt.exe"} {
		w2, err := zw2.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w2.Write([]byte("MZdata"))
	}
	_ = zw2.Close()
	if _, err := extractBinaryFromZip(ctx, dupZipBuf.Bytes(), "next-prompt.exe"); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate zip entry error, got %v", err)
	}

	// Malformed checksums.txt row is rejected rather than silently skipped
	if _, err := parseChecksumForFile("not-a-valid-checksum-line\n"+strings.Repeat("a", 64)+"  asset.tar.gz\n", "asset.tar.gz"); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("expected malformed checksums.txt error, got %v", err)
	}

	// 4. Windows backup swap preserves user's pre-existing <exe>.old, cleans stale .np-old-* siblings, and reports rollback errors
	t.Run("windows_swap_preserves_old_and_reports_rollback", func(t *testing.T) {
		dir := t.TempDir()
		otherDir := t.TempDir()
		statePath := filepath.Join(dir, "windows-stale-backups.json")
		target := filepath.Join(dir, "next-prompt.exe")
		userOld := target + ".old"
		unrelatedFile := filepath.Join(otherDir, "important.txt")
		failedRollbackRecovery, err := uniqueWindowsBackupPath(target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("MZ-old-bin"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(userOld, []byte("user-backup"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unrelatedFile, []byte("do-not-delete"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(failedRollbackRecovery, []byte("MZ-recovery-backup"), 0644); err != nil {
			t.Fatal(err)
		}

		// Swap 1: simulate Windows locking the moved-aside backup so os.Remove fails and records it.
		prevRemove := updateRemoveFileFn
		t.Cleanup(func() { updateRemoveFileFn = prevRemove })
		updateRemoveFileFn = func(path string) error {
			return errors.New("file in use")
		}
		snap1, err := snapshotExecutable(target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := replaceExecutableBinary(ctx, snap1, []byte("MZ-v2-bin"), "windows", statePath); err != nil {
			t.Fatalf("windows swap 1 failed: %v", err)
		}
		rawState, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("expected locked backup to be recorded in %s: %v", statePath, err)
		}
		var recorded []staleWindowsBackup
		if err := json.Unmarshal(rawState, &recorded); err != nil || len(recorded) != 1 {
			t.Fatalf("unexpected recorded backups: %v (raw=%q)", err, string(rawState))
		}
		swap1Backup := recorded[0].Path
		if _, err := os.Stat(swap1Backup); err != nil {
			t.Fatalf("expected locked swap 1 backup to still exist: %v", err)
		}

		// Tamper with state file by adding an unrelated file with its exact matching SHA-256.
		recorded = append(recorded, staleWindowsBackup{
			Path:   unrelatedFile,
			SHA256: store.SHA256Hex([]byte("do-not-delete")),
		})
		tampered, _ := json.Marshal(recorded)
		if err := os.WriteFile(statePath, tampered, 0600); err != nil {
			t.Fatal(err)
		}

		// Swap 2: restore normal os.Remove -> swap 1's recorded backup is cleaned up, while
		// the tampered unrelated path, unrecorded PE recovery backup, and user .old remain untouched.
		updateRemoveFileFn = os.Remove
		snap2, err := snapshotExecutable(target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := replaceExecutableBinary(ctx, snap2, []byte("MZ-v3-bin"), "windows", statePath); err != nil {
			t.Fatalf("windows swap 2 failed: %v", err)
		}
		if _, err := os.Stat(swap1Backup); !os.IsNotExist(err) {
			t.Fatalf("expected swap 1 recorded backup (%s) to be cleaned up, stat err=%v", swap1Backup, err)
		}
		if got, _ := os.ReadFile(unrelatedFile); string(got) != "do-not-delete" {
			t.Fatalf("tampered unrelated path must NOT be deleted: %q", string(got))
		}
		if got, _ := os.ReadFile(userOld); string(got) != "user-backup" {
			t.Fatalf("pre-existing .old was modified or deleted: %q", string(got))
		}
		if got, _ := os.ReadFile(failedRollbackRecovery); string(got) != "MZ-recovery-backup" {
			t.Fatalf("unrecorded failed-rollback recovery PE backup must NOT be deleted: %q", string(got))
		}
		if got, _ := os.ReadFile(target); string(got) != "MZ-v3-bin" {
			t.Fatalf("target not updated: %q", string(got))
		}

		// Simulate swap failure AND rollback failure via test seams
		snap3, err := snapshotExecutable(target)
		if err != nil {
			t.Fatal(err)
		}
		prevReplace, prevRename := updateReplaceFileFn, updateRenameFn
		t.Cleanup(func() {
			updateReplaceFileFn, updateRenameFn = prevReplace, prevRename
		})
		renameCalls := 0
		updateRenameFn = func(oldPath, newPath string) error {
			renameCalls++
			if renameCalls == 1 {
				return os.Rename(oldPath, newPath) // backup move-aside succeeds
			}
			return errors.New("simulated rollback rename error") // rollback fails
		}
		updateReplaceFileFn = func(oldPath, newPath string) error {
			return errors.New("simulated swap-in error")
		}
		_, err = replaceExecutableBinary(ctx, snap3, []byte("MZ-v4"), "windows", statePath)
		if err == nil || !strings.Contains(err.Error(), "rollback") || !strings.Contains(err.Error(), "ALSO failed") {
			t.Fatalf("expected rollback failure report with backup path, got %v", err)
		}
	})

	// 5. Concurrent modification after staging and expired deadline are both rejected
	t.Run("concurrent_modification_after_stage_and_expired_ctx", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "next-prompt")
		if err := os.WriteFile(target, []byte("v1-bin"), 0755); err != nil {
			t.Fatal(err)
		}
		snap, err := snapshotExecutable(target)
		if err != nil {
			t.Fatal(err)
		}

		// Expired context prevents replacement
		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := replaceExecutableBinary(cancelledCtx, snap, []byte("v3-bin"), "darwin", ""); err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled error, got %v", err)
		}
		if got, _ := os.ReadFile(target); string(got) != "v1-bin" {
			t.Fatalf("target modified despite cancelled context: %q", string(got))
		}

		// Context expiring after staging (right before swap) prevents replacement
		prevAfterStage := updateAfterStageFn
		t.Cleanup(func() { updateAfterStageFn = prevAfterStage })
		lateCtx, lateCancel := context.WithCancel(context.Background())
		updateAfterStageFn = func() {
			lateCancel()
		}
		if _, err := replaceExecutableBinary(lateCtx, snap, []byte("v3-bin"), "darwin", ""); err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected late context.Canceled error, got %v", err)
		}
		if got, _ := os.ReadFile(target); string(got) != "v1-bin" {
			t.Fatalf("target modified despite late cancellation: %q", string(got))
		}

		// Modification AFTER staging (right before final verification) is detected
		updateAfterStageFn = func() {
			_ = os.WriteFile(target, []byte("v2-after-stage"), 0755)
		}
		_, err = replaceExecutableBinary(ctx, snap, []byte("v3-bin"), "darwin", "")
		if err == nil || !strings.Contains(err.Error(), "modified concurrently during update") {
			t.Fatalf("expected concurrent modification error after staging, got %v", err)
		}
		if got, _ := os.ReadFile(target); string(got) != "v2-after-stage" {
			t.Fatalf("concurrent binary was overwritten: %q", string(got))
		}
	})

	// 6. Fail-closed lock: runUpdateApply aborts if store.NewApp fails
	t.Run("fail_closed_lock", func(t *testing.T) {
		prevNewApp := updateNewAppFn
		t.Cleanup(func() { updateNewAppFn = prevNewApp })
		updateNewAppFn = func() (store.App, error) {
			return store.App{}, errors.New("app dir unavailable")
		}
		var out bytes.Buffer
		err := runUpdateApply(&out, true)
		if err == nil || !strings.Contains(err.Error(), "update lock") {
			t.Fatalf("expected fail-closed update lock error, got %v", err)
		}
	})
}
