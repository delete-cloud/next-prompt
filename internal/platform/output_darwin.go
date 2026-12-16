//go:build darwin

package platform

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

func Notify(text, source string) (bool, error) {
	exe, err := exec.LookPath("terminal-notifier")
	if err != nil {
		exe = "/opt/homebrew/bin/terminal-notifier"
		if !Exists(exe) {
			return false, nil
		}
	}
	if strings.HasPrefix(text, "-") || strings.HasPrefix(text, "[") {
		text = "\\" + text
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = exec.CommandContext(ctx, exe, "-title", "next prompt · "+source, "-message", text, "-group", "next-prompt").Run()
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	} else if _, exited := err.(*exec.ExitError); !exited {
		return false, err
	}
	return false, nil
}

const darwinClipboardTimeout = 5 * time.Second

const jxaPasteboardCaptureScript = `
ObjC.import("AppKit");
ObjC.import("Foundation");
function run(argv) {
  var name = argv.length > 0 ? argv[0] : "";
  var pb = name ? $.NSPasteboard.pasteboardWithName($(name)) : $.NSPasteboard.generalPasteboard;
  var items = [];
  var pbItems = pb.pasteboardItems;
  if (pbItems && !pbItems.isNil()) {
    for (var i = 0; i < pbItems.count; i++) {
      var it = pbItems.objectAtIndex(i);
      var types = it.types;
      var rec = {};
      if (types && !types.isNil()) {
        for (var j = 0; j < types.count; j++) {
          var tObj = types.objectAtIndex(j);
          var t = ObjC.unwrap(tObj);
          var d = it.dataForType(tObj);
          if (d && !d.isNil()) {
            rec[t] = ObjC.unwrap(d.base64EncodedStringWithOptions(0));
          }
        }
      }
      if (Object.keys(rec).length > 0) {
        items.push(rec);
      }
    }
  }
  return JSON.stringify({changeCount: Number(pb.changeCount), items: items});
}
`

const jxaPasteboardWriteScript = `
ObjC.import("AppKit");
ObjC.import("Foundation");
function run(argv) {
  var name = argv.length > 0 ? argv[0] : "";
  var pb = name ? $.NSPasteboard.pasteboardWithName($(name)) : $.NSPasteboard.generalPasteboard;
  var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
  var str = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding);
  if (!str || str.isNil()) {
    throw new Error("invalid UTF-8 input");
  }
  pb.clearContents;
  if (!pb.setStringForType(str, $.NSPasteboardTypeString)) {
    throw new Error("setStringForType failed");
  }
  return JSON.stringify({changeCount: Number(pb.changeCount)});
}
`

const jxaPasteboardRestoreScript = `
ObjC.import("AppKit");
ObjC.import("Foundation");
function run(argv) {
  var name = argv.length > 0 ? argv[0] : "";
  var pb = name ? $.NSPasteboard.pasteboardWithName($(name)) : $.NSPasteboard.generalPasteboard;
  var data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
  var str = $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding);
  if (!str || str.isNil()) {
    throw new Error("invalid UTF-8 input");
  }
  var payload = JSON.parse(ObjC.unwrap(str));
  if (Number(pb.changeCount) !== payload.expectedChangeCount) {
    return JSON.stringify({restored: false, changeCount: Number(pb.changeCount)});
  }
  pb.clearContents;
  var items = payload.items || [];
  if (items.length > 0) {
    var arr = $.NSMutableArray.alloc.init;
    for (var i = 0; i < items.length; i++) {
      var rec = items[i];
      var item = $.NSPasteboardItem.alloc.init;
      var keys = Object.keys(rec);
      var anySet = false;
      for (var j = 0; j < keys.length; j++) {
        var k = keys[j];
        try {
          var nsData = $.NSData.alloc.initWithBase64EncodedStringOptions($(rec[k]), 0);
          if (nsData && !nsData.isNil()) {
            item.setDataForType(nsData, $(k));
            anySet = true;
          }
        } catch (e) {}
      }
      if (anySet) {
        arr.addObject(item);
      }
    }
    if (arr.count > 0 && !pb.writeObjects(arr)) {
      throw new Error("writeObjects failed");
    }
  }
  return JSON.stringify({restored: true, changeCount: Number(pb.changeCount)});
}
`

type darwinPasteboardSnapshot struct {
	Items    []map[string]string
	Text     []byte
	TextOnly bool
}

func (s darwinPasteboardSnapshot) plainTextFallback() []byte {
	if s.TextOnly {
		return s.Text
	}
	for _, item := range s.Items {
		for _, uti := range []string{"public.utf8-plain-text", "NSStringPboardType"} {
			if encoded, ok := item[uti]; ok {
				if raw, err := base64.StdEncoding.DecodeString(encoded); err == nil {
					return raw
				}
			}
		}
	}
	return nil
}

type darwinPasteboard interface {
	Capture() (darwinPasteboardSnapshot, error)
	WriteString(text string) (changeCount int, hasChangeCount bool, err error)
	RestoreIfUnchanged(snap darwinPasteboardSnapshot, expectedChangeCount int, hasChangeCount bool, writtenText string) (bool, error)
}

type jxaPasteboard struct {
	name      string
	runJXA    func(script, pbName string, stdin []byte) ([]byte, error)
	pbpasteFn func() ([]byte, error)
	pbcopyFn  func([]byte) error
}

func darwinUTF8Env() []string {
	return append(os.Environ(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
}

func runDarwinJXA(script, pbName string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	args := []string{"-l", "JavaScript", "-e", script}
	if pbName != "" {
		args = append(args, "--", pbName)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", args...)
	cmd.Env = darwinUTF8Env()
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.Output()
}

func runDarwinPbpaste() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pbpaste")
	cmd.Env = darwinUTF8Env()
	return cmd.Output()
}

func runDarwinPbcopy(data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pbcopy")
	cmd.Env = darwinUTF8Env()
	cmd.Stdin = bytes.NewReader(data)
	return cmd.Run()
}

func (p jxaPasteboard) jxaRunner() func(script, pbName string, stdin []byte) ([]byte, error) {
	if p.runJXA != nil {
		return p.runJXA
	}
	return runDarwinJXA
}

func (p jxaPasteboard) pbpaste() ([]byte, error) {
	if p.pbpasteFn != nil {
		return p.pbpasteFn()
	}
	return runDarwinPbpaste()
}

func (p jxaPasteboard) pbcopy(data []byte) error {
	if p.pbcopyFn != nil {
		return p.pbcopyFn(data)
	}
	return runDarwinPbcopy(data)
}

func (p jxaPasteboard) Capture() (darwinPasteboardSnapshot, error) {
	out, err := p.jxaRunner()(jxaPasteboardCaptureScript, p.name, nil)
	if err == nil {
		var resp struct {
			ChangeCount int                 `json:"changeCount"`
			Items       []map[string]string `json:"items"`
		}
		if jerr := json.Unmarshal(bytes.TrimSpace(out), &resp); jerr == nil {
			return darwinPasteboardSnapshot{Items: resp.Items}, nil
		}
	}
	if p.name != "" {
		if err != nil {
			return darwinPasteboardSnapshot{}, err
		}
		return darwinPasteboardSnapshot{}, fmt.Errorf("invalid JXA pasteboard capture response")
	}
	old, perr := p.pbpaste()
	if perr != nil {
		return darwinPasteboardSnapshot{}, perr
	}
	return darwinPasteboardSnapshot{Text: old, TextOnly: true}, nil
}

func (p jxaPasteboard) WriteString(text string) (int, bool, error) {
	out, err := p.jxaRunner()(jxaPasteboardWriteScript, p.name, []byte(text))
	if err == nil {
		var resp struct {
			ChangeCount int `json:"changeCount"`
		}
		if jerr := json.Unmarshal(bytes.TrimSpace(out), &resp); jerr == nil {
			return resp.ChangeCount, true, nil
		}
	}
	if p.name != "" {
		if err != nil {
			return 0, false, err
		}
		return 0, false, fmt.Errorf("invalid JXA pasteboard write response")
	}
	if perr := p.pbcopy([]byte(text)); perr != nil {
		return 0, false, perr
	}
	return 0, false, nil
}

func (p jxaPasteboard) RestoreIfUnchanged(snap darwinPasteboardSnapshot, expectedChangeCount int, hasChangeCount bool, writtenText string) (bool, error) {
	if !snap.TextOnly && hasChangeCount {
		payload, err := json.Marshal(struct {
			ExpectedChangeCount int                 `json:"expectedChangeCount"`
			Items               []map[string]string `json:"items"`
		}{
			ExpectedChangeCount: expectedChangeCount,
			Items:               snap.Items,
		})
		if err != nil {
			return false, err
		}
		out, err := p.jxaRunner()(jxaPasteboardRestoreScript, p.name, payload)
		if err == nil {
			var resp struct {
				Restored    bool `json:"restored"`
				ChangeCount int  `json:"changeCount"`
			}
			if jerr := json.Unmarshal(bytes.TrimSpace(out), &resp); jerr == nil {
				return resp.Restored, nil
			}
		}
		if p.name != "" {
			if err != nil {
				return false, err
			}
			return false, fmt.Errorf("invalid JXA pasteboard restore response")
		}
	}
	// Fallback when JXA is unavailable: only restore if the clipboard still holds our suggestion.
	current, err := p.pbpaste()
	if err != nil {
		return false, err
	}
	if string(current) != writtenText {
		return false, nil
	}
	if err := p.pbcopy(snap.plainTextFallback()); err != nil {
		return false, err
	}
	return true, nil
}

func sendDarwinPasteKeystroke() error {
	ctx, cancel := context.WithTimeout(context.Background(), darwinClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", `tell application "System Events" to keystroke "v" using command down`)
	return cmd.Run()
}

var (
	darwinPasteboardFactory  = func() darwinPasteboard { return jxaPasteboard{} }
	darwinSendPasteKeystroke = sendDarwinPasteKeystroke
	darwinPasteRestoreDelay  = 500 * time.Millisecond
)

func Paste(text string, accepted func() error) (int, error) {
	pb := darwinPasteboardFactory()
	snapshot, err := pb.Capture()
	if err != nil {
		return 1, err
	}
	changeCount, hasChangeCount, err := pb.WriteString(text)
	if err != nil {
		return 1, err
	}
	if err := darwinSendPasteKeystroke(); err != nil {
		fmt.Println("could not paste (the calling app needs Accessibility permission); the suggestion is on the clipboard")
		return 2, nil
	}
	acceptedErr := accepted()
	time.Sleep(darwinPasteRestoreDelay)
	if _, err := pb.RestoreIfUnchanged(snapshot, changeCount, hasChangeCount, text); err != nil {
		return 1, err
	}
	return 0, acceptedErr
}

// CopyToClipboard writes text to the clipboard and invokes accepted without synthesizing Cmd+V
// or restoring the prior clipboard contents.
func CopyToClipboard(text string, accepted func() error) (int, error) {
	pb := darwinPasteboardFactory()
	if _, _, err := pb.WriteString(text); err != nil {
		return 1, err
	}
	fmt.Println("copied to clipboard")
	if err := accepted(); err != nil {
		return 1, err
	}
	return 0, nil
}

func PasteWithOptions(text string, clipboardOnly bool, accepted func() error) (int, error) {
	if clipboardOnly {
		return CopyToClipboard(text, accepted)
	}
	return Paste(text, accepted)
}
