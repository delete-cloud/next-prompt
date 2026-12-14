package shim

import (
	"testing"
)

func TestClaudeReleaseOrder(t *testing.T) {
	for _, pair := range [][2]string{
		{"2.1.99", "2.1.331"},
		{"2.1.331-rc.2", "2.1.331-rc.10"},
		{"2.1.331-rc.9", "2.1.331"},
		{"2.1.331-1", "2.1.331-alpha"},
	} {
		a, b := claudeReleasePattern.FindStringSubmatch(pair[0]), claudeReleasePattern.FindStringSubmatch(pair[1])
		if a == nil || b == nil || compareClaudeRelease(a, b) >= 0 {
			t.Errorf("misordered releases: %v", pair)
		}
	}
}
