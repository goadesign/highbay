// This file lets the assigned Tester submit the current Build's launch setup
// and the project owner approve the exact saved version.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"time"

	"go.opentelemetry.io/otel/attribute"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/verify/suite"
)

// ProposeServiceStartup records the exact launch setup the assigned Tester
// prepared from the Build's committed source. A repeat returns the same
// pending version so that a network retry cannot replace the person's review.
func (c *ControlPlane) ProposeServiceStartup(
	ctx context.Context, p *genhighbay.ProposeServiceStartupPayload,
) (*genhighbay.ServiceStartupSubmission, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerTestWriter || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the assigned Tester may propose service startup"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.propose_service_startup")
	defer span.End()
	span.SetAttributes(attribute.String("highbay.target_id", string(p.TargetID)))

	workspace := c.currentWorkspaceDir()
	c.mu.Lock()
	defer c.mu.Unlock()
	build, record, ready, err := c.startupTargetForUpdate(ctx, workspace, string(p.TargetID))
	if err != nil {
		return nil, recordBuildError(span, err, "read startup target")
	}
	if build.workerWaitReason() != "" || len(ready.inputs.commands) == 0 {
		return nil, genhighbay.MakeConflict(errors.New("The current target has no service startup assignment."))
	}
	launch := launchSetupFromAPI(p.Setup)
	proposal, err := prepareServiceStartup(ctx, ready.inputs, launch)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errInvalidStartupSetup) {
			return nil, genhighbay.MakeUnprocessable(err)
		}
		return nil, recordBuildError(span, genhighbay.MakeUnavailable(err), "read cited startup files")
	}
	setup := proposal.Setup
	submission := &genhighbay.ServiceStartupSubmission{
		Version: genhighbay.ServiceStartupVersion(setup.ID), State: "awaiting_review",
	}
	var approved *startupProposal
	if ready.approved != nil {
		approved = &ready.approved.startupProposal
	}
	for _, candidate := range []struct {
		state string
		prior *startupProposal
	}{{"awaiting_review", ready.pending}, {"approved", approved}} {
		prior := candidate.prior
		if prior != nil && prior.TargetID == string(p.TargetID) &&
			maps.Equal(prior.Setup.SourceBlobs, setup.SourceBlobs) && reflect.DeepEqual(prior.Setup.Launch, setup.Launch) {
			submission.Version, submission.State = genhighbay.ServiceStartupVersion(prior.Setup.ID), candidate.state
			return submission, nil
		}
	}
	matches, err := ready.inputs.matches(ctx, &proposal)
	if err != nil {
		return nil, recordBuildError(span, genhighbay.MakeUnavailable(err), "compare candidate startup files")
	}
	if !matches {
		return nil, genhighbay.MakeConflict(errors.New(
			"The candidate changed files cited for startup. Ask the person to build again from the updated project files.",
		))
	}
	record.Pending = &proposal
	if err := c.cards.saveServiceStartup(record); err != nil {
		return nil, recordBuildError(span, genhighbay.MakeUnavailable(err), "save proposed service startup")
	}
	return submission, nil
}

// ApproveServiceStartup saves the reviewed version when its target, commands
// and cited files still match. The existing verification scheduler starts
// checks when the candidate and its tests are also ready.
func (c *ControlPlane) ApproveServiceStartup(
	ctx context.Context, p *genhighbay.ApproveServiceStartupPayload,
) (*genhighbay.ServiceStartupReview, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner may approve service startup"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.approve_service_startup")
	defer span.End()
	span.SetAttributes(attribute.String("highbay.target_id", string(p.TargetID)))

	workspace := c.currentWorkspaceDir()
	approved := false
	c.mu.Lock()
	defer func() {
		c.mu.Unlock()
		if approved {
			c.scheduleAutoVerification()
		}
	}()
	_, record, ready, err := c.startupTargetForUpdate(ctx, workspace, string(p.TargetID))
	if err != nil {
		return nil, recordBuildError(span, err, "read startup approval target")
	}
	if ready.approved != nil && ready.approved.TargetID == string(p.TargetID) &&
		ready.approved.Setup.ID == string(p.Version) {
		return startupReviewResult(&ready.approved.startupProposal), nil
	}
	if ready.pending == nil {
		return nil, genhighbay.MakeConflict(errStartupReviewChanged)
	}
	if err := record.approve(string(p.TargetID), string(p.Version), time.Now().UTC()); err != nil {
		return nil, genhighbay.MakeConflict(err)
	}
	if err := c.cards.saveServiceStartup(record); err != nil {
		return nil, recordBuildError(span, genhighbay.MakeUnavailable(err), "save service startup approval")
	}
	approved = true
	return startupReviewResult(&record.Approved.startupProposal), nil
}

// startupTargetForUpdate checks that targetID still names the open target
// while the caller holds the project card lock through publication.
func (c *ControlPlane) startupTargetForUpdate(
	ctx context.Context, workspace, targetID string,
) (buildFile, serviceStartupRecord, verificationReadiness, error) {
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		var changed *genhighbay.BuildTargetChanged
		if errors.As(err, &changed) {
			return build, serviceStartupRecord{}, verificationReadiness{}, genhighbay.MakeConflict(errStartupReviewChanged)
		}
		return build, serviceStartupRecord{}, verificationReadiness{}, genhighbay.MakeUnavailable(err)
	}
	record, err := c.cards.loadServiceStartup()
	if err != nil {
		return build, record, verificationReadiness{}, genhighbay.MakeUnavailable(err)
	}
	ready, err := c.verificationReadinessAt(ctx, workspace, build, build.AssembledCommit, record)
	if err != nil {
		return build, record, ready, genhighbay.MakeUnavailable(fmt.Errorf("read committed startup inputs: %w", err))
	}
	if ready.requiresRebuild {
		return build, record, ready, genhighbay.MakeConflict(errSuiteRebuildRequired)
	}
	return build, record, ready, nil
}

// launchSetupFromAPI translates the generated transport types to the suite's
// dependency graph. The suite model validates how the bindings fit together.
func launchSetupFromAPI(in *genhighbay.ServiceStartupSetup) suite.LaunchSetup {
	out := suite.LaunchSetup{
		Services:     make(map[string]suite.ServiceLaunch, len(in.Services)),
		Dependencies: make(map[string]suite.DependencyLaunch, len(in.Dependencies)),
	}
	for key, service := range in.Services {
		listeners := make([]suite.ListenerKind, len(service.Listeners))
		for i, listener := range service.Listeners {
			listeners[i] = suite.ListenerKind(listener)
		}
		ready := suite.LaunchReadiness{Listener: suite.ListenerKind(service.Readiness.Listener)}
		switch service.Readiness.Check.Kind() {
		case genhighbay.StartupReadinessCheckKindTCP:
			ready.Probe = suite.ProbeTCP
		case genhighbay.StartupReadinessCheckKindHTTP:
			path, _ := service.Readiness.Check.AsHTTP()
			ready.Probe, ready.Path = suite.ProbeHTTP, string(path)
		}
		args, env := startupBindingsFromAPI(service.Args, service.Env)
		out.Services[key] = suite.ServiceLaunch{
			Args: args, Env: env, Listeners: listeners, Readiness: ready, Sources: startupCitationsFromAPI(service.Sources),
		}
	}
	for key, dep := range in.Dependencies {
		args, env := startupBindingsFromAPI(dep.Args, dep.Env)
		out.Dependencies[key] = suite.DependencyLaunch{
			Image: dep.Image, Port: uint16(dep.Port), DataDir: dep.DataDir, Args: args, Env: env,
			Sources: startupCitationsFromAPI(dep.Sources),
		}
	}
	return out
}

// startupCitationsFromAPI carries each resource's sources into the pinned setup.
func startupCitationsFromAPI(in []*genhighbay.StartupCitation) []suite.StartupCitation {
	out := make([]suite.StartupCitation, len(in))
	for i, source := range in {
		out[i] = suite.StartupCitation{File: source.File, Section: source.Section}
	}
	return out
}

// startupBindingsFromAPI converts argument and environment values in the same shape.
func startupBindingsFromAPI(
	args []genhighbay.StartupValue, env map[string]genhighbay.StartupValue,
) ([]suite.LaunchValue, map[string]suite.LaunchValue) {
	outArgs := make([]suite.LaunchValue, len(args))
	for i, value := range args {
		outArgs[i] = startupValueFromAPI(value)
	}
	outEnv := make(map[string]suite.LaunchValue, len(env))
	for name, value := range env {
		outEnv[name] = startupValueFromAPI(value)
	}
	return outArgs, outEnv
}

// startupValueFromAPI converts each generated union into its suite binding.
func startupValueFromAPI(value genhighbay.StartupValue) suite.LaunchValue {
	out := make(suite.LaunchValue, len(value))
	for i, part := range value {
		switch part.Source.Kind() {
		case genhighbay.StartupValueSourceKindLiteral:
			raw, _ := part.Source.AsLiteral()
			text := string(raw)
			out[i].Literal = &text
		case genhighbay.StartupValueSourceKindServiceAddress:
			ref, _ := part.Source.AsServiceAddress()
			out[i].Endpoint = &suite.LaunchEndpoint{
				Service: ref.ServiceKey, Listener: suite.ListenerKind(ref.Listener), Format: suite.EndpointFormat(ref.Format),
			}
		case genhighbay.StartupValueSourceKindDependencyAddress:
			ref, _ := part.Source.AsDependencyAddress()
			out[i].Endpoint = &suite.LaunchEndpoint{Dependency: ref.DependencyKey, Format: suite.EndpointFormat(ref.Format)}
		case genhighbay.StartupValueSourceKindProjectFile:
			name, _ := part.Source.AsProjectFile()
			out[i].ProjectFile = string(name)
		case genhighbay.StartupValueSourceKindDevelopmentEnv:
			name, _ := part.Source.AsDevelopmentEnv()
			out[i].DevelopmentEnv = string(name)
		}
	}
	return out
}

// startupReviewResult presents a version's commands, sources and references
// so the owner can see the configuration they are being asked to approve.
func startupReviewResult(proposal *startupProposal) *genhighbay.ServiceStartupReview {
	sources := make(map[string][]string, len(proposal.DevelopmentSources))
	maps.Copy(sources, proposal.DevelopmentSources)
	return &genhighbay.ServiceStartupReview{
		TargetID: genhighbay.BuildTargetID(proposal.TargetID), Version: genhighbay.ServiceStartupVersion(proposal.Setup.ID),
		SourceCommit: proposal.Setup.SourceCommit, SourceRevisions: proposal.Setup.SourceBlobs,
		DevelopmentSources: sources,
		Commands:           proposal.Setup.Commands, Setup: launchSetupResult(proposal.Setup.Launch),
	}
}

// startupStatusResult gives Build the same startup state used by assignment
// delivery and run admission. A review shows the previous setup when it exists.
func startupStatusResult(ready verificationReadiness, previous *startupApproval) *genhighbay.ServiceStartupStatus {
	if len(ready.inputs.commands) == 0 {
		return nil
	}
	var progress genhighbay.ServiceStartupProgress
	switch {
	case ready.pending != nil && previous != nil:
		progress = genhighbay.NewServiceStartupProgressUpdateReview(&genhighbay.ServiceStartupUpdateReview{
			Proposal:           startupReviewResult(ready.pending),
			Previous:           startupReviewResult(&previous.startupProposal),
			PreviousApprovedAt: previous.ApprovedAt.Format(time.RFC3339Nano),
		})
	case ready.pending != nil:
		progress = genhighbay.NewServiceStartupProgressFirstReview(&genhighbay.ServiceStartupFirstReview{
			Proposal: startupReviewResult(ready.pending),
		})
	case ready.approved != nil:
		progress = genhighbay.NewServiceStartupProgressApproved(&genhighbay.ServiceStartupApproved{
			Review:     startupReviewResult(&ready.approved.startupProposal),
			ApprovedAt: ready.approved.ApprovedAt.Format(time.RFC3339Nano),
		})
	default:
		progress = genhighbay.NewServiceStartupProgressPreparing(&genhighbay.ServiceStartupPreparing{})
	}
	return &genhighbay.ServiceStartupStatus{Progress: progress}
}

// launchSetupResult projects the stored bindings through the public schema.
func launchSetupResult(in suite.LaunchSetup) *genhighbay.ServiceStartupSetup {
	out := &genhighbay.ServiceStartupSetup{
		Services:     make(map[string]*genhighbay.ServiceLaunch, len(in.Services)),
		Dependencies: make(map[string]*genhighbay.LocalDependencyLaunch, len(in.Dependencies)),
	}
	for key, service := range in.Services {
		listeners := make([]genhighbay.StartupListener, len(service.Listeners))
		for i, listener := range service.Listeners {
			listeners[i] = genhighbay.StartupListener(listener)
		}
		var check genhighbay.StartupReadinessCheck
		switch service.Readiness.Probe {
		case suite.ProbeTCP:
			check = genhighbay.NewStartupReadinessCheckTCP(&genhighbay.StartupTCPReadiness{})
		case suite.ProbeHTTP:
			check = genhighbay.NewStartupReadinessCheckHTTP(genhighbay.StartupReadinessCheckBranchHTTP(service.Readiness.Path))
		}
		args, env := startupBindingsResult(service.Args, service.Env)
		out.Services[key] = &genhighbay.ServiceLaunch{
			Args: args, Env: env, Listeners: listeners,
			Readiness: &genhighbay.StartupReadiness{Listener: genhighbay.StartupListener(service.Readiness.Listener), Check: check},
			Sources:   startupCitationResults(service.Sources),
		}
	}
	for key, dep := range in.Dependencies {
		args, env := startupBindingsResult(dep.Args, dep.Env)
		out.Dependencies[key] = &genhighbay.LocalDependencyLaunch{
			Image: dep.Image, Port: int(dep.Port), DataDir: dep.DataDir, Args: args, Env: env,
			Sources: startupCitationResults(dep.Sources),
		}
	}
	return out
}

// startupCitationResults projects the exact source references for one entry.
func startupCitationResults(in []suite.StartupCitation) []*genhighbay.StartupCitation {
	out := make([]*genhighbay.StartupCitation, len(in))
	for i, source := range in {
		out[i] = &genhighbay.StartupCitation{File: source.File, Section: source.Section}
	}
	return out
}

// startupBindingsResult projects command arguments and environment bindings.
func startupBindingsResult(
	args []suite.LaunchValue, env map[string]suite.LaunchValue,
) ([]genhighbay.StartupValue, map[string]genhighbay.StartupValue) {
	outArgs := make([]genhighbay.StartupValue, len(args))
	for i, value := range args {
		outArgs[i] = startupValueResult(value)
	}
	outEnv := make(map[string]genhighbay.StartupValue, len(env))
	for name, value := range env {
		outEnv[name] = startupValueResult(value)
	}
	return outArgs, outEnv
}

// startupValueResult projects one ordered sequence of stored references.
func startupValueResult(value suite.LaunchValue) genhighbay.StartupValue {
	out := make(genhighbay.StartupValue, len(value))
	for i, part := range value {
		var source genhighbay.StartupValueSource
		switch {
		case part.Literal != nil:
			source = genhighbay.NewStartupValueSourceLiteral(genhighbay.StartupValueSourceBranchLiteral(*part.Literal))
		case part.Endpoint != nil && part.Endpoint.Service != "":
			ref := part.Endpoint
			source = genhighbay.NewStartupValueSourceServiceAddress(&genhighbay.StartupServiceAddress{
				ServiceKey: ref.Service, Listener: genhighbay.StartupListener(ref.Listener),
				Format: genhighbay.StartupAddressFormat(ref.Format),
			})
		case part.Endpoint != nil:
			ref := part.Endpoint
			source = genhighbay.NewStartupValueSourceDependencyAddress(&genhighbay.StartupDependencyAddress{
				DependencyKey: ref.Dependency, Format: genhighbay.StartupAddressFormat(ref.Format),
			})
		case part.ProjectFile != "":
			source = genhighbay.NewStartupValueSourceProjectFile(genhighbay.StartupValueSourceBranchProjectFile(part.ProjectFile))
		case part.DevelopmentEnv != "":
			source = genhighbay.NewStartupValueSourceDevelopmentEnv(genhighbay.StartupValueSourceBranchDevelopmentEnv(part.DevelopmentEnv))
		}
		out[i] = &genhighbay.StartupValuePart{Source: source}
	}
	return out
}
