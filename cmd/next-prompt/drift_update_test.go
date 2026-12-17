package main

import (
	"bytes"
	"encoding/json"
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
		if got := formatHerdrDriftHint(install.HerdrModInfo{Status: install.HerdrModModified, Path: "/tmp/hm"}); !strings.Contains(got, "move or remove modified files") || !strings.Contains(got, "--only herdr") {
			t.Fatalf("unexpected modified herdr hint: %q", got)
		}
		if got := formatHerdrDriftHint(install.HerdrModInfo{Status: install.HerdrModUnmanaged, Path: "/tmp/hm"}); strings.Contains(got, "install --refresh") || !strings.Contains(got, "move or remove") {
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
