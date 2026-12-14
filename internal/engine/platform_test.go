package engine

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/delete-cloud/next-prompt/internal/platform"
	"github.com/delete-cloud/next-prompt/internal/store"
	"github.com/delete-cloud/next-prompt/internal/testutil"
)

func TestEventFileLocks(t *testing.T) {
	a := testutil.ScratchApp(t)
	if err := a.Append(store.Record{"sid": "first"}); err != nil {
		t.Fatal(err)
	}
	open := func(flags, mode int) *os.File {
		t.Helper()
		f, err := a.OpenEvents(flags, mode)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	exclusive := open(os.O_RDWR, platform.LockExclusive)
	defer exclusive.Close()
	readStarted := make(chan struct{})
	read := make(chan error, 1)
	go func() {
		close(readStarted)
		_, err := a.Events(0)
		read <- err
	}()
	<-readStarted
	assertBlocked := func(operation string, done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("%s completed while its lock should block: %v", operation, err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	await := func(operation string, done <-chan error) {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s failed: %v", operation, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not complete", operation)
		}
	}
	assertBlocked("reader behind exclusive lock", read)
	if err := exclusive.Close(); err != nil {
		t.Fatal(err)
	}
	await("released reader", read)

	shared := open(os.O_RDONLY, platform.LockShared)
	defer shared.Close()
	anotherReader := make(chan error, 1)
	go func() {
		_, err := a.Events(0)
		anotherReader <- err
	}()
	await("concurrent shared reader", anotherReader)
	writer := make(chan error, 1)
	go func() {
		writer <- a.Append(store.Record{"sid": "second"})
	}()
	assertBlocked("writer behind shared lock", writer)
	if err := shared.Close(); err != nil {
		t.Fatal(err)
	}
	await("released writer", writer)

	// Read-and-append operations must still append after reading the log.
	if err := Accepted(a, "stop", "test", "claude"); err != nil {
		t.Fatal(err)
	}
	events, err := a.Events(0)
	if err != nil {
		t.Fatal(err)
	}
	var sids []string
	for _, event := range events {
		sids = append(sids, store.Str(event["sid"]))
	}
	if !slices.Equal(sids, []string{"first", "second", ""}) || events[2]["stop_id"] != "stop" || events[2]["via"] != "test" {
		t.Fatalf("unexpected log contents after concurrent append and accept: %#v", events)
	}
}
