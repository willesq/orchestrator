package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/willesq/orchestrator/internal/agentrun"
	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/queue"
)

// ledgerTasks is a task ledger keyed by ID.
type ledgerTasks map[string]queue.Task

func (l ledgerTasks) List(context.Context, queue.ListFilter) ([]queue.Task, error) { return nil, nil }

func (l ledgerTasks) Get(_ context.Context, id string) (queue.Task, bool, error) {
	t, ok := l[id]
	return t, ok, nil
}

func TestPruneScratchReadsTheLedger(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	old := now.Add(-8 * 24 * time.Hour).Format(ledgerTime)
	const (
		done    = "task-11111111-1111-4111-8111-111111111111"
		recent  = "task-22222222-2222-4222-8222-222222222222"
		running = "task-33333333-3333-4333-8333-333333333333"
		garbled = "task-44444444-4444-4444-8444-444444444444"
	)
	tasks := ledgerTasks{
		done:    {ID: done, Status: agentrun.StatusComplete, UpdatedAt: old},
		recent:  {ID: recent, Status: agentrun.StatusFailed, UpdatedAt: now.Add(-time.Hour).Format(ledgerTime)},
		running: {ID: running, Status: "in_progress", UpdatedAt: old},
		garbled: {ID: garbled, Status: agentrun.StatusComplete, UpdatedAt: "yesterday"},
	}
	for id := range tasks {
		if err := os.MkdirAll(filepath.Join(root, id, "pr"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := pruneScratch(context.Background(), root, agentrun.DefaultScratchRetention, now, tasks)
	if len(got) != 1 || filepath.Base(got[0]) != done {
		t.Errorf("removed %v, want only %s", got, done)
	}
	for _, id := range []string{recent, running, garbled} {
		if _, err := os.Stat(filepath.Join(root, id)); err != nil {
			t.Errorf("%s removed: %v", id, err)
		}
	}
}

func TestScratchUnit(t *testing.T) {
	t.Setenv("ORCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	u := scratchUnit(config.QueueWorkerSettings{ScratchRetention: "72h"}, ledgerTasks{})
	if u.Name != UnitScratch || u.Interval != scratchTick || u.Tick == nil || !strings.Contains(u.Detail, "72h") {
		t.Errorf("unit = %+v", u)
	}
	u.Tick(context.Background()) // no tasks folder yet: nothing to do
	for _, spec := range []string{"", "soon", "-1h"} {
		if u := scratchUnit(config.QueueWorkerSettings{ScratchRetention: spec}, ledgerTasks{}); !strings.Contains(u.Detail, "168h") {
			t.Errorf("%q: detail %q, want the default retention", spec, u.Detail)
		}
	}
}
