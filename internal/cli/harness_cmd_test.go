package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/harnessmode"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
)

// harnessClient answers `orch harness` with tasks by status and records
// what it is asked to set.
type harnessClient struct {
	*fakeClient
	tasks   map[string][]*orchdv1.Task
	listErr error
	setErr  error
	reqs    []*orchdv1.SetConfigRequest
}

func (c *harnessClient) ListTasks(_ context.Context, req *orchdv1.ListTasksRequest, _ ...grpc.CallOption) (*orchdv1.ListTasksResponse, error) {
	return &orchdv1.ListTasksResponse{Tasks: c.tasks[req.GetStatus()]}, c.listErr
}

func (c *harnessClient) SetConfig(_ context.Context, req *orchdv1.SetConfigRequest, _ ...grpc.CallOption) (*orchdv1.ConfigState, error) {
	if c.setErr != nil {
		return nil, c.setErr
	}
	c.reqs = append(c.reqs, req)
	return &orchdv1.ConfigState{}, nil
}

// TestHarnessShow prints the mode without asking orchd.
func TestHarnessShow(t *testing.T) {
	isolate(t)
	out, err := run(factory(nil, errors.New("orchd is down")), "", "harness")
	if err != nil || !strings.Contains(out, "harness integration: on") {
		t.Fatalf("harness: %q, %v", out, err)
	}
}

// TestHarnessOnOffCmds: each sends harness.mode alone, confirmed; off needs
// --confirm and records unless --no-record.
func TestHarnessOnOffCmds(t *testing.T) {
	c := &harnessClient{fakeClient: &fakeClient{}}
	cf := factory(c, nil)
	if _, err := run(cf, "", "harness", "off"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("off without --confirm: %v", err)
	}
	out, err := run(cf, "", "harness", "off", "--confirm")
	if err != nil || !strings.Contains(out, "disabled, recording") {
		t.Fatalf("off: %q, %v", out, err)
	}
	out, err = run(cf, "", "harness", "off", "--confirm", "--no-record")
	if err != nil || !strings.Contains(out, "fully disabled") {
		t.Fatalf("off --no-record: %q, %v", out, err)
	}
	out, err = run(cf, "", "harness", "on")
	if err != nil || !strings.Contains(out, "harness integration: on") {
		t.Fatalf("on: %q, %v", out, err)
	}
	want := []harnessmode.Mode{harnessmode.RecordOnly, harnessmode.Off, harnessmode.On}
	if len(c.reqs) != len(want) {
		t.Fatalf("SetConfig calls = %d, want %d", len(c.reqs), len(want))
	}
	for i, m := range want {
		r := c.reqs[i]
		if len(r.GetValues()) != 1 || r.GetValues()[config.KeyHarnessMode] != `"`+string(m)+`"` || !r.GetConfirmSensitive() {
			t.Fatalf("request %d = %v", i, r)
		}
	}
}

// TestHarnessOffWarnsAboutTasks: running and waiting tasks are listed with
// what disabling does to them, before anything is changed.
func TestHarnessOffWarnsAboutTasks(t *testing.T) {
	c := &harnessClient{fakeClient: &fakeClient{}, tasks: map[string][]*orchdv1.Task{
		"in_progress": {{Id: "task-a", Agent: "dev", Status: "in_progress", UpdatedAt: "2026-12-23 10:00:00"}},
		"pending":     {{Id: "task-b", Agent: "ops", Status: "pending"}},
	}}
	out, err := run(factory(c, nil), "", "harness", "off")
	if err == nil || len(c.reqs) != 0 {
		t.Fatalf("off without --confirm changed the mode: %v", err)
	}
	for _, want := range []string{"2 headless task(s)", "interrupt their work", "task-a  dev  in_progress", "task-b  ops  pending  (since unknown)", "still recorded"} {
		if !strings.Contains(out, want) {
			t.Errorf("warning lacks %q:\n%s", want, out)
		}
	}
	out, _ = run(factory(c, nil), "", "harness", "off", "--no-record")
	if !strings.Contains(out, "orch stops tracking them") {
		t.Errorf("fully off warning:\n%s", out)
	}
}

// TestHarnessOffErrors: a task list orchd cannot give is said and does not
// block; a refused change is returned.
func TestHarnessOffErrors(t *testing.T) {
	c := &harnessClient{fakeClient: &fakeClient{}, listErr: errors.New("ledger unavailable")}
	out, err := run(factory(c, nil), "", "harness", "off", "--confirm")
	if err != nil || !strings.Contains(out, "could not list running tasks") || len(c.reqs) != 1 {
		t.Fatalf("off with no task list: %q, %v", out, err)
	}
	c = &harnessClient{fakeClient: &fakeClient{}, setErr: errors.New("only Orch.app")}
	if _, err := run(factory(c, nil), "", "harness", "off", "--confirm", "--no-record"); err == nil {
		t.Fatal("a refused change succeeded")
	}
	if _, err := run(factory(c, nil), "", "harness", "on"); err == nil {
		t.Fatal("a refused change succeeded")
	}
}

// TestHarnessOffInstructions: --instructions is stored before the mode, so
// the instruction files go straight to the chosen state; a bad value
// changes nothing.
func TestHarnessOffInstructions(t *testing.T) {
	c := &harnessClient{fakeClient: &fakeClient{}}
	if _, err := run(factory(c, nil), "", "harness", "off", "--confirm", "--instructions", "shred"); err == nil || len(c.reqs) != 0 {
		t.Fatalf("bad --instructions: %v, %d request(s)", err, len(c.reqs))
	}
	if _, err := run(factory(c, nil), "", "harness", "off", "--confirm", "--instructions", "remove"); err != nil {
		t.Fatal(err)
	}
	if len(c.reqs) != 2 || c.reqs[0].GetValues()[config.KeyHarnessInstructions] != `"remove"` ||
		c.reqs[1].GetValues()[config.KeyHarnessMode] != `"record_only"` || !c.reqs[0].GetConfirmSensitive() {
		t.Fatalf("requests = %v", c.reqs)
	}
	c = &harnessClient{fakeClient: &fakeClient{}, setErr: errors.New("refused")}
	if _, err := run(factory(c, nil), "", "harness", "off", "--confirm", "--instructions", "ignore"); err == nil {
		t.Fatal("a refused instructions change succeeded")
	}
}
