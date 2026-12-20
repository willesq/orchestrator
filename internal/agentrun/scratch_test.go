package agentrun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestPruneScratch(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	week := DefaultScratchRetention
	id := func(n int) string { return "task-0000000" + string(rune('0'+n)) + "-0000-4000-8000-000000000000" }
	type entry struct {
		status  string
		changed time.Time
		found   bool
		err     error
	}
	ledger := map[string]entry{
		id(1): {status: StatusComplete, changed: now.Add(-week - time.Hour), found: true},    // old, done: removed
		id(2): {status: StatusComplete, changed: now.Add(-time.Hour), found: true},           // recent: kept
		id(3): {status: "in_progress", changed: now.Add(-30 * 24 * time.Hour), found: true},  // running: kept
		id(4): {status: StatusFailed, changed: now.Add(-week), found: true},                  // exactly a week: removed
		id(5): {status: StatusCancelled, changed: now.Add(-week - time.Minute), found: true}, // removed
		id(6): {},                                                                            // unknown, old dir: removed
		id(7): {},                                                                            // unknown, fresh dir: kept
		id(8): {err: errors.New("ledger locked")},                                            // unreadable: kept
		id(9): {status: "mystery", changed: now.Add(-30 * 24 * time.Hour), found: true},      // unknown status: kept
	}
	for name := range ledger {
		if err := os.MkdirAll(filepath.Join(root, name, "pr"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-week - time.Hour)
	if err := os.Chtimes(filepath.Join(root, id(6)), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(root, id(7)), now, now); err != nil {
		t.Fatal(err)
	}
	// Not task directories: left alone whatever their age.
	other := filepath.Join(root, "notes")
	_ = os.MkdirAll(other, 0o700)
	_ = os.Chtimes(other, old, old)
	outside := t.TempDir()
	link := "task-00000000-0000-4000-8000-00000000000a"
	if err := os.Symlink(outside, filepath.Join(root, link)); err != nil {
		t.Fatal(err)
	}
	ledger[link] = entry{status: StatusComplete, changed: old, found: true}
	file := "task-00000000-0000-4000-8000-00000000000b"
	_ = os.WriteFile(filepath.Join(root, file), nil, 0o600)
	ledger[file] = entry{status: StatusComplete, changed: old, found: true}

	state := func(_ context.Context, name string) (string, time.Time, bool, error) {
		e := ledger[name]
		return e.status, e.changed, e.found, e.err
	}
	got := PruneScratch(context.Background(), root, week, now, state)
	var names []string
	for _, p := range got {
		names = append(names, filepath.Base(p))
	}
	slices.Sort(names)
	if want := []string{id(1), id(4), id(5), id(6)}; !slices.Equal(names, want) {
		t.Errorf("removed %v, want %v", names, want)
	}
	for _, keep := range []string{id(2), id(3), id(7), id(8), id(9), "notes", link, file} {
		if _, err := os.Lstat(filepath.Join(root, keep)); err != nil {
			t.Errorf("%s removed: %v", keep, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("followed a symlink out of the scratch root: %v", err)
	}

	// A missing root and a cancelled context remove nothing.
	if got := PruneScratch(context.Background(), filepath.Join(root, "gone"), week, now, state); got != nil {
		t.Errorf("missing root: %v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := PruneScratch(ctx, root, 0, now, state); got != nil {
		t.Errorf("cancelled: %v", got)
	}
}
