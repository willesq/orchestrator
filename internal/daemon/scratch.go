package daemon

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/willesq/orchestrator/internal/agentrun"
	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/paths"
	"github.com/willesq/orchestrator/internal/supervisor"
)

// UnitScratch names the unit that removes finished tasks' scratch directories.
const UnitScratch = "task-scratch"

// scratchTick is how often finished tasks' scratch directories are looked at;
// retention is counted in days, so an hour is fine-grained enough.
const scratchTick = time.Hour

// ledgerTime is how the task ledger writes times (SQLite's datetime, UTC).
const ledgerTime = "2006-01-02 15:04:05"

// scratchUnit removes the scratch directories of tasks that finished longer
// than queue.worker.scratch_retention ago, so what they cloned or downloaded
// does not stay on disk for good.
func scratchUnit(cfg config.QueueWorkerSettings, tasks taskReader) supervisor.Unit {
	root := filepath.Join(paths.DataDir(), "tasks")
	retention := interval(cfg.ScratchRetention, agentrun.DefaultScratchRetention)
	return supervisor.Unit{
		Name:     UnitScratch,
		Detail:   "removes finished tasks' folders after " + retention.String(),
		Interval: scratchTick,
		Tick: func(ctx context.Context) {
			pruneScratch(ctx, root, retention, time.Now(), tasks)
		},
	}
}

func pruneScratch(ctx context.Context, root string, retention time.Duration, now time.Time, tasks taskReader) []string {
	removed := agentrun.PruneScratch(ctx, root, retention, now, func(ctx context.Context, id string) (string, time.Time, bool, error) {
		t, found, err := tasks.Get(ctx, id)
		if err != nil || !found {
			return "", time.Time{}, found, err
		}
		changed, err := time.ParseInLocation(ledgerTime, t.UpdatedAt, time.UTC)
		return t.Status, changed, true, err
	})
	if len(removed) > 0 {
		log.Printf("task-scratch: removed %d finished task folder(s) older than %s", len(removed), retention)
	}
	return removed
}
