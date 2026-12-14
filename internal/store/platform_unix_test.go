//go:build unix

package store

import (
	"bufio"
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestPythonEventLock(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the cross-language flock check")
	}
	a := scratchApp(t)
	if err := a.Append(Record{"kind": "start", "sid": "initial"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-I", "-c", `
import fcntl, json, sys
with open(sys.argv[1], "a", encoding="utf-8") as events:
    fcntl.flock(events, fcntl.LOCK_EX)
    print("locked", flush=True)
    sys.stdin.read(1)
    events.write(json.dumps({"kind": "prompt", "sid": "python", "prompt": "中文"}, ensure_ascii=False) + "\n")
`, a.Path("events.jsonl"))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	if ready, err := bufio.NewReader(output).ReadString('\n'); ready != "locked\n" || err != nil {
		t.Fatalf("Python lock handshake failed: %v", err)
	}
	type readResult struct {
		events []Record
		err    error
	}
	reading := make(chan readResult, 1)
	writing := make(chan error, 1)
	go func() {
		events, err := a.Events(0)
		reading <- readResult{events, err}
	}()
	go func() { writing <- a.Append(Record{"kind": "start", "sid": "go"}) }()
	select {
	case <-reading:
		t.Fatal("Go read completed before Python released the exclusive flock")
	case <-writing:
		t.Fatal("Go append completed before Python released the exclusive flock")
	case <-time.After(100 * time.Millisecond):
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case read := <-reading:
		if read.err != nil || len(read.events) < 2 || read.events[1]["sid"] != "python" || read.events[1]["prompt"] != "中文" {
			t.Fatalf("locked snapshot = %#v, %v", read.events, read.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-writing:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	events, err := a.Events(0)
	if err != nil || len(events) != 3 || events[2]["sid"] != "go" {
		t.Fatalf("events after both writes = %#v, %v", events, err)
	}
}
