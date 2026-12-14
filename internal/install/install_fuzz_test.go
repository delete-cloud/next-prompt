package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

// hookFixture builds a random host settings file: foreign keys and values of
// every JSON kind, the user's own hook groups, and random formatting.
type hookFixture struct {
	rng                      *rand.Rand
	indent                   string
	spacedColon, escapeSlash bool
	trailingNewline, utf8BOM bool
}

func (g *hookFixture) scalar() any {
	switch g.rng.Intn(7) {
	case 0:
		return json.Number(fmt.Sprint(g.rng.Int63())) // beyond float64 precision
	case 1:
		return json.Number("9007199254740993")
	case 2:
		return []string{"<内容>", "a/b/c", `quote " and \ slash`, "", "emoji 🙂", "tab\tline\nbreak"}[g.rng.Intn(6)]
	case 3:
		return g.rng.Intn(2) == 0
	case 4:
		return nil
	case 5:
		return json.Number("-0.5")
	default:
		return fmt.Sprintf("v%d", g.rng.Intn(1000))
	}
}

func (g *hookFixture) value(depth int) any {
	if depth > 2 || g.rng.Intn(3) > 0 {
		return g.scalar()
	}
	if g.rng.Intn(2) == 0 {
		out := []any{}
		for i := g.rng.Intn(4); i > 0; i-- {
			out = append(out, g.value(depth+1))
		}
		return out
	}
	out := map[string]any{}
	for i := g.rng.Intn(4); i > 0; i-- {
		out[fmt.Sprintf("k%d", g.rng.Intn(50))] = g.value(depth + 1)
	}
	return out
}

func (g *hookFixture) userGroups() []any {
	var groups []any
	for i := g.rng.Intn(3); i > 0; i-- {
		group := map[string]any{}
		if g.rng.Intn(2) == 0 {
			group["matcher"] = []string{"*", "Bash", ""}[g.rng.Intn(3)]
		}
		var hooks []any
		for j := g.rng.Intn(3); j > 0; j-- {
			hooks = append(hooks, map[string]any{"type": "command",
				"command": []string{"echo '<内容>'", "/usr/local/bin/notify --stop", "afplay a.aiff"}[g.rng.Intn(3)],
				"timeout": json.Number(fmt.Sprint(g.rng.Intn(60)))})
		}
		group["hooks"] = hooks
		groups = append(groups, group)
	}
	return groups
}

func (g *hookFixture) config(host string) map[string]any {
	cfg := map[string]any{}
	for i := g.rng.Intn(5); i > 0; i-- {
		cfg[fmt.Sprintf("key%d", g.rng.Intn(20))] = g.value(0)
	}
	if host == "agy" {
		if g.rng.Intn(2) == 0 {
			cfg["other-extension"] = map[string]any{"Stop": g.userGroups()}
		}
		return cfg
	}
	switch g.rng.Intn(4) {
	case 0: // no hooks key at all
	case 1:
		cfg["hooks"] = map[string]any{}
	default:
		hooks := map[string]any{}
		for _, name := range []string{"Stop", "UserPromptSubmit", "PreToolUse"} {
			if g.rng.Intn(2) == 0 {
				hooks[name] = g.userGroups()
			}
		}
		cfg["hooks"] = hooks
	}
	return cfg
}

// encode writes v the way a person or another tool might have.
func (g *hookFixture) encode(v any) []byte {
	var b bytes.Buffer
	var write func(v any, level int)
	pad := func(level int) { b.WriteString("\n" + strings.Repeat(g.indent, level)) }
	str := func(s string) {
		var q bytes.Buffer
		enc := json.NewEncoder(&q)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		out := strings.TrimSuffix(q.String(), "\n")
		if g.escapeSlash {
			out = strings.ReplaceAll(out, "/", `\/`)
		}
		b.WriteString(out)
	}
	write = func(v any, level int) {
		switch x := v.(type) {
		case map[string]any:
			if len(x) == 0 {
				b.WriteString("{}")
				return
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			b.WriteString("{")
			for i, k := range keys {
				if i > 0 {
					b.WriteString(",")
				}
				pad(level + 1)
				str(k)
				if g.spacedColon {
					b.WriteString(" : ")
				} else {
					b.WriteString(": ")
				}
				write(x[k], level+1)
			}
			pad(level)
			b.WriteString("}")
		case []any:
			if len(x) == 0 {
				b.WriteString("[]")
				return
			}
			b.WriteString("[")
			for i, e := range x {
				if i > 0 {
					b.WriteString(",")
				}
				pad(level + 1)
				write(e, level+1)
			}
			pad(level)
			b.WriteString("]")
		case string:
			str(x)
		case json.Number:
			b.WriteString(string(x))
		case bool:
			fmt.Fprint(&b, x)
		case nil:
			b.WriteString("null")
		}
	}
	write(v, 0)
	if g.trailingNewline {
		b.WriteString("\n")
	}
	out := b.Bytes()
	if g.utf8BOM {
		out = append([]byte("\xEF\xBB\xBF"), out...)
	}
	return out
}

func decodeLoose(t *testing.T, data []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(platform.StripUTF8BOM(data)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, data)
	}
	return v
}

func withoutOwnedHooks(v any) any {
	cfg, _ := v.(map[string]any)
	out := map[string]any{}
	for k, val := range cfg {
		if k == "next-prompt" {
			continue
		}
		out[k] = val
	}
	hooks, ok := out["hooks"].(map[string]any)
	if !ok {
		return out
	}
	cleaned := map[string]any{}
	for name, groups := range hooks {
		list, isList := groups.([]any)
		if !isList {
			cleaned[name] = groups
			continue
		}
		var kept []any
		for _, g := range list {
			if inner, _ := g.(map[string]any)["hooks"].([]any); len(inner) == 1 && OwnedHook(store.Object(inner[0])["command"]) {
				continue
			}
			kept = append(kept, g)
		}
		if kept == nil {
			kept = []any{}
		}
		cleaned[name] = kept
	}
	out["hooks"] = cleaned
	return out
}

// emptyHookContainers drops what install may add or uninstall may remove
// without changing behaviour: an empty or null Stop / UserPromptSubmit list and
// an empty hooks object. Everything else must match exactly.
func emptyHookContainers(v any) any {
	cfg, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, val := range cfg {
		out[k] = val
	}
	hooks, ok := out["hooks"].(map[string]any)
	if !ok {
		return out
	}
	kept := map[string]any{}
	for name, val := range hooks {
		if name == "Stop" || name == "UserPromptSubmit" {
			if list, isList := val.([]any); val == nil || isList && len(list) == 0 {
				continue
			}
		}
		kept[name] = val
	}
	if len(kept) == 0 {
		delete(out, "hooks")
	} else {
		out["hooks"] = kept
	}
	return out
}

// Property, for every host: installing keeps everything the user had,
// installing again changes no byte, and uninstalling gives back the user's
// settings. Guards past bugs: hook rewrites that lost user settings, a UTF-8
// BOM rejected as "settings must be a JSON object", and uninstall leaving
// our hooks behind.
func FuzzHostHookInstallRoundTrip(f *testing.F) {
	// Styles cover every formatting bit: indent, spaced colon, escaped slash, no trailing newline, BOM.
	for i, style := range []uint8{0, 1, 2, 4, 8, 16, 32, 45, 63} {
		f.Add(int64(i), style)
	}
	root := f.TempDir()
	f.Fuzz(func(t *testing.T, seed int64, style uint8) {
		rng := rand.New(rand.NewSource(seed))
		g := &hookFixture{rng: rng, indent: []string{"  ", "\t", "    "}[int(style)%3],
			spacedColon: style&4 != 0, escapeSlash: style&8 != 0,
			trailingNewline: style&16 == 0, utf8BOM: style&32 != 0}
		dir, err := os.MkdirTemp(root, "home")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		a := store.App{Home: dir, Data: filepath.Join(dir, "data")}
		if err := a.EnsureDirs(); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(dir, "bin directory", "next-prompt")
		for _, host := range HostHooks(a) {
			original := g.encode(g.config(host.Source))
			if err := os.MkdirAll(filepath.Dir(host.Path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(host.Path, original, 0640); err != nil {
				t.Fatal(err)
			}
			step := func(remove bool) []byte {
				if _, err := editHostHook(a, host, exe, t.TempDir(), remove); err != nil {
					t.Fatalf("%s editHostHook(remove=%v): %v\n%s", host.Source, remove, err, original)
				}
				data, err := os.ReadFile(host.Path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			installed := step(false)
			if again := step(false); !bytes.Equal(again, installed) {
				t.Fatalf("%s: second install changed bytes\nfirst:\n%s\nsecond:\n%s", host.Source, installed, again)
			}
			want := emptyHookContainers(withoutOwnedHooks(decodeLoose(t, original)))
			got := emptyHookContainers(withoutOwnedHooks(decodeLoose(t, installed)))
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("%s: install changed the user's settings\noriginal:\n%s\ninstalled:\n%s", host.Source, original, installed)
			}
			restored := step(true)
			if !reflect.DeepEqual(emptyHookContainers(decodeLoose(t, original)), emptyHookContainers(decodeLoose(t, restored))) {
				t.Fatalf("%s: uninstall did not restore the settings\noriginal:\n%s\nrestored:\n%s", host.Source, original, restored)
			}
		}
	})
}
