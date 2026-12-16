package platform

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func parseFuncBody(t *testing.T, filename, funcName string) (*token.FileSet, *ast.BlockStmt) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == funcName && fn.Body != nil {
			return fset, fn.Body
		}
	}
	t.Fatalf("%s: function %s not found", filename, funcName)
	return nil, nil
}

func TestCreatePrivateFileExclusiveWindowsGCHardening(t *testing.T) {
	_, body := parseFuncBody(t, "platform_windows.go", "CreatePrivateFileExclusive")
	var (
		aclPos           token.Pos
		keepUserPos      token.Pos
		toSelfRelPos     token.Pos
		relSDVar         string
		saUsesRelSD      bool
		createFilePos    token.Pos
		keepACLAfterCF   bool
		keepRelSDAfterCF bool
	)
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			if len(node.Rhs) == 1 {
				if call, ok := node.Rhs[0].(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ToSelfRelative" {
						toSelfRelPos = call.Pos()
						if len(node.Lhs) >= 1 {
							if id, ok := node.Lhs[0].(*ast.Ident); ok {
								relSDVar = id.Name
							}
						}
					}
				}
			}
		case *ast.CompositeLit:
			if sel, ok := node.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "SecurityAttributes" {
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "SecurityDescriptor" {
						if v, ok := kv.Value.(*ast.Ident); ok && relSDVar != "" && v.Name == relSDVar {
							saUsesRelSD = true
						}
					}
				}
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := sel.X.(*ast.Ident)
			switch {
			case pkg != nil && pkg.Name == "windows" && sel.Sel.Name == "ACLFromEntries":
				aclPos = node.Pos()
			case pkg != nil && pkg.Name == "windows" && sel.Sel.Name == "CreateFile":
				createFilePos = node.Pos()
			case pkg != nil && pkg.Name == "runtime" && sel.Sel.Name == "KeepAlive" && len(node.Args) == 1:
				arg, _ := node.Args[0].(*ast.Ident)
				if arg == nil {
					return true
				}
				switch arg.Name {
				case "user":
					if aclPos.IsValid() && node.Pos() > aclPos {
						keepUserPos = node.Pos()
					}
				case "acl":
					if createFilePos.IsValid() && node.Pos() > createFilePos {
						keepACLAfterCF = true
					}
				default:
					if relSDVar != "" && arg.Name == relSDVar && createFilePos.IsValid() && node.Pos() > createFilePos {
						keepRelSDAfterCF = true
					}
				}
			}
		}
		return true
	})

	if !keepUserPos.IsValid() {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(user) after windows.ACLFromEntries")
	}
	if !toSelfRelPos.IsValid() || !saUsesRelSD {
		t.Errorf("createPrivateFileExclusive must convert SD via ToSelfRelative() and pass it in SecurityAttributes (toSelfRel=%v, relSDVar=%q, saUsesRelSD=%v)", toSelfRelPos.IsValid(), relSDVar, saUsesRelSD)
	}
	if !keepACLAfterCF {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(acl) after windows.CreateFile")
	}
	if !keepRelSDAfterCF {
		t.Error("createPrivateFileExclusive must call runtime.KeepAlive(relSD) after windows.CreateFile")
	}
}

func TestOutputLinuxAndWindowsPasteHardening(t *testing.T) {
	_, paste := parseFuncBody(t, "../engine/output.go", "Paste")
	delegatesToPasteWithOptions := false
	ast.Inspect(paste, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "PasteWithOptions" {
				delegatesToPasteWithOptions = true
			}
		}
		return true
	})
	if !delegatesToPasteWithOptions {
		t.Error("Paste must delegate to PasteWithOptions")
	}

	_, pasteWithOptions := parseFuncBody(t, "../engine/output.go", "PasteWithOptions")
	recordsPaste := false
	ast.Inspect(pasteWithOptions, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 4 {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "Accepted" {
				if lit, ok := call.Args[2].(*ast.BasicLit); ok && lit.Value == `"paste"` {
					recordsPaste = true
				}
			}
		}
		return true
	})
	if !recordsPaste {
		t.Error("PasteWithOptions must record acceptance via paste")
	}
	t.Run("linux paste avoids os.Stderr inheritance and records accepted", func(t *testing.T) {
		_, body := parseFuncBody(t, "output_linux.go", "Paste")
		var assignsOSSterr, callsAcceptedPaste bool
		ast.Inspect(body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Stderr" && i < len(node.Rhs) {
						if rhs, ok := node.Rhs[i].(*ast.SelectorExpr); ok {
							if pkg, ok := rhs.X.(*ast.Ident); ok && pkg.Name == "os" && rhs.Sel.Name == "Stderr" {
								assignsOSSterr = true
							}
						}
					}
				}
			case *ast.CallExpr:
				if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "accepted" && len(node.Args) == 0 {
					callsAcceptedPaste = true
				}
			}
			return true
		})
		if assignsOSSterr {
			t.Error("output_linux.go paste must not assign os.Stderr directly to cmd.Stderr (forked clipboard daemon FD leak)")
		}
		if !callsAcceptedPaste {
			t.Error("output_linux.go paste must invoke the acceptance callback after clipboard copy succeeds")
		}
	})

	t.Run("windows paste hides child window and records accepted", func(t *testing.T) {
		_, body := parseFuncBody(t, "output_windows.go", "Paste")
		var callsHideWindow, callsAcceptedPaste bool
		ast.Inspect(body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "HideChildWindow" {
				callsHideWindow = true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "accepted" && len(call.Args) == 0 {
				callsAcceptedPaste = true
			}
			return true
		})
		if !callsHideWindow {
			t.Error("output_windows.go paste must call hideChildWindow(cmd)")
		}
		if !callsAcceptedPaste {
			t.Error("output_windows.go paste must invoke the acceptance callback after clipboard copy succeeds")
		}
	})
}

func TestStripWindowsExeExtAndBaseCommandName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"npx.cmd", "npx"},
		{"NPX.CMD", "NPX"},
		{"uvx.exe", "uvx"},
		{"UVX.EXE", "UVX"},
		{"tool.bat", "tool"},
		{"tool.com", "tool"},
		{"agent.py", "agent.py"},
		{"agent.sh", "agent.sh"},
		{"agent", "agent"},
		{".exe", ".exe"},
		{"", ""},
	} {
		if got := stripWindowsExeExt(tc.in); got != tc.want {
			t.Errorf("stripWindowsExeExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, tc := range []struct {
		in, want string
	}{
		{"/usr/local/bin/npx", "npx"},
		{`C:\Program Files\nodejs\npx.cmd`, "npx"},
		{`C:\Users\dev\UVX.EXE`, "UVX"},
		{`C:\tools\my-agent.bat\`, "my-agent"},
		{"/opt/agents/my-agent/", "my-agent"},
		{"goose", "goose"},
		{"/", ""},
		{"", ""},
	} {
		if got := BaseCommandName(tc.in); got != tc.want {
			t.Errorf("baseCommandName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSamePathAndSameResolvedPath(t *testing.T) {
	if !samePathForOS(`C:\Users\Alice\Plugin`, `c:\users\alice\plugin`, "windows") {
		t.Fatal("samePathForOS on windows must be case-insensitive")
	}
	if samePathForOS(`/Users/Alice/Plugin`, `/users/alice/plugin`, "linux") {
		t.Fatal("samePathForOS on linux must be case-sensitive")
	}

	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0700); err != nil {
		t.Fatal(err)
	}
	if !SameResolvedPath(realDir, filepath.Join(realDir, ".", "sub", "..")) {
		t.Fatal("sameResolvedPath did not match equivalent cleaned paths")
	}
	if runtime.GOOS != "windows" {
		linkDir := filepath.Join(root, "link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if !SameResolvedPath(realDir, linkDir) {
			t.Fatal("sameResolvedPath did not match symlink to target")
		}
	}
	if SameResolvedPath(realDir, filepath.Join(root, "missing")) {
		t.Fatal("sameResolvedPath matched distinct missing path")
	}
}

func TestContextHideChildWindowCalls(t *testing.T) {
	for _, tc := range []struct {
		fn        string
		wantCalls int
	}{
		{"gitState", 1},
		{"RecallHistory", 2},
	} {
		_, body := parseFuncBody(t, "../engine/context.go", tc.fn)
		calls := 0
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "HideChildWindow" {
					calls++
				}
			}
			return true
		})
		if calls != tc.wantCalls {
			t.Errorf("context.go %s calls hideChildWindow %d time(s), want %d", tc.fn, calls, tc.wantCalls)
		}
	}
}
