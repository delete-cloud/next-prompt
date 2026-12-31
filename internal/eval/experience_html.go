package eval

import (
	"errors"
	"html/template"
	"os"
	"path/filepath"
	"strings"

	"github.com/delete-cloud/next-prompt/internal/store"
)

const experienceHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>next-prompt experience</title>
<style>
body{margin:3vw auto;padding:0 1rem;max-width:76rem;background:#f4f7fa;color:#12334b;font:16px system-ui}
pre{overflow:auto;line-height:1.6;background:white;border-left:4px solid #04796d;padding:1.2rem}
</style></head><body>
<h1>Prediction experience</h1>
<p>Local aggregates only. Bucket and version IDs are anonymous within this report.</p>
<pre>{{.}}</pre>
</body></html>
`

// O_EXCL protects existing files. Also reserve state names before first use,
// including when the output directory is a symlink to the data directory.
func checkExperiencePath(a store.App, path string) error {
	name := strings.ToLower(strings.TrimRight(filepath.Base(path), ". "))
	switch name {
	case "events.jsonl", "eval.jsonl", "config.json", "ignored.json", "style_seed.json", "daily_cap.json",
		"disabled", "notify", "errors.log", "worker.log", "jobs", "backups", "samples", "dedupe", "herdr", "runtime":
	default:
		if !strings.HasSuffix(name, ".lock") {
			return nil
		}
	}
	data, err := os.Stat(a.Data)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if os.SameFile(data, parent) {
		return errors.New("--html cannot target a next-prompt state file")
	}
	return nil
}

func writeExperienceHTML(a store.App, path, summary string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := checkExperiencePath(a, path); err != nil {
		return err
	}
	t, err := template.New("experience").Parse(experienceHTML)
	if err != nil {
		return err
	}
	// Never truncate an existing log (or follow a symlink to one).
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = t.Execute(f, summary)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}
