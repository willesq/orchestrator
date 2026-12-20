package agentrun

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// DefaultScratchRetention is how long a finished task's scratch directory is
// kept for `orch task --retry` before PruneScratch removes it.
const DefaultScratchRetention = 7 * 24 * time.Hour

// scratchName is the shape of a task ID, which names each scratch directory.
var scratchName = regexp.MustCompile(`^task-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// TaskState reports a task's ledger status and when it last changed; found is
// false for a task the ledger no longer has.
type TaskState func(ctx context.Context, id string) (status string, changed time.Time, found bool, err error)

// PruneScratch removes the scratch directories under root that no task will
// use again, and returns the ones it removed:
//   - a task that finished (complete, failed, blocked or cancelled) more than
//     retention before now;
//   - a directory whose task the ledger does not have, untouched for retention.
//
// A pending or running task's directory, one whose state cannot be read, and
// anything not named like a task directly under root are left alone.
func PruneScratch(ctx context.Context, root string, retention time.Duration, now time.Time, state TaskState) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		// Type, not Info: a symlink named like a task is not a directory here.
		if !e.IsDir() || !scratchName.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		status, changed, found, err := state(ctx, e.Name())
		if err != nil {
			continue
		}
		if found {
			if !finished(status) || now.Sub(changed) < retention {
				continue
			}
		} else if info, err := e.Info(); err != nil || now.Sub(info.ModTime()) < retention {
			continue
		}
		if os.RemoveAll(dir) == nil {
			removed = append(removed, dir)
		}
	}
	return removed
}

func finished(status string) bool {
	switch status {
	case StatusComplete, StatusFailed, StatusBlocked, StatusCancelled:
		return true
	}
	return false
}
