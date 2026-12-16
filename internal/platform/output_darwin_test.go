//go:build darwin

package platform

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

type fakeDarwinPasteboard struct {
	changeCount     int
	items           []map[string]string
	restoreCalled   bool
	restoreExecuted bool
}

func (f *fakeDarwinPasteboard) cloneItems(src []map[string]string) []map[string]string {
	out := make([]map[string]string, len(src))
	for i, item := range src {
		cp := make(map[string]string, len(item))
		for k, v := range item {
			cp[k] = v
		}
		out[i] = cp
	}
	return out
}

func (f *fakeDarwinPasteboard) Capture() (darwinPasteboardSnapshot, error) {
	return darwinPasteboardSnapshot{Items: f.cloneItems(f.items)}, nil
}

func (f *fakeDarwinPasteboard) WriteString(text string) (int, bool, error) {
	f.changeCount++
	f.items = []map[string]string{
		{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte(text))},
	}
	return f.changeCount, true, nil
}

func (f *fakeDarwinPasteboard) RestoreIfUnchanged(snap darwinPasteboardSnapshot, expectedChangeCount int, hasChangeCount bool, _ string) (bool, error) {
	f.restoreCalled = true
	if !hasChangeCount || f.changeCount != expectedChangeCount {
		f.restoreExecuted = false
		return false, nil
	}
	f.changeCount++
	f.items = f.cloneItems(snap.Items)
	f.restoreExecuted = true
	return true, nil
}

func TestM8_DarwinPasteClipboardOwnership(t *testing.T) {
	origFactory := darwinPasteboardFactory
	origKeystroke := darwinSendPasteKeystroke
	origDelay := darwinPasteRestoreDelay
	t.Cleanup(func() {
		darwinPasteboardFactory = origFactory
		darwinSendPasteKeystroke = origKeystroke
		darwinPasteRestoreDelay = origDelay
	})
	darwinPasteRestoreDelay = 0

	t.Run("unchanged changeCount restores prior multi-type clipboard", func(t *testing.T) {
		priorItems := []map[string]string{
			{
				"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("prior text 你好")),
				"public.html":            base64.StdEncoding.EncodeToString([]byte("<b>prior</b>")),
				"public.png":             base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}),
			},
		}
		pb := &fakeDarwinPasteboard{changeCount: 7, items: priorItems}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		darwinSendPasteKeystroke = func() error { return nil }

		acceptedCalled := false
		code, err := Paste("suggested prompt", func() error {
			acceptedCalled = true
			return nil
		})
		if code != 0 || err != nil {
			t.Fatalf("Paste returned (%d, %v), want (0, nil)", code, err)
		}
		if !acceptedCalled {
			t.Fatal("accepted callback was not invoked")
		}
		if !pb.restoreCalled || !pb.restoreExecuted {
			t.Fatalf("expected restore to run when changeCount unchanged: called=%v executed=%v", pb.restoreCalled, pb.restoreExecuted)
		}
		if !reflect.DeepEqual(pb.items, priorItems) {
			t.Fatalf("prior multi-type clipboard not restored: got %+v, want %+v", pb.items, priorItems)
		}
	})

	t.Run("changed changeCount skips restore and preserves user copy", func(t *testing.T) {
		priorItems := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("old text"))},
		}
		pb := &fakeDarwinPasteboard{changeCount: 3, items: priorItems}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		darwinSendPasteKeystroke = func() error { return nil }

		code, err := Paste("suggested prompt", func() error {
			// User copies new text while paste/sleep is in progress.
			if _, _, err := pb.WriteString("user new copy"); err != nil {
				return err
			}
			return nil
		})
		if code != 0 || err != nil {
			t.Fatalf("Paste returned (%d, %v), want (0, nil)", code, err)
		}
		if !pb.restoreCalled || pb.restoreExecuted {
			t.Fatalf("expected restore to be skipped when changeCount changed: called=%v executed=%v", pb.restoreCalled, pb.restoreExecuted)
		}
		want := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("user new copy"))},
		}
		if !reflect.DeepEqual(pb.items, want) {
			t.Fatalf("user's new clipboard copy was clobbered: got %+v, want %+v", pb.items, want)
		}
	})

	t.Run("keystroke failure leaves suggestion on clipboard without restoring", func(t *testing.T) {
		pb := &fakeDarwinPasteboard{
			changeCount: 1,
			items:       []map[string]string{{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("old"))}},
		}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		darwinSendPasteKeystroke = func() error { return errors.New("no accessibility permission") }

		acceptedCalled := false
		code, err := Paste("suggested prompt", func() error {
			acceptedCalled = true
			return nil
		})
		if code != 2 || err != nil {
			t.Fatalf("Paste returned (%d, %v), want (2, nil)", code, err)
		}
		if acceptedCalled || pb.restoreCalled {
			t.Fatalf("unexpected accepted=%v restoreCalled=%v on keystroke failure", acceptedCalled, pb.restoreCalled)
		}
		want := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("suggested prompt"))},
		}
		if !reflect.DeepEqual(pb.items, want) {
			t.Fatalf("suggestion was not kept on clipboard: got %+v, want %+v", pb.items, want)
		}
	})
}

func TestM8_DarwinPasteJXAFallbackRespectsUserCopy(t *testing.T) {
	origFactory := darwinPasteboardFactory
	origKeystroke := darwinSendPasteKeystroke
	origDelay := darwinPasteRestoreDelay
	t.Cleanup(func() {
		darwinPasteboardFactory = origFactory
		darwinSendPasteKeystroke = origKeystroke
		darwinPasteRestoreDelay = origDelay
	})
	darwinPasteRestoreDelay = 0
	darwinSendPasteKeystroke = func() error { return nil }

	t.Run("restores text when clipboard still matches suggestion", func(t *testing.T) {
		buf := []byte("prior plain text")
		pb := jxaPasteboard{
			runJXA: func(string, string, []byte) ([]byte, error) {
				return nil, errors.New("jxa unavailable in stub")
			},
			pbpasteFn: func() ([]byte, error) { return append([]byte(nil), buf...), nil },
			pbcopyFn: func(data []byte) error {
				buf = append([]byte(nil), data...)
				return nil
			},
		}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		if code, err := Paste("suggestion", func() error { return nil }); code != 0 || err != nil {
			t.Fatalf("Paste returned (%d, %v)", code, err)
		}
		if string(buf) != "prior plain text" {
			t.Fatalf("fallback did not restore prior text: got %q", buf)
		}
	})

	t.Run("skips restore when clipboard text changed during paste", func(t *testing.T) {
		buf := []byte("prior plain text")
		pb := jxaPasteboard{
			runJXA: func(string, string, []byte) ([]byte, error) {
				return nil, errors.New("jxa unavailable in stub")
			},
			pbpasteFn: func() ([]byte, error) { return append([]byte(nil), buf...), nil },
			pbcopyFn: func(data []byte) error {
				buf = append([]byte(nil), data...)
				return nil
			},
		}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		code, err := Paste("suggestion", func() error {
			buf = []byte("user copied something else")
			return nil
		})
		if code != 0 || err != nil {
			t.Fatalf("Paste returned (%d, %v)", code, err)
		}
		if string(buf) != "user copied something else" {
			t.Fatalf("fallback clobbered user copy: got %q", buf)
		}
	})
}

func TestM8_DarwinJXANamedPasteboardIntegration(t *testing.T) {
	if _, err := os.Stat("/usr/bin/osascript"); err != nil {
		t.Skip("/usr/bin/osascript unavailable")
	}
	pbName := fmt.Sprintf("next-prompt-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		releaseScript := `ObjC.import("AppKit"); function run(argv) { $.NSPasteboard.pasteboardWithName($(argv[0])).releaseGlobally; }`
		_ = exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-e", releaseScript, "--", pbName).Run()
	})

	pb := jxaPasteboard{name: pbName}
	origFactory := darwinPasteboardFactory
	origKeystroke := darwinSendPasteKeystroke
	origDelay := darwinPasteRestoreDelay
	t.Cleanup(func() {
		darwinPasteboardFactory = origFactory
		darwinSendPasteKeystroke = origKeystroke
		darwinPasteRestoreDelay = origDelay
	})
	darwinPasteboardFactory = func() darwinPasteboard { return pb }
	darwinSendPasteKeystroke = func() error { return nil }
	darwinPasteRestoreDelay = 10 * time.Millisecond

	// Seed the isolated named pasteboard with multi-type rich + binary content.
	initialCap, err := pb.Capture()
	if err != nil {
		t.Fatalf("initial capture on named pasteboard failed: %v", err)
	}
	wantPlain := []byte("prior UTF-8 文本\nline 2")
	wantHTML := []byte("<strong>prior</strong>")
	wantPNG := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0x02}
	seedSnap := darwinPasteboardSnapshot{
		Items: []map[string]string{
			{
				"public.utf8-plain-text": base64.StdEncoding.EncodeToString(wantPlain),
				"public.html":            base64.StdEncoding.EncodeToString(wantHTML),
				"public.png":             base64.StdEncoding.EncodeToString(wantPNG),
			},
		},
	}
	// Match initial changeCount (0 on a brand-new named pasteboard).
	_ = initialCap
	cc, hasCC, err := pb.WriteString("seed-init")
	if err != nil || !hasCC {
		t.Fatalf("seed write failed: cc=%d hasCC=%v err=%v", cc, hasCC, err)
	}
	restored, err := pb.RestoreIfUnchanged(seedSnap, cc, hasCC, "seed-init")
	if err != nil || !restored {
		t.Fatalf("seed multi-type restore failed: restored=%v err=%v", restored, err)
	}

	// (a) Unchanged changeCount -> Paste restores all multi-type items byte-for-byte.
	if code, err := Paste("suggestion 建议", func() error { return nil }); code != 0 || err != nil {
		t.Fatalf("Paste (unchanged) returned (%d, %v)", code, err)
	}
	afterUnchanged, err := pb.Capture()
	if err != nil {
		t.Fatalf("capture after unchanged Paste failed: %v", err)
	}
	if len(afterUnchanged.Items) != 1 {
		t.Fatalf("expected 1 pasteboard item after restore, got %+v", afterUnchanged.Items)
	}
	for uti, wantBytes := range map[string][]byte{
		"public.utf8-plain-text": wantPlain,
		"public.html":            wantHTML,
		"public.png":             wantPNG,
	} {
		encoded, ok := afterUnchanged.Items[0][uti]
		if !ok {
			t.Fatalf("restored pasteboard missing UTI %s: %+v", uti, afterUnchanged.Items[0])
		}
		gotBytes, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("restored UTI %s = (%x, %v), want %x", uti, gotBytes, err, wantBytes)
		}
	}

	// (b) Changed changeCount -> Paste skips restore so user's new copy survives.
	if code, err := Paste("suggestion 2", func() error {
		_, _, werr := pb.WriteString("user copied during paste")
		return werr
	}); code != 0 || err != nil {
		t.Fatalf("Paste (changed) returned (%d, %v)", code, err)
	}
	afterChanged, err := pb.Capture()
	if err != nil {
		t.Fatalf("capture after changed Paste failed: %v", err)
	}
	if got := string(afterChanged.plainTextFallback()); got != "user copied during paste" {
		t.Fatalf("Paste clobbered user copy: got %q, want %q", got, "user copied during paste")
	}
}

func TestDarwinPasteWithOptionsClipboardOnly(t *testing.T) {
	origFactory := darwinPasteboardFactory
	origKeystroke := darwinSendPasteKeystroke
	origDelay := darwinPasteRestoreDelay
	t.Cleanup(func() {
		darwinPasteboardFactory = origFactory
		darwinSendPasteKeystroke = origKeystroke
		darwinPasteRestoreDelay = origDelay
	})
	darwinPasteRestoreDelay = 0

	t.Run("clipboardOnly copies and records accepted without Cmd+V or restore", func(t *testing.T) {
		priorItems := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("prior clipboard"))},
		}
		pb := &fakeDarwinPasteboard{changeCount: 2, items: priorItems}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		keystrokeCalled := false
		darwinSendPasteKeystroke = func() error {
			keystrokeCalled = true
			return nil
		}

		acceptedCalled := false
		code, err := PasteWithOptions("herdr suggestion", true, func() error {
			acceptedCalled = true
			return nil
		})
		if code != 0 || err != nil {
			t.Fatalf("PasteWithOptions(clipboardOnly=true) = (%d, %v), want (0, nil)", code, err)
		}
		if keystrokeCalled {
			t.Fatal("clipboardOnly must not synthesize Cmd+V keystroke")
		}
		if !acceptedCalled {
			t.Fatal("clipboardOnly must invoke accepted callback")
		}
		if pb.restoreCalled {
			t.Fatal("clipboardOnly must not restore prior clipboard")
		}
		want := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("herdr suggestion"))},
		}
		if !reflect.DeepEqual(pb.items, want) {
			t.Fatalf("clipboard contents = %+v, want %+v", pb.items, want)
		}
	})

	t.Run("clipboardOnly propagates accepted error", func(t *testing.T) {
		pb := &fakeDarwinPasteboard{changeCount: 1}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		darwinSendPasteKeystroke = func() error {
			t.Fatal("clipboardOnly must not send keystroke")
			return nil
		}
		wantErr := errors.New("accept failed")
		code, err := CopyToClipboard("suggestion", func() error { return wantErr })
		if code != 1 || !errors.Is(err, wantErr) {
			t.Fatalf("CopyToClipboard = (%d, %v), want (1, %v)", code, err, wantErr)
		}
	})

	t.Run("clipboardOnly=false delegates to full paste with keystroke and restore", func(t *testing.T) {
		priorItems := []map[string]string{
			{"public.utf8-plain-text": base64.StdEncoding.EncodeToString([]byte("prior"))},
		}
		pb := &fakeDarwinPasteboard{changeCount: 5, items: priorItems}
		darwinPasteboardFactory = func() darwinPasteboard { return pb }
		keystrokeCalled := false
		darwinSendPasteKeystroke = func() error {
			keystrokeCalled = true
			return nil
		}
		code, err := PasteWithOptions("suggestion", false, func() error { return nil })
		if code != 0 || err != nil {
			t.Fatalf("PasteWithOptions(clipboardOnly=false) = (%d, %v), want (0, nil)", code, err)
		}
		if !keystrokeCalled || !pb.restoreExecuted {
			t.Fatalf("expected keystroke and restore for full paste: keystroke=%v restore=%v", keystrokeCalled, pb.restoreExecuted)
		}
	})
}
