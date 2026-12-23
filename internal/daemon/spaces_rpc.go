package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/willesq/orchestrator/internal/github"
	orchdv1 "github.com/willesq/orchestrator/internal/rpc/orchdv1"
	"github.com/willesq/orchestrator/internal/spaces"
)

// Reason: the policy names every space's orgs and roots, which a task in
// one job must not learn about another; ApplySpaces is also refused to
// interactive harness sessions (refuseNonOperator).
var _ = registerRPCs(operatorRPC(orchdv1.Orchd_SetSpacesDraft_FullMethodName, "change the spaces policy",
	spaceDecision{spaceNone, "saves a draft and its problems"}))

func (s *server) SetSpacesDraft(ctx context.Context, req *orchdv1.SetSpacesDraftRequest) (*orchdv1.SpacesDraft, error) {
	if s.spaces == nil {
		return nil, grpcstatus.Error(codes.Unavailable, "spaces are unavailable")
	}
	p, err := spaces.Parse([]byte(req.GetPolicyJson()))
	if err != nil {
		return nil, grpcstatus.Error(codes.InvalidArgument, err.Error())
	}
	// Reason: agents may propose a policy (D-25), but the operator must be
	// able to tell their drafts from their own when they review and apply.
	_, byOperator := operator(ctx)
	r, problems, err := s.spaces.SaveDraft(ctx, p, callerLabel(ctx), byOperator)
	if err != nil {
		return nil, grpcstatus.Error(codes.Internal, err.Error())
	}
	log.Printf("orchd: spaces draft revision %d saved by %s", r.Number, callerLabel(ctx))
	return &orchdv1.SpacesDraft{Revision: r.Number, Sha256: r.SHA256, Problems: problemsProto(problems)}, nil
}

var _ = registerRPCs(operatorRPC(orchdv1.Orchd_DiffSpaces_FullMethodName, "read the spaces policy",
	spaceDecision{spaceOperator, "the whole spaces policy"}))

func (s *server) DiffSpaces(ctx context.Context, _ *orchdv1.DiffSpacesRequest) (*orchdv1.SpacesDiff, error) {
	if err := refuseNonOperator(ctx, orchdv1.Orchd_DiffSpaces_FullMethodName, "read the spaces policy"); err != nil {
		return nil, err
	}
	if s.spaces == nil {
		return nil, grpcstatus.Error(codes.Unavailable, "spaces are unavailable")
	}
	d, err := s.spaces.Diff(ctx)
	if err != nil {
		return nil, grpcstatus.Error(codes.Internal, err.Error())
	}
	out := &orchdv1.SpacesDiff{Problems: problemsProto(d.Problems), UnconfirmedGithubOrgs: d.UnconfirmedOrgs}
	if d.Applied != nil {
		out.AppliedRevision, out.AppliedJson = d.Applied.Number, string(d.Applied.Doc)
	}
	if r := d.Draft; r != nil {
		out.DraftRevision, out.DraftJson = r.Number, string(r.Doc)
		out.DraftCreatedBy, out.DraftCreatedAt, out.DraftByOperator = r.CreatedBy, r.CreatedAt.Unix(), r.ByOperator
	}
	for _, c := range d.Changes {
		out.Changes = append(out.Changes, &orchdv1.SpacesChange{Space: c.Space, Kind: c.Kind, Fields: c.Fields, Details: c.Details})
	}
	return out, nil
}

var _ = registerRPCs(operatorRPC(orchdv1.Orchd_ApplySpaces_FullMethodName, "apply the spaces policy",
	spaceDecision{spaceOperator, "applies the policy"}))

func (s *server) ApplySpaces(ctx context.Context, req *orchdv1.ApplySpacesRequest) (*orchdv1.ApplySpacesResponse, error) {
	if err := refuseNonOperator(ctx, orchdv1.Orchd_ApplySpaces_FullMethodName, "apply the spaces policy"); err != nil {
		return nil, err
	}
	if s.spaces == nil {
		return nil, grpcstatus.Error(codes.Unavailable, "spaces are unavailable")
	}
	if req.GetReviewedRevision() <= 0 {
		return nil, grpcstatus.Error(codes.InvalidArgument, "name the spaces revision you reviewed")
	}
	// Reason: held across the apply, so harness.mode cannot be disabled
	// between the check and the policy taking effect (setHarnessMode
	// holds it too).
	if c := s.config; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if err := c.refuseApplyWhileHarnessDisabled(ctx); err != nil {
			return nil, err
		}
	}
	r, err := s.spaces.Apply(ctx, req.GetReviewedRevision(), callerLabel(ctx), req.GetAcceptAgentDraft(), req.GetConfirmGithubOrgs())
	var problems spaces.Problems
	switch {
	case errors.Is(err, spaces.ErrStale):
		return nil, grpcstatus.Error(codes.FailedPrecondition, err.Error()+"; review the newest draft and apply it")
	case errors.Is(err, spaces.ErrAgentDraft):
		return nil, grpcstatus.Error(codes.FailedPrecondition, err.Error()+"; review its values, then apply it with accept_agent_draft (orch spaces apply --accept-agent-draft)")
	case errors.Is(err, spaces.ErrOrgChanged):
		return nil, grpcstatus.Error(codes.FailedPrecondition, err.Error()+"; if you expected this, apply again confirming it (orch spaces apply --confirm-github-org <org>)")
	case errors.Is(err, spaces.ErrOrgLookup):
		return nil, grpcstatus.Error(codes.Unavailable, err.Error())
	case errors.Is(err, spaces.ErrNoRevision):
		return nil, grpcstatus.Error(codes.NotFound, err.Error())
	case errors.As(err, &problems), errors.Is(err, spaces.ErrTampered):
		return nil, grpcstatus.Error(codes.FailedPrecondition, err.Error())
	case err != nil:
		return nil, grpcstatus.Error(codes.Internal, err.Error())
	}
	log.Printf("orchd: spaces revision %d applied by %s", r.Number, callerLabel(ctx))
	s.writeGuardSnapshot()
	s.checkouts.nudge()
	return &orchdv1.ApplySpacesResponse{AppliedRevision: r.Number}, nil
}

// spacesStatus is the spaces part of Status; nil when spaces are unavailable.
func (s *server) spacesStatus(ctx context.Context) *orchdv1.SpacesStatus {
	relaxed, enfErr := s.relaxedSwitches(ctx)
	if s.spaces == nil {
		if len(relaxed) == 0 && enfErr == "" {
			return nil
		}
		return &orchdv1.SpacesStatus{Relaxed: relaxed, EnforcementError: enfErr}
	}
	st, err := s.spaces.Status(ctx)
	if err != nil {
		return &orchdv1.SpacesStatus{Error: "could not read the spaces policy: " + err.Error(), Relaxed: relaxed, EnforcementError: enfErr}
	}
	out := &orchdv1.SpacesStatus{
		Configured:       st.Configured,
		AppliedRevision:  st.AppliedRevision,
		DraftRevision:    st.DraftRevision,
		Drift:            st.Drift,
		Error:            st.Error,
		Relaxed:          relaxed,
		EnforcementError: enfErr,
		Sandbox:          s.sandboxProto(ctx),
	}
	out.State, out.StoreMove = s.spacesSwitch.state()
	if st.Configured {
		out.Quarantine = s.quarantineStatus(ctx)
		out.Counts = s.spacesCounts(ctx)
	}
	if probs := s.ghProfiles.problems(ctx); len(probs) > 0 {
		// Reason: Status is open to every caller and the problems name
		// spaces and orgs, so only the operator sees them.
		msg := fmt.Sprintf("%d problem(s) with the spaces' GitHub accounts; the operator sees them in 'orch status'", len(probs))
		if _, ok := operator(ctx); ok {
			msg = strings.Join(probs, "; ")
		}
		if out.Error != "" {
			msg = out.Error + "; " + msg
		}
		out.Error = msg
	}
	return out
}

func problemsProto(ps spaces.Problems) []*orchdv1.SpacesProblem {
	out := make([]*orchdv1.SpacesProblem, 0, len(ps))
	for _, p := range ps {
		out = append(out, &orchdv1.SpacesProblem{Rule: string(p.Rule), Space: p.Space, Message: p.Message})
	}
	return out
}

// callerLabel records who saved or applied a revision, for created_by,
// applied_by and the log.
func callerLabel(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "unidentified process"
	}
	a, ok := p.AuthInfo.(callerAuth)
	switch {
	case !ok || a.err != nil:
		return "unidentified process"
	case a.spawned:
		return fmt.Sprintf("process %d started by orchd", a.pid)
	case a.harness != "":
		return fmt.Sprintf("process %d in %s", a.pid, a.harness)
	}
	return fmt.Sprintf("operator (process %d)", a.pid)
}

// spacesEnv is the real filesystem plus gh for GitHub org identities, each
// looked up as the gh profile of the space binding the org.
func spacesEnv(ghp *ghProfiles) spaces.Env {
	env := spaces.DefaultEnv()
	env.LookupOrg = func(ctx context.Context, login string, prof spaces.GHProfile) (spaces.OrgIdentity, error) {
		penv, err := ghp.profileEnv(ctx, prof)
		if err != nil {
			// Names the space for the operator at apply; docsOwnerCheck
			// replaces it before a sync reason or log line shows it.
			return spaces.OrgIdentity{}, fmt.Errorf("space %q: %w", prof.Space, err)
		}
		a, err := github.LookupAccount(ctx, ghp.runner(penv), login)
		return spaces.OrgIdentity{Login: a.Login, NodeID: a.NodeID}, err
	}
	return env
}

// errOwnerQuarantined stops the docs sync of an owner whose new content
// would go to quarantine, or whose binding could not be checked. Reason: the
// docs list and orchd's log are open to tasks, so the reason is the same
// either way and carries no lookup detail.
var errOwnerQuarantined = errors.New("its space binding is not confirmed; the operator can see why in 'orch spaces diff'")

// docsOwnerCheck re-checks a docs owner's org binding at each sync. Reason:
// until content carries its space, quarantining an owner's new content means
// indexing none of it, so a suspended or unconfirmed binding stops the sync.
func docsOwnerCheck(sp *spaces.Engine) func(context.Context, string) error {
	if sp == nil {
		return nil
	}
	return func(ctx context.Context, owner string) error {
		if space, err := sp.CheckOrg(ctx, owner); err != nil || space == spaces.Quarantine {
			return errOwnerQuarantined
		}
		return nil
	}
}
