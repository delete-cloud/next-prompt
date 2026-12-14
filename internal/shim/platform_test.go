package shim

import (
	"runtime"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
)

func TestLodyPlatform(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, want string }{
		{"windows", "amd64", "win32-x64"},
		{"windows", "arm64", "win32-arm64"},
		{"linux", "arm64", "linux-arm64"},
		{"linux", "amd64", "linux-x64"},
		{"darwin", "arm64", "darwin-arm64"},
		{"darwin", "amd64", "darwin-x64"},
	} {
		if got := platform.LodyPlatform(tc.goos, tc.goarch); got != tc.want {
			t.Errorf("lodyPlatform(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
		}
		if tc.goos == runtime.GOOS && tc.goarch == runtime.GOARCH && claudePlatform() != tc.want {
			t.Errorf("claudePlatform() = %q, want %q", claudePlatform(), tc.want)
		}
	}
}
