package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/willesq/orchestrator/internal/config"
	"github.com/willesq/orchestrator/internal/harnessmode"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
)

// The harness integration switch (harness.mode). orchd stores it like any
// setting and mirrors it into the mode file the hooks and MCP servers read
// (harnessmode.Write), at start and on every change.

// errHarnessOffUnderPolicy refuses off while a spaces policy is kept: off
// records nothing, so guarded spaces would be left with no enforcement and
// no command log.
var errHarnessOffUnderPolicy = errors.New("harness integration cannot be fully off while a spaces policy is applied; choose record_only, which keeps the command log")

// setHarnessMode changes harness.mode through SetConfig. Only the operator
// may (with a policy applied, Orch.app alone), confirmed, and on its own, so
// the change is one logged step. c.mu is held.
func (c *configService) setHarnessMode(ctx context.Context, values map[string]any, confirm bool) (*orchdv1.ConfigState, error) {
	if len(values) != 1 {
		return nil, grpcstatus.Errorf(codes.InvalidArgument, "change %s on its own", config.KeyHarnessMode)
	}
	if err := refuseNonOperator(ctx, orchdv1.Orchd_SetConfig_FullMethodName, "switch harness integration"); err != nil {
		return nil, err
	}
	if !confirm {
		return nil, grpcstatus.Error(codes.FailedPrecondition, config.ErrConfirmSensitive.Error()+": "+config.HarnessModeHelp)
	}
	raw, _ := values[config.KeyHarnessMode].(string)
	mode, ok := harnessmode.Parse(raw)
	if !ok {
		return nil, grpcstatus.Errorf(codes.InvalidArgument, "unknown harness mode %q", raw)
	}
	if mode == harnessmode.Off && c.policyKept != nil && c.policyKept() {
		return nil, grpcstatus.Error(codes.FailedPrecondition, errHarnessOffUnderPolicy.Error())
	}
	if err := config.ApplyStore(ctx, c.db, values, true, "operator"); err != nil {
		code := codes.Internal
		if errors.Is(err, config.ErrConfirmSensitive) {
			code = codes.FailedPrecondition
		}
		return nil, grpcstatus.Error(code, err.Error())
	}
	c.publishHarnessMode(mode)
	log.Printf("orchd: harness integration set to %s by the operator", mode)
	return c.state(ctx)
}

// harnessMode is the stored mode.
func (c *configService) harnessMode(ctx context.Context) (harnessmode.Mode, error) {
	raw, err := config.HarnessModeIn(ctx, c.db)
	if err != nil {
		return "", err
	}
	mode, ok := harnessmode.Parse(raw)
	if !ok {
		return "", fmt.Errorf("unknown harness mode %q", raw)
	}
	return mode, nil
}

// syncHarnessMode writes the mode file from the stored mode, as orchd
// starts. A store it cannot read removes the file, so readers ask orch.db.
func (c *configService) syncHarnessMode(ctx context.Context) {
	mode, err := c.harnessMode(ctx)
	if err != nil {
		log.Printf("orchd: harness integration: read %s: %v; readers ask orch.db", config.KeyHarnessMode, err)
		if err := harnessmode.Remove(c.dataDir); err != nil {
			log.Printf("orchd: harness integration: remove the mode file: %v", err)
		}
		return
	}
	if mode.Quiet() {
		log.Printf("orchd: harness integration is %s: sessions get nothing back from orch", mode)
	}
	c.publishHarnessMode(mode)
}

// publishHarnessMode writes mode to the mode file. Reason: a file left
// saying On after a change to quiet would be trusted (harnessmode.Current),
// so a failed write removes it and readers fall back to orch.db.
func (c *configService) publishHarnessMode(mode harnessmode.Mode) {
	if c.dataDir == "" {
		return
	}
	if err := harnessmode.Write(c.dataDir, mode); err != nil {
		log.Printf("orchd: harness integration: write the mode file: %v; removing it, so readers ask orch.db", err)
		if err := harnessmode.Remove(c.dataDir); err != nil {
			log.Printf("orchd: harness integration: remove the mode file: %v", err)
		}
	}
}

// refuseApplyWhileHarnessDisabled refuses applying a spaces policy unless
// harness integration is on. Reason: disabled, the guard decides nothing
// that takes effect (record_only only logs, off does not run), and the mode
// may have been chosen before any policy existed, when a process tree alone
// counted as the operator (D-71). Turned on first, a disabled mode under the
// policy is Orch.app's alone. A store it cannot read refuses too.
func (c *configService) refuseApplyWhileHarnessDisabled(ctx context.Context) error {
	mode, err := c.harnessMode(ctx)
	switch {
	case err != nil:
		return grpcstatus.Errorf(codes.FailedPrecondition, "read harness integration: %v", err)
	case mode != harnessmode.On:
		return grpcstatus.Errorf(codes.FailedPrecondition,
			"harness integration is %s, so a policy would not be enforced; turn it on first ('orch harness on' or Orch.app)", mode)
	}
	return nil
}

// errDispatchHarnessOff refuses a new task while harness integration is
// fully off.
const errDispatchHarnessOff = "harness integration is fully off; turn it on or switch to record_only to dispatch"

// refuseDispatchWhileHarnessOff refuses a new task while harness.mode is
// off. Reason: a task whose session orch neither pins nor records can be
// neither tracked nor verified. A store it cannot read refuses too, since
// it might say off.
func (s *server) refuseDispatchWhileHarnessOff(ctx context.Context) error {
	if s.config == nil {
		return nil
	}
	mode, err := s.config.harnessMode(ctx)
	switch {
	case err != nil:
		return grpcstatus.Errorf(codes.FailedPrecondition, "read harness integration: %v", err)
	case mode == harnessmode.Off:
		return grpcstatus.Error(codes.FailedPrecondition, errDispatchHarnessOff)
	}
	return nil
}
