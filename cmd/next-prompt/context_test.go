package main

import (
	"strings"
	"testing"
)

func TestCollectStyleSamplesHygiene(t *testing.T) {
	events := []record{
		{"kind": "prompt", "ts": float64(1), "sid": "s1", "prompt": "提交吧"},
		{"kind": "prompt", "ts": float64(2), "sid": "s1", "prompt": "第一行\n第二行"},
		{"kind": "prompt", "ts": float64(3), "sid": "s1", "prompt": "line1\r\nline2"},
		{"kind": "prompt", "ts": float64(4), "sid": "s1", "prompt": "Caveat: local command output"},
		{"kind": "prompt", "ts": float64(5), "sid": "s1", "prompt": "谢谢"},
		{"kind": "prompt", "ts": float64(6), "sid": "s1", "prompt": "looks good"},
		{"kind": "prompt", "ts": float64(7), "sid": "s1", "prompt": "that’s all"},
		{"kind": "prompt", "ts": float64(8), "sid": "s1", "prompt": "我先试试"},
		{"kind": "prompt", "ts": float64(9), "sid": "s1", "prompt": "ok, I’ll test it"},
		{"kind": "prompt", "ts": float64(10), "sid": "s1", "prompt": "继续跑测试"},
	}
	seed := []string{
		"跑一下单测",
		"multi\nline seed",
		"Caveat: from seed",
		"thanks",
		"我去试一下",
	}

	got := collectStyleSamples(events, seed, nil, 0, false)
	want := []string{"继续跑测试", "提交吧", "跑一下单测"}
	if len(got) != len(want) {
		t.Fatalf("collectStyleSamples = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("collectStyleSamples[%d] = %q, want %q (full: %#v)", i, got[i], want[i], got)
		}
	}
}

func TestSameTurnPromptCRLFClippedVariants(t *testing.T) {
	// CRLF throughout head, omitted middle, and tail.
	rawCRLF := strings.Repeat("H", 600) + strings.Repeat("M\r\n", 1400) + strings.Repeat("T", 600)
	rawLF := strings.ReplaceAll(rawCRLF, "\r\n", "\n")
	clippedCRLF3000 := clip(rawCRLF, 3000, 1000)
	clippedCRLF500 := clip(rawCRLF, 500, 300)

	if !sameTurnPrompt(rawCRLF, clippedCRLF3000) {
		t.Error("sameTurnPrompt(rawCRLF, clip(rawCRLF, 3000, 1000)) = false, want true")
	}
	if !sameTurnPrompt(rawLF, clippedCRLF3000) {
		t.Error("sameTurnPrompt(rawLF, clip(rawCRLF, 3000, 1000)) = false, want true")
	}
	if !sameTurnPrompt(clippedCRLF3000, clippedCRLF500) {
		t.Error("sameTurnPrompt(clip(rawCRLF,3000,1000), clip(rawCRLF,500,300)) = false, want true")
	}

	// CRLF ONLY in the omitted middle (head and tail contain zero CRLF).
	midOnlyCRLF := strings.Repeat("H", 3100) + strings.Repeat("M\r\n", 500) + strings.Repeat("T", 1100)
	midOnlyLF := strings.ReplaceAll(midOnlyCRLF, "\r\n", "\n")
	if !sameTurnPrompt(midOnlyCRLF, clip(midOnlyCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed when CRLF appears only inside omitted middle (raw vs clipped)")
	}
	if !sameTurnPrompt(midOnlyLF, clip(midOnlyCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed when CRLF appears only inside omitted middle (LF vs clipped CRLF)")
	}

	// CRLF split right on the 3000-rune head clip boundary (\r at index 2999, \n at index 3000).
	boundaryCRLF := strings.Repeat("A", 2999) + "\r\n" + strings.Repeat("B\r\n", 600) + strings.Repeat("Z", 1000)
	boundaryLF := strings.ReplaceAll(boundaryCRLF, "\r\n", "\n")
	if !sameTurnPrompt(boundaryCRLF, clip(boundaryCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed on head-boundary split CRLF (raw vs clipped)")
	}
	if !sameTurnPrompt(boundaryLF, clip(boundaryCRLF, 3000, 1000)) {
		t.Error("sameTurnPrompt failed on head-boundary split CRLF (LF vs clipped)")
	}

	// Distinct prompts with different middle lengths must STILL not match.
	diffLF := strings.Repeat("H", 3100) + strings.Repeat("M\n", 500) + "X" + strings.Repeat("T", 1100)
	if sameTurnPrompt(diffLF, clip(midOnlyLF, 3000, 1000)) {
		t.Error("sameTurnPrompt falsely matched LF prompt with different length")
	}
}
