package eval

import (
	"html/template"
	"os"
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

func writeExperienceHTML(path, summary string) error {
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
