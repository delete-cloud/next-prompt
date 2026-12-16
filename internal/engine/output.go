package engine

import (
	"fmt"
	"os"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func Last(a store.App, maxAge float64, source string, asJSON bool) (int, error) {
	return LastForTerminal(a, maxAge, source, "", asJSON)
}

func LastForTerminal(a store.App, maxAge float64, source, terminal string, asJSON bool) (int, error) {
	pred, stop, err := LatestSuggestionForTerminal(a, maxAge, source, terminal)
	if pred == nil || err != nil {
		return 1, err
	}
	if asJSON {
		err := store.WriteJSON(os.Stdout, store.Record{"text": pred["text"], "source": pred["source"], "sid": pred["sid"],
			"cwd": stop["cwd"], "age_s": int(store.Timestamp(time.Now()) - store.Number(pred["ts"], 0))})
		return 0, err
	}
	fmt.Println(store.Str(pred["text"]))
	return 0, nil
}

func notification(a store.App, text, source string) bool {
	if !platform.Exists(a.Path("notify")) {
		return false
	}
	sent, err := platform.Notify(text, source)
	if err != nil {
		a.LogError("notify", err)
	}
	return sent
}

func Paste(a store.App, maxAge float64, source string) (int, error) {
	pred, _, err := LatestSuggestion(a, maxAge, source)
	if err != nil {
		return 1, err
	}
	if pred == nil {
		fmt.Println("no fresh suggestion")
		return 1, nil
	}
	// macOS must record acceptance after the keystroke and before clipboard restoration.
	return platform.Paste(store.Str(pred["text"]), func() error {
		return Accepted(a, store.Str(pred["stop_id"]), "paste", "")
	})
}

func PasteWithOptions(a store.App, maxAge float64, source, terminal string, clipboardOnly bool) (int, error) {
	pred, _, err := LatestSuggestionForTerminal(a, maxAge, source, terminal)
	if err != nil {
		return 1, err
	}
	if pred == nil {
		fmt.Println("no fresh suggestion")
		return 1, nil
	}
	// macOS must record acceptance after the keystroke and before clipboard restoration.
	return platform.PasteWithOptions(store.Str(pred["text"]), clipboardOnly, func() error {
		return Accepted(a, store.Str(pred["stop_id"]), "paste", "")
	})
}
