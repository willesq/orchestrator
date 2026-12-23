package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/harnessmode"
	"github.com/willesq/orchestrator/internal/install"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
)

// harnessValue is harness.mode set to mode, as SetConfig takes it.
func harnessValue(mode string) map[string]string {
	return map[string]string{config.KeyHarnessMode: `"` + mode + `"`}
}

// storedHarnessMode is harness.mode as c's store holds it.
func storedHarnessMode(t *testing.T, c *configService) string {
	t.Helper()
	mode, err := config.HarnessModeIn(context.Background(), c.db)
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

// fileHarnessMode is the mode file in c's data directory, "" for none.
func fileHarnessMode(t *testing.T, c *configService) string {
	t.Helper()
	mode, err := harnessmode.Read(c.dataDir)
	if err != nil {
		return ""
	}
	return string(mode)
}

// TestSetConfigHarnessModeRefusals: harness.mode is changed only by the
// operator, confirmed, on its own, to a known mode, and never to off while
// a spaces policy is kept. A refusal stores and writes nothing.
func TestSetConfigHarnessModeRefusals(t *testing.T) {
	harness := callerCtx(callerAuth{pid: 7, harness: "claude"})
	cases := []struct {
		name    string
		ctx     context.Context
		values  map[string]string
		confirm bool
		policy  bool
		want    codes.Code
	}{
		{"an agent session", harness, harnessValue("off"), true, false, codes.PermissionDenied},
		{"a queued task", taskCtx("task-1"), harnessValue("off"), true, false, codes.PermissionDenied},
		{"with another key", operatorCtx, map[string]string{config.KeyHarnessMode: `"off"`, "docs.include_forks": "true"}, true, false, codes.InvalidArgument},
		{"unconfirmed", operatorCtx, harnessValue("record_only"), false, false, codes.FailedPrecondition},
		{"unknown mode", operatorCtx, harnessValue("sideways"), true, false, codes.InvalidArgument},
		{"off under a policy", operatorCtx, harnessValue("off"), true, true, codes.FailedPrecondition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := configSvc(t)
			c.policyKept = func() bool { return tc.policy }
			_, err := c.set(tc.ctx, &orchdv1.SetConfigRequest{Values: tc.values, ConfirmSensitive: tc.confirm})
			if grpcstatus.Code(err) != tc.want {
				t.Fatalf("set = %v, want %v", err, tc.want)
			}
			if got := storedHarnessMode(t, c); got != "on" {
				t.Fatalf("refused, yet stored %q", got)
			}
			if got := fileHarnessMode(t, c); got != "" {
				t.Fatalf("refused, yet wrote the mode file: %q", got)
			}
		})
	}
}

// TestSetConfigHarnessMode: each mode is stored and mirrored into the mode
// file; record_only is allowed under a policy.
func TestSetConfigHarnessMode(t *testing.T) {
	c := configSvc(t)
	policy := false
	c.policyKept = func() bool { return policy }
	for _, step := range []struct {
		mode   string
		policy bool
	}{{"record_only", false}, {"off", false}, {"on", false}, {"record_only", true}} {
		policy = step.policy
		st, err := c.set(operatorCtx, &orchdv1.SetConfigRequest{Values: harnessValue(step.mode), ConfirmSensitive: true})
		if err != nil {
			t.Fatalf("set %s: %v", step.mode, err)
		}
		if f := configField(t, st, config.KeyHarnessMode); f.GetValue() != `"`+step.mode+`"` || f.GetPendingRestart() {
			t.Fatalf("field after %s = %v", step.mode, f)
		}
		if got := storedHarnessMode(t, c); got != step.mode {
			t.Fatalf("stored %q, want %q", got, step.mode)
		}
		if got := fileHarnessMode(t, c); got != step.mode {
			t.Fatalf("mode file %q, want %q", got, step.mode)
		}
	}
}

// TestSetConfigHarnessModeFileFails: a mode file that cannot be written is
// removed, so readers ask orch.db rather than trust an old On.
func TestSetConfigHarnessModeFileFails(t *testing.T) {
	c := configSvc(t)
	if err := harnessmode.Write(c.dataDir, harnessmode.On); err != nil {
		t.Fatal(err)
	}
	// A directory in the file's place cannot be renamed over.
	path := harnessmode.Path(c.dataDir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.set(operatorCtx, &orchdv1.SetConfigRequest{Values: harnessValue("record_only"), ConfirmSensitive: true}); err != nil {
		t.Fatal(err)
	}
	if got := storedHarnessMode(t, c); got != "record_only" {
		t.Fatalf("stored %q", got)
	}
	if got := harnessmode.Current(c.dataDir, func() (harnessmode.Mode, error) { return harnessmode.Mode(storedHarnessMode(t, c)), nil }); got != harnessmode.RecordOnly {
		t.Fatalf("readers see %q", got)
	}
}

// TestSyncHarnessMode: orchd writes the stored mode at start, and removes
// the file when the store cannot be read.
func TestSyncHarnessMode(t *testing.T) {
	c := configSvc(t)
	if err := config.ApplyStore(context.Background(), c.db, map[string]any{config.KeyHarnessMode: "off"}, true, "test"); err != nil {
		t.Fatal(err)
	}
	c.syncHarnessMode(context.Background())
	if got := fileHarnessMode(t, c); got != "off" {
		t.Fatalf("mode file %q, want off", got)
	}
	_ = c.db.Close()
	c.syncHarnessMode(context.Background())
	if _, err := os.Stat(harnessmode.Path(c.dataDir)); !os.IsNotExist(err) {
		t.Fatalf("unreadable store left the mode file: %v", err)
	}
	// No data directory writes nothing.
	c.dataDir = ""
	c.publishHarnessMode(harnessmode.Off)
}

// TestHarnessGates: a policy is applied only while harness integration is
// on, and a task is refused only while it is off; a store that cannot be
// read refuses both.
func TestHarnessGates(t *testing.T) {
	c := configSvc(t)
	s := &server{config: c}
	req := &orchdv1.DispatchRequest{Agent: "dev", Body: "do it"}
	for _, tc := range []struct {
		mode                          string
		applyRefused, dispatchRefused bool
	}{{"on", false, false}, {"record_only", true, false}, {"off", true, true}} {
		if err := config.ApplyStore(context.Background(), c.db, map[string]any{config.KeyHarnessMode: tc.mode}, true, "test"); err != nil {
			t.Fatal(err)
		}
		applyErr := c.refuseApplyWhileHarnessDisabled(context.Background())
		dispatchErr := s.refuseDispatchWhileHarnessOff(context.Background())
		if tc.applyRefused != (grpcstatus.Code(applyErr) == codes.FailedPrecondition) || (applyErr != nil) != tc.applyRefused ||
			tc.dispatchRefused != (grpcstatus.Code(dispatchErr) == codes.FailedPrecondition) || (dispatchErr != nil) != tc.dispatchRefused {
			t.Fatalf("%s: apply %v, dispatch %v", tc.mode, applyErr, dispatchErr)
		}
	}
	if _, err := s.Dispatch(context.Background(), req); grpcstatus.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Dispatch while off = %v", err)
	}
	if _, err := s.ApplySpaces(operatorCtx, &orchdv1.ApplySpacesRequest{ReviewedRevision: 1}); grpcstatus.Code(err) == codes.OK {
		t.Fatal("ApplySpaces with no spaces engine succeeded")
	}
	_ = c.db.Close()
	if err := c.refuseApplyWhileHarnessDisabled(context.Background()); grpcstatus.Code(err) != codes.FailedPrecondition {
		t.Fatalf("apply with an unreadable store = %v", err)
	}
	if err := s.refuseDispatchWhileHarnessOff(context.Background()); grpcstatus.Code(err) != codes.FailedPrecondition {
		t.Fatalf("dispatch with an unreadable store = %v", err)
	}
	if err := (&server{}).refuseDispatchWhileHarnessOff(context.Background()); err != nil {
		t.Fatalf("no config service = %v", err)
	}
}

// TestStoredInstructionsState: the instructions provider in orchd reads the
// switch from orchd's own store; a store it cannot read is on.
func TestStoredInstructionsState(t *testing.T) {
	c := configSvc(t)
	state := storedInstructionsState(c.db)
	if st := state(); st != (install.InstructionsState{}) {
		t.Fatalf("default = %+v", st)
	}
	for _, step := range []struct {
		values map[string]any
		want   install.InstructionsState
	}{
		{map[string]any{config.KeyHarnessInstructions: "remove"}, install.InstructionsState{}},
		{map[string]any{config.KeyHarnessMode: "record_only"}, install.InstructionsState{Disabled: true, RemoveImports: true}},
		{map[string]any{config.KeyHarnessInstructions: "ignore"}, install.InstructionsState{Disabled: true}},
		{map[string]any{config.KeyHarnessMode: "off"}, install.InstructionsState{Disabled: true}},
	} {
		if err := config.ApplyStore(context.Background(), c.db, step.values, true, "test"); err != nil {
			t.Fatal(err)
		}
		if st := state(); st != step.want {
			t.Fatalf("after %v: %+v, want %+v", step.values, st, step.want)
		}
	}
	_ = c.db.Close()
	if st := state(); st != (install.InstructionsState{}) {
		t.Fatalf("unreadable store = %+v", st)
	}
}
