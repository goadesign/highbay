package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genpromptsclient "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/client"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// A control plane runs at most one live CP3 target: a candidate commit built
// the way CP4 builds it and started by the accepted tests or stored evaluator in its
// --live mode (see verifyrun.LaunchLive). draft_override sends prompt text to
// it through the one operation Highbay expects a target to serve
// (design/targetprompt), authenticated with a key minted for that target.
//
// Two fields track it. owned is the target whose processes this control
// plane must stop; it is cleared only once they are confirmed stopped, so a
// target that could not be stopped is never forgotten and no second target
// starts beside it. bound is the target draft_override sends to; it is
// cleared first whenever a target is stopped or ends. Live targets live in
// <CardsDir>/live, which the card store's exclusive lock reserves for this
// control plane. They run no longer than it: Close cancels the server
// context, which ends a start in progress and refuses every later start, and
// then stops the owned target.

type (
	// LiveConfig is what a control plane needs to run live CP3 targets. The
	// build and launch plan comes from Options.Verification, and targets
	// live in <CardsDir>/live.
	LiveConfig struct {
		// Command is the argument list that runs this highbay executable;
		// targets start `<Command> verify-run live <dir> <build-cache-dir>`.
		Command []string
		// Env is the environment live targets start from: the server's own
		// environment. A launch removes from it every provider family and
		// HIGHBAY_LIVE_MODEL_* variable, then adds the model choice in force
		// and its provider's handed-over settings, so the hand-over is the
		// one source of provider settings.
		Env []string
		// StartTimeout bounds how long building and starting a target may
		// take.
		StartTimeout time.Duration
	}

	// livePlanKey binds the accepted revision and base used by the trial's
	// candidate contract checks to the exact target that supplied them.
	livePlanKey struct {
		revision   string
		baseCommit string
		targetID   string
		// assembled is true when the launch names this ready target's candidate.
		assembled bool
	}

	// liveTarget is a started live target and the client(s) bound to it.
	liveTarget struct {
		// commit is the candidate commit it was built from.
		commit string
		// targetID is the accepted build target used for this live start, when present.
		targetID *genhighbay.BuildTargetID
		// model is the connection snapshotted for this launch, without credentials.
		model genhighbay.ModelEndpoint
		// launchedAt is when its start began.
		launchedAt time.Time
		// readyAt is when it became ready and was bound; zero while it
		// starts. It is written once, before the target is shown as
		// running.
		readyAt time.Time
		// proc owns its processes and directory.
		proc *verifyrun.LiveProcess
		// client calls the entry prompt operation; services maps each
		// multi-service design key to its loopback client and prompt registry.
		client   *genprompts.Client
		services map[string]liveServiceClient
		key      string
		// draftMu serializes the prompt updates sent to this target, so the
		// version recorded last for a prompt is the one the target applied
		// last.
		draftMu sync.Mutex
		// drafts holds, for each (service_key, prompt_id) whose draft the
		// target accepted, the version in force and when it was accepted: one
		// entry per target prompt, never the text. bindMu guards it.
		drafts map[liveDraftKey]liveDraft
	}

	// liveServiceClient holds one ready multi-service target's loopback URL,
	// declared prompt IDs, and generated prompt override client.
	liveServiceClient struct {
		// url is the service's validated IPv4 loopback origin.
		url string
		// promptIDs lists the editable prompt IDs declared by this service.
		promptIDs []string
		// client sends authenticated prompt overrides to this service.
		client *genprompts.Client
	}

	// liveDraftKey uniquely identifies one accepted live prompt draft.
	// serviceKey is empty on legacy single-binary targets.
	liveDraftKey struct {
		// serviceKey identifies the owning service on multi-service targets, or "".
		serviceKey string
		// promptID identifies the prompt template within serviceKey.
		promptID string
	}

	// liveDraft is the accepted draft in force for one prompt of a live
	// target.
	liveDraft struct {
		// version is the version the target returned for the text.
		version string
		// acceptedAt is when the target accepted it.
		acceptedAt time.Time
	}

	// livePhase is the state get_live_target reports for the shown target.
	livePhase int

	// liveTargetVersion is what the change list's version covers of the live
	// target, so the views page's waiting read answers when a target starts,
	// becomes ready, accepts a draft, ends or is stopped.
	liveTargetVersion struct {
		// State is the read's case.
		State string `json:"state"`
		// Commit is the shown target's candidate commit; empty for none.
		Commit string `json:"commit"`
		// Since is when its start began while it starts and when it became
		// ready while it runs, so a new target of the same commit differs.
		Since string `json:"since"`
		// EndedAt is when a target ended or a start failed, empty otherwise.
		EndedAt string `json:"ended_at,omitempty"`
		// Services pairs each ready service_key with its loopback URL in sorted order.
		Services [][2]string `json:"services,omitempty"`
		// Prompts records (service_key, prompt_id, version) in the read's order.
		Prompts [][3]string `json:"prompts"`
	}

	// liveState is the control plane's live-target state, embedded in
	// ControlPlane.
	liveState struct {
		// liveConfigured records whether live launch settings were supplied.
		// A verification plan is also required before a target can start.
		liveConfigured bool
		// liveCommand is the argument list that runs this highbay executable;
		// targets start `<liveCommand> verify-run live <dir> <build-cache-dir>`.
		liveCommand []string
		// liveTimeout bounds how long building and starting a target may
		// take.
		liveTimeout time.Duration
		// liveRoot is <CardsDir>/live.
		liveRoot string
		// liveBaseEnv is LiveConfig.Env, the environment every launch builds
		// from; it never changes.
		liveBaseEnv []string
		// serverCtx lives as long as the control plane. Close cancels it with
		// cancelServer; a canceled serverCtx is the fact that no target may
		// start any more, and it also ends a start in progress.
		serverCtx    context.Context
		cancelServer context.CancelFunc
		// liveMu serializes start, stop, the handling of an ended target and
		// Close, so a target is confirmed stopped before another starts.
		// It guards owned.
		liveMu sync.Mutex
		// owned is the target whose processes are not yet confirmed stopped.
		owned *liveTarget
		// bindMu guards bound, shown, shownPhase and each target's drafts,
		// so neither draft_override nor get_live_target ever waits for a
		// start or stop to finish.
		bindMu sync.RWMutex
		// bound is the target draft_override sends to, or nil.
		bound *liveTarget
		// shown is the target get_live_target reports and shownPhase its
		// state. Every transition writes them while holding liveMu, so they
		// follow owned and bound; a read takes bindMu alone. shown is nil
		// exactly when shownPhase is livePhaseNone. A retained ended or failed
		// observation is separate from shown and contains no launch resources.
		shown      *liveTarget
		shownPhase livePhase
		// ended retains public observation values only after confirmed cleanup.
		// bindMu guards it; it never retains a process, key or provider setting.
		ended *genhighbay.LiveTargetEnded
		// failed retains the last accepted start that produced no running
		// target, until the next accepted start. bindMu guards it; at most one
		// of failed and ended is set, and only while shown is nil.
		failed *genhighbay.LiveTargetStartFailure
	}
)

const (
	// livePhaseNone means no live target runs.
	livePhaseNone livePhase = iota
	// livePhaseStarting means the shown target is being built and started.
	livePhaseStarting
	// livePhaseRunning means the shown target is ready and bound.
	livePhaseRunning
	// livePhaseNotStopped means the shown target's processes could not be
	// confirmed stopped.
	livePhaseNotStopped
)

const (
	// startTimeoutDefault bounds a start when LiveConfig sets no
	// StartTimeout.
	startTimeoutDefault = 30 * time.Minute
	// liveDirName is the live root's name inside CardsDir.
	liveDirName = "live"
	// msgStopFailed is the public explanation of a target whose processes
	// could not be confirmed stopped.
	msgStopFailed = "Highbay couldn't confirm that the previous app stopped, so a new one can't start yet. Restart Highbay to clear it."
	// msgNoLiveTarget is draft_override's explanation when no live target
	// runs: Highbay changes prompts only in a live target it started, so the
	// enabling step is start_live_target.
	msgNoLiveTarget = "No live target is running, so nothing changed. Call start_live_target with the confirmed change ID and candidate commit. Then draft_override can send prompt text to that target."
	// msgLiveModelRequired names the user's step before starting a target that
	// needs a model. The user and the Builder both read it.
	msgLiveModelRequired = "This app needs a model, and none is chosen. The user chooses one on Try it live, or runs Highbay from a shell with their model provider's API key. Then start the app again."
	// msgLiveClosing refuses a start once the server has begun to close.
	msgLiveClosing = "Highbay is shutting down, so it did not start the app."
	// msgLiveEnded records only confirmed facts; process output cannot establish a cause.
	msgLiveEnded = "The live connection ended unexpectedly; the exact cause is unavailable. The builder can check the program's startup and start a live target again from a corrected commit."
)

// StartLiveTarget starts a candidate commit for the Builder that calls its
// tool. An accepted replacement discards the running target's drafts: the
// Builder commits the text it keeps.
func (c *ControlPlane) StartLiveTarget(ctx context.Context, p *genhighbay.StartLiveTargetPayload) (*genhighbay.LiveTargetRecord, error) {
	return c.startLive(ctx, p.ChangeID, p.CandidateCommit, discardAnyDraft)
}

// startLive checks the owner's confirmed change and accepted tests, then
// starts its candidate commit as this server's live target. The user starts it
// from the views page and the Builder with its tool, so each refusal names who
// acts. Refusals preserve the running target; an accepted replacement stops it
// first, once discard allows losing its drafts. The build belongs to the
// server: it continues if the caller disconnects and ends when the server
// closes or StartTimeout passes. get_live_target keeps reporting an accepted
// start that failed. Starts are serialized, and none starts once Close has
// begun.
func (c *ControlPlane) startLive(
	ctx context.Context, changeID, candidateCommit string, discard draftDiscard,
) (*genhighbay.LiveTargetRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if _, none := c.verifier.(noVerification); !c.liveConfigured || none {
		return nil, genhighbay.MakeLiveTargetUnavailable(errors.New("this server has no verification configuration, so it cannot build or run a live target"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "controlplane.start_live_target",
		trace.WithAttributes(attribute.String("candidate_commit", candidateCommit)))
	defer span.End()
	verCfg, gateKey, err := c.livePlan(ctx, principal, changeID, candidateCommit, true)
	if err != nil {
		return nil, err
	}

	modelUse, err := liveModelUseForPlan(ctx, verCfg.Plan)
	if err != nil {
		return nil, err
	}
	if modelUse == liveModelRequired && !c.hasLiveModel() {
		return nil, genhighbay.MakeLiveModelRequired(errors.New(msgLiveModelRequired))
	}

	c.liveMu.Lock()
	defer c.liveMu.Unlock()
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeLiveTargetUnavailable(errors.New(msgLiveClosing))
	}
	// A queued start uses the current confirmed revision, accepted tests and
	// model settings. Every refusal precedes the previous target's cleanup.
	// Re-check fast state under liveMu without repeating heavy compilation when
	// the Studio revision and base commit have not changed.
	verCfg, nextGateKey, err := c.livePlan(ctx, principal, changeID, candidateCommit, false)
	if err != nil {
		return nil, err
	}
	if nextGateKey != gateKey {
		verCfg, nextGateKey, err = c.livePlan(ctx, principal, changeID, candidateCommit, true)
		if err != nil {
			return nil, err
		}
	}
	c.mu.RLock()
	err = c.checkStartupApproval(verCfg.Plan.Startup)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	modelUse, err = liveModelUseForPlan(ctx, verCfg.Plan)
	if err != nil {
		return nil, err
	}
	env, settings, model, err := c.liveLaunch(modelUse)
	if err != nil {
		return nil, err
	}
	key, err := newLiveKey()
	if err != nil {
		return nil, err
	}
	if err := c.unbindLocked(discard); err != nil {
		return nil, err
	}
	if err := c.stopOwnedLocked(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "stop previous live target failed")
		return nil, genhighbay.MakeLiveTargetFailed(errors.New(msgStopFailed))
	}
	c.show(nil, livePhaseNone)
	plan := verCfg.Plan
	timeout := c.liveTimeout
	if timeout <= 0 {
		timeout = startTimeoutDefault
	}
	cmd := c.liveCommand
	if len(cmd) == 0 {
		cmd = verCfg.Command
	}
	launchedAt := time.Now()
	proc, err := verifyrun.LaunchLive(c.liveRoot, plan, key, cmd, env, settings, c.buildCacheDir)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "live target did not launch")
		return nil, c.failedStart(candidateCommit, verifyrun.LiveStepStart, "Highbay could not prepare the folder or start the process that runs the app. Try again.")
	}
	// The control plane owns the target from launch, so a target whose
	// cleanup fails is never forgotten.
	lt := &liveTarget{
		commit: candidateCommit, model: model, launchedAt: launchedAt, proc: proc, key: key,
		drafts: map[liveDraftKey]liveDraft{},
	}
	if nextGateKey.assembled {
		lt.targetID = new(genhighbay.BuildTargetID(nextGateKey.targetID))
	}
	c.owned = lt
	c.show(lt, livePhaseStarting)
	startCtx, cancel := context.WithTimeout(c.serverCtx, timeout)
	defer cancel()
	if err := proc.AwaitReady(startCtx); err != nil {
		summary, step := err.Error(), verifyrun.LiveStepStart
		switch {
		case c.serverCtx.Err() != nil:
			summary = msgLiveClosing
		case errors.Is(err, context.DeadlineExceeded):
			summary = fmt.Sprintf("The app did not become ready within the configured start timeout (%s). "+
				"Check the evaluator suite's startup, or raise the verification configuration's timeout.", timeout)
			if plan.Tests == verify.TestsWritten {
				summary = fmt.Sprintf("The app did not become ready within the configured start timeout (%s). The Builder checks how its services start at this commit. If they start correctly, the Tester corrects its test package and reports again.", timeout)
			}
		}
		if start := (*verifyrun.LiveStartError)(nil); errors.As(err, &start) {
			step = start.Step
			span.AddEvent("live target start failed", trace.WithAttributes(attribute.String("executor_log_tail", start.Detail)))
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "live target did not start")
		if stopErr := c.stopOwnedLocked(); stopErr != nil {
			span.RecordError(stopErr)
			return nil, genhighbay.MakeLiveTargetFailed(errors.New(summary + " " + msgStopFailed))
		}
		if c.serverCtx.Err() != nil {
			return nil, genhighbay.MakeLiveTargetFailed(errors.New(summary))
		}
		return nil, c.failedStart(candidateCommit, step, summary)
	}
	client, err := newPromptsClient(proc.URL)
	if err != nil {
		return nil, errors.Join(err, c.stopOwnedLocked())
	}
	services := make(map[string]liveServiceClient, len(proc.Services))
	for _, svcKey := range slices.Sorted(maps.Keys(proc.Services)) {
		svc := proc.Services[svcKey]
		svcClient, cErr := newPromptsClient(svc.URL)
		if cErr != nil {
			return nil, errors.Join(cErr, c.stopOwnedLocked())
		}
		ids := make([]string, len(svc.PromptIDs))
		copy(ids, svc.PromptIDs)
		services[svcKey] = liveServiceClient{url: svc.URL, promptIDs: ids, client: svcClient}
	}
	lt.client = client
	lt.services = services
	c.bindMu.Lock()
	lt.readyAt = time.Now()
	c.bound = lt
	c.shown, c.shownPhase = lt, livePhaseRunning
	c.bindMu.Unlock()
	go c.watchLive(lt)
	span.AddEvent("live target ready")
	return &genhighbay.LiveTargetRecord{
		CandidateCommit: candidateCommit,
		URL:             proc.URL,
		Message: fmt.Sprintf("Live target for commit %s is running at %s, a loopback address on the Highbay server's host; draft_override now sends prompt text to it.",
			candidateCommit, proc.URL),
	}, nil
}

// livePlan authorizes the confirmed change, enforces Studio candidate contract
// invariants when runContractGate is true and a Studio build is in force, and
// selects its current revision and tests together. Both live targets and
// verification use testsChoice and verificationPlanForTests, so builder edits
// never replace accepted test code. The returned gateKey identifies the exact
// (revision, studioBase) pair checked so StartLiveTarget avoids double
// compilation under liveMu when neither changed.
func (c *ControlPlane) livePlan(
	ctx context.Context,
	principal Principal,
	changeID, candidateCommit string,
	runContractGate bool,
) (VerificationConfig, livePlanKey, error) {
	c.mu.RLock()
	if c.serverCtx.Err() != nil {
		c.mu.RUnlock()
		return VerificationConfig{}, livePlanKey{}, genhighbay.MakeLiveTargetUnavailable(errors.New(msgLiveClosing))
	}
	record, err := c.confirmedCard(principal, changeID)
	if err != nil {
		c.mu.RUnlock()
		return VerificationConfig{}, livePlanKey{}, err
	}
	revision := record.card.RequestRevision
	selection, err := c.testsChoice(principal, changeID, revision)
	var studioBuild buildFile
	hasStudioBuild := selection.build.Number > 0
	if hasStudioBuild {
		studioBuild = selection.build
	} else if err == nil {
		open, found, loadErr := c.cards.loadOpenBuild()
		if loadErr != nil {
			c.mu.RUnlock()
			return VerificationConfig{}, livePlanKey{}, loadErr
		}
		if found && open.ChangeID == changeID && open.RequestRevision == revision {
			active, actErr := c.activeBuildFound(open, found)
			if actErr != nil {
				c.mu.RUnlock()
				return VerificationConfig{}, livePlanKey{}, actErr
			}
			if active {
				studioBuild = open
				hasStudioBuild = true
			}
		}
	}
	c.mu.RUnlock()
	ready, readinessErr := c.runReadiness(ctx, c.currentWorkspaceDir(), studioBuild, candidateCommit)
	if readinessErr != nil {
		if errors.Is(readinessErr, errStartupReviewNeeded) {
			return VerificationConfig{}, livePlanKey{}, genhighbay.MakeConflict(readinessErr)
		}
		var layout *layoutRefusal
		if errors.As(readinessErr, &layout) {
			return VerificationConfig{}, livePlanKey{}, refuseNoTestLayout(layout)
		}
		span := trace.SpanFromContext(ctx)
		span.RecordError(readinessErr)
		span.SetStatus(codes.Error, "read service startup")
		return VerificationConfig{}, livePlanKey{},
			genhighbay.MakeLiveTargetUnavailable(errors.New("Highbay could not read the service startup."))
	}
	gateKey := livePlanKey{revision: revision}
	if hasStudioBuild {
		gateKey.baseCommit = studioBuild.CurrentBaseCommit()
		if target := studioBuild.newestAcceptedTarget(); target != nil {
			gateKey.targetID = target.ID
			gateKey.assembled = studioBuild.TargetSetup.State == "ready" && studioBuild.AssembledCommit == candidateCommit
		}
	}
	cfg, planErr := c.verificationPlanForTests(
		ctx, candidateCommit, revision, selection.commit, selection.build.testsBaseCommit(), err,
	)
	if planErr != nil {
		return VerificationConfig{}, livePlanKey{}, planErr
	}
	ready.bind(&cfg.Plan)
	if hasStudioBuild && runContractGate {
		c.workspaceMu.RLock()
		gateErr := c.checkStudioCandidateContracts(ctx, c.activeWorkspaceDir, studioBuild, candidateCommit)
		c.workspaceMu.RUnlock()
		if gateErr != nil {
			// start_live_target declares conflict rather than design_changed_outside;
			// map an outside-design gate refusal onto conflict so HTTP/MCP return 409.
			var svcErr *goa.ServiceError
			if errors.As(gateErr, &svcErr) && svcErr.Name == "design_changed_outside" {
				return VerificationConfig{}, livePlanKey{}, genhighbay.MakeConflict(errors.New(svcErr.Message))
			}
			return VerificationConfig{}, livePlanKey{}, gateErr
		}
	}
	return cfg, gateKey, nil
}

// StopLiveTarget stops the observed candidate. A request for an earlier
// candidate never stops a replacement that won the live-target lock first.
func (c *ControlPlane) StopLiveTarget(
	ctx context.Context, p *genhighbay.StopLiveTargetPayload,
) (*genhighbay.StopLiveTargetResult, error) {
	return c.stopLive(ctx, p.CandidateCommit, discardAnyDraft)
}

// stopLive stops the running target when it is candidateCommit and discard
// allows losing its drafts, and clears that commit's ended notice when nothing
// runs.
func (c *ControlPlane) stopLive(
	ctx context.Context, candidateCommit string, discard draftDiscard,
) (*genhighbay.StopLiveTargetResult, error) {
	if _, ok := PrincipalFromContext(ctx); !ok {
		return nil, errors.New("authenticated principal is required")
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "controlplane.stop_live_target")
	defer span.End()
	c.liveMu.Lock()
	defer c.liveMu.Unlock()
	if c.owned == nil {
		c.bindMu.Lock()
		defer c.bindMu.Unlock()
		if c.ended != nil && c.ended.CandidateCommit == candidateCommit {
			c.ended = nil
			return &genhighbay.StopLiveTargetResult{
				Stopped: false, Message: "No live target was running; the ended notice was cleared.",
			}, nil
		}
		return &genhighbay.StopLiveTargetResult{Stopped: false, Message: "No live target was running."}, nil
	}
	if c.owned.commit != candidateCommit {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"Candidate %s is running. Refresh the trial before stopping it.", c.owned.commit,
		))
	}
	if err := c.unbindLocked(discard); err != nil {
		return nil, err
	}
	if err := c.stopOwnedLocked(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "stop live target failed")
		return nil, genhighbay.MakeLiveTargetStopFailed(errors.New(msgStopFailed))
	}
	c.show(nil, livePhaseNone)
	return &genhighbay.StopLiveTargetResult{Stopped: true, Message: "The live target is stopped; its prompt drafts are discarded and draft_override is no longer bound to it."}, nil
}

// GetLiveTarget reports this server's live target in exactly one state. It
// reads only what the transitions published under bindMu, so it never waits
// for a start or a stop, and it returns no prompt text.
func (c *ControlPlane) GetLiveTarget(ctx context.Context) (*genhighbay.LiveTargetStatus, error) {
	if _, ok := PrincipalFromContext(ctx); !ok {
		return nil, errors.New("authenticated principal is required")
	}
	return &genhighbay.LiveTargetStatus{LiveTarget: c.liveTargetState()}, nil
}

// draftLive sends a prompt template to the live target (routing to the
// resolved multi-service client when a Services registry is present) and maps
// its outcome to draft_override's errors. Only a rejection by the target
// guarantees that its text is unchanged; any other failure is reported as not
// confirmed, or as ended when the target stopped meanwhile. Target messages
// are untrusted, so they go only to the span. Updates to one target are sent
// one at a time, so an accepted version is recorded in the order the target
// applied it; an update whose outcome is not confirmed leaves the last
// accepted entry. An update is accepted only once it is recorded: one whose
// target was unbound first is refused as ended, whatever that target answered.
func (c *ControlPlane) draftLive(ctx context.Context, lt *liveTarget, serviceKey, promptID, template string) (*genhighbay.DraftOverrideResult, error) {
	targetClient, resolvedService, err := resolveLivePromptClient(lt, serviceKey, promptID)
	if err != nil {
		return nil, err
	}
	attrs := []attribute.KeyValue{
		attribute.String("prompt_id", promptID),
		attribute.String("candidate_commit", lt.commit),
	}
	if resolvedService != "" {
		attrs = append(attrs, attribute.String("service_key", resolvedService))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "controlplane.draft_live", trace.WithAttributes(attrs...))
	defer span.End()
	lt.draftMu.Lock()
	defer lt.draftMu.Unlock()
	if !c.isBound(lt) {
		return nil, genhighbay.MakeLiveTargetEnded(errors.New(msgDraftNotSent))
	}
	res, err := targetClient.OverridePrompt(ctx, &genprompts.OverridePromptPayload{Key: &lt.key, PromptID: promptID, Template: template})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "live target prompt update failed")
		return nil, liveDraftError(err, lt)
	}
	if res.PromptID != promptID {
		err := fmt.Errorf("live target answered for prompt %q instead of %q", res.PromptID, promptID)
		span.RecordError(err)
		span.SetStatus(codes.Error, "live target answered for another prompt")
		return nil, genhighbay.MakeUpdateNotConfirmed(errors.New("the live target answered for a different prompt, so the update is not confirmed; keep the draft and send it again"))
	}
	if !c.recordDraft(lt, resolvedService, promptID, res.Version) {
		return nil, genhighbay.MakeLiveTargetEnded(errors.New(msgDraftLost))
	}
	span.AddEvent("prompt text accepted", trace.WithAttributes(attribute.String("version", res.Version)))
	msg := fmt.Sprintf("Updated prompt %q on the live target for commit %s (version %s). It is not verified: commit the text and run verify_change.",
		promptID, lt.commit, res.Version)
	if resolvedService != "" {
		msg = fmt.Sprintf("Updated prompt %q on service %q of the live target for commit %s (version %s). It is not verified: commit the text and run verify_change.",
			promptID, resolvedService, lt.commit, res.Version)
	}
	return &genhighbay.DraftOverrideResult{
		PromptVersion: res.Version,
		Message:       msg,
	}, nil
}

// closeLive is Close's part for live targets. Canceling the server context
// first ends a start in progress and makes every queued or later start
// refuse; the owned target is then stopped. An error means the target's
// processes could not be confirmed stopped.
func (c *ControlPlane) closeLive() error {
	c.cancelServer()
	c.liveMu.Lock()
	defer c.liveMu.Unlock()
	return c.stopOwnedLocked()
}

// watchLive publishes an unexpected ending only after confirmed process
// cleanup. The retained projection contains no launch resources or secrets.
func (c *ControlPlane) watchLive(lt *liveTarget) {
	<-lt.proc.Done()
	endedAt := time.Now()
	c.liveMu.Lock()
	defer c.liveMu.Unlock()
	if c.owned != lt {
		return
	}
	_, span := c.tracer("highbay/controlplane").Start(context.Background(), "controlplane.live_target_ended",
		trace.WithAttributes(attribute.String("candidate_commit", lt.commit),
			attribute.String("started_at", liveTime(lt.readyAt)), attribute.String("ended_at", liveTime(endedAt))))
	defer span.End()
	if err := c.stopTargetLocked(lt); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "stop ended live target failed")
		return
	}
	c.owned = nil
	c.bindMu.Lock()
	c.shown, c.shownPhase = nil, livePhaseNone
	c.ended = &genhighbay.LiveTargetEnded{
		CandidateCommit: lt.commit,
		StartedAt:       liveTime(lt.readyAt),
		EndedAt:         liveTime(endedAt),
		Message:         msgLiveEnded,
	}
	c.bindMu.Unlock()
	span.AddEvent("live target cleanup confirmed", trace.WithAttributes(attribute.String("reason", "unknown")))
}

// stopOwnedLocked unbinds the owned target and stops it, clearing it only
// once its processes are confirmed stopped. It shows no live target after a
// confirmed stop, and the target as not confirmed stopped otherwise.
// c.liveMu must be held.
func (c *ControlPlane) stopOwnedLocked() error {
	lt := c.owned
	if lt == nil {
		return nil
	}
	if err := c.stopTargetLocked(lt); err != nil {
		return err
	}
	c.owned = nil
	c.show(nil, livePhaseNone)
	return nil
}

// stopTargetLocked unbinds and confirms process cleanup, publishing a failed
// cleanup immediately. Its caller owns the successful transition: explicit
// stops publish none, spontaneous endings publish ended atomically. liveMu is held.
func (c *ControlPlane) stopTargetLocked(lt *liveTarget) error {
	c.bindMu.Lock()
	if c.bound == lt {
		c.bound = nil
	}
	c.bindMu.Unlock()
	if err := lt.proc.Stop(); err != nil {
		c.show(lt, livePhaseNotStopped)
		return err
	}
	return nil
}

// show publishes lt in phase for get_live_target and the change list's
// version. Callers hold c.liveMu, so what is shown follows owned and bound.
func (c *ControlPlane) show(lt *liveTarget, phase livePhase) {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	c.shown, c.shownPhase = lt, phase
	c.ended, c.failed = nil, nil
}

// failedStart publishes that the accepted start of commit produced no running
// target because step failed, and returns live_target_failed with the same
// message, so the reply and every later get_live_target agree. Callers hold
// c.liveMu and have confirmed that the start left no process.
func (c *ControlPlane) failedStart(commit string, step verifyrun.LiveStartStep, message string) error {
	c.bindMu.Lock()
	defer c.bindMu.Unlock()
	c.failed = &genhighbay.LiveTargetStartFailure{
		CandidateCommit: commit, FailedAt: liveTime(time.Now()), FailedStep: string(step), Message: message,
	}
	return genhighbay.MakeLiveTargetFailed(errors.New(message))
}

// boundLive returns the bound target or the refusal from the same state read.
func (c *ControlPlane) boundLive() (*liveTarget, error) {
	c.bindMu.RLock()
	defer c.bindMu.RUnlock()
	if c.bound != nil {
		return c.bound, nil
	}
	if c.ended != nil {
		return nil, genhighbay.MakeLiveTargetEnded(errors.New(c.ended.Message))
	}
	if c.shown != nil && c.shownPhase == livePhaseRunning {
		select {
		case <-c.shown.proc.Done():
			// Output has ended while cleanup is still being confirmed. Drafts
			// already know the connection ended; the public stopped observation
			// is published only after the process owner confirms cleanup.
			return nil, genhighbay.MakeLiveTargetEnded(errors.New(msgLiveEnded))
		default:
		}
	}
	return nil, genhighbay.MakeNoLiveTarget(errors.New(msgNoLiveTarget))
}

// liveTargetState returns the shown target as get_live_target reports it,
// with the prompts in force sorted by identifier.
func (c *ControlPlane) liveTargetState() genhighbay.LiveTargetLifecycle {
	c.bindMu.RLock()
	defer c.bindMu.RUnlock()
	if c.ended != nil {
		ended := *c.ended
		return genhighbay.NewLiveTargetLifecycleEnded(&ended)
	}
	if c.failed != nil {
		failed := *c.failed
		return genhighbay.NewLiveTargetLifecycleStartFailed(&failed)
	}
	lt := c.shown
	switch c.shownPhase {
	case livePhaseStarting:
		return genhighbay.NewLiveTargetLifecycleStarting(&genhighbay.LiveTargetStarting{
			CandidateCommit: lt.commit,
			Since:           liveTime(lt.launchedAt),
		})
	case livePhaseRunning:
		prompts := make([]*genhighbay.LivePrompt, 0, len(lt.drafts))
		for k, d := range lt.drafts {
			item := &genhighbay.LivePrompt{
				PromptID:   k.promptID,
				Version:    d.version,
				AcceptedAt: liveTime(d.acceptedAt),
			}
			if k.serviceKey != "" {
				svc := k.serviceKey
				item.ServiceKey = &svc
			}
			prompts = append(prompts, item)
		}
		slices.SortFunc(prompts, func(a, b *genhighbay.LivePrompt) int {
			var as, bs string
			if a.ServiceKey != nil {
				as = *a.ServiceKey
			}
			if b.ServiceKey != nil {
				bs = *b.ServiceKey
			}
			if c := strings.Compare(as, bs); c != 0 {
				return c
			}
			return strings.Compare(a.PromptID, b.PromptID)
		})
		var services []*genhighbay.LiveServiceTarget
		if len(lt.services) > 0 {
			services = make([]*genhighbay.LiveServiceTarget, 0, len(lt.services))
			for _, key := range slices.Sorted(maps.Keys(lt.services)) {
				svc := lt.services[key]
				avail := make([]string, len(svc.promptIDs))
				copy(avail, svc.promptIDs)
				services = append(services, &genhighbay.LiveServiceTarget{
					ServiceKey:       key,
					URL:              svc.url,
					AvailablePrompts: avail,
				})
			}
		}
		var environment *string
		if lt.proc.Environment != "" {
			environment = &lt.proc.Environment
		}
		return genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
			CandidateCommit: lt.commit,
			TargetID:        lt.targetID,
			Environment:     environment,
			ActiveModel:     &genhighbay.ModelConnection{Connection: lt.model},
			URL:             lt.proc.URL,
			StartedAt:       liveTime(lt.readyAt),
			Prompts:         prompts,
			Services:        services,
		})
	case livePhaseNotStopped:
		return genhighbay.NewLiveTargetLifecycleNotConfirmedStopped(&genhighbay.LiveTargetNotConfirmedStopped{
			CandidateCommit: lt.commit,
			Message:         msgStopFailed,
		})
	default:
		return genhighbay.NewLiveTargetLifecycleNone(&genhighbay.LiveTargetNone{})
	}
}

// liveTargetVersion returns the live target's part of the change list's
// version, derived from the same published state as get_live_target. It
// reads under bindMu alone and records no span.
func (c *ControlPlane) liveTargetVersion() liveTargetVersion {
	state := c.liveTargetState()
	v := liveTargetVersion{State: string(state.Kind())}
	if ended, ok := state.AsEnded(); ok {
		v.Commit, v.Since, v.EndedAt = ended.CandidateCommit, ended.StartedAt, ended.EndedAt
	}
	if failed, ok := state.AsStartFailed(); ok {
		v.Commit, v.EndedAt = failed.CandidateCommit, failed.FailedAt
	}
	if starting, ok := state.AsStarting(); ok {
		v.Commit, v.Since = starting.CandidateCommit, starting.Since
	}
	if running, ok := state.AsRunning(); ok {
		v.Commit, v.Since = running.CandidateCommit, running.StartedAt
		for _, svc := range running.Services {
			v.Services = append(v.Services, [2]string{svc.ServiceKey, svc.URL})
		}
		for _, prompt := range running.Prompts {
			svc := ""
			if prompt.ServiceKey != nil {
				svc = *prompt.ServiceKey
			}
			v.Prompts = append(v.Prompts, [3]string{svc, prompt.PromptID, prompt.Version})
		}
	}
	if stuck, ok := state.AsNotConfirmedStopped(); ok {
		v.Commit = stuck.CandidateCommit
	}
	return v
}

// liveTime formats a live target time for its read: UTC, RFC 3339 with
// nanoseconds, so a stop and a new start within the same second still report
// different start times.
func liveTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// LiveRoot returns the directory under which a control plane whose cards are
// in cardsDir keeps its live targets.
func LiveRoot(cardsDir string) string {
	return filepath.Join(cardsDir, liveDirName)
}

// newLiveState returns the live-target state for a control plane whose cards
// are in cardsDir, retaining only the launch command and start timeout from
// cfg; the control plane's model choice (model.go) owns the environment live
// targets start with.
func newLiveState(cfg *LiveConfig, cardsDir string) liveState {
	ctx, cancel := context.WithCancel(context.Background())
	if cfg == nil {
		return liveState{liveRoot: LiveRoot(cardsDir), serverCtx: ctx, cancelServer: cancel}
	}
	return liveState{
		liveConfigured: true,
		liveCommand:    cfg.Command,
		liveTimeout:    cfg.StartTimeout,
		liveRoot:       LiveRoot(cardsDir),
		liveBaseEnv:    cfg.Env,
		serverCtx:      ctx,
		cancelServer:   cancel,
	}
}

// liveDraftError maps an override error to draft_override's errors with
// fixed explanations, because the target's own messages are untrusted.
func liveDraftError(err error, lt *liveTarget) error {
	var unauthorized genprompts.Unauthorized
	var serviceErr *goa.ServiceError
	switch {
	case errors.As(err, &unauthorized):
		return genhighbay.MakeTargetRejectedCredential(errors.New("the live target rejected this server's key; nothing changed. Start it again with start_live_target"))
	case errors.As(err, &serviceErr) && serviceErr.Name == "unknown_prompt":
		return genhighbay.MakePromptNotFound(errors.New("the live target has no prompt with this ID; nothing changed"))
	case errors.As(err, &serviceErr) && serviceErr.Name == "invalid_prompt":
		return genhighbay.MakeInvalidPrompt(errors.New("the live target rejected the template because it does not render with the prompt's registered spec; nothing changed"))
	}
	select {
	case <-lt.proc.Done():
		return genhighbay.MakeLiveTargetEnded(errors.New("the live target stopped during the update, so it may or may not have applied it; start it again with start_live_target"))
	default:
	}
	return genhighbay.MakeUpdateNotConfirmed(errors.New("the live target did not confirm the update, so it may or may not have applied it; keep the draft and send it again"))
}

// newPromptsClient returns the generated prompt-operation client for a live
// target's loopback origin. Redirects are not followed, so the key reaches
// only that origin.
func newPromptsClient(origin string) (*genprompts.Client, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, fmt.Errorf("live target URL: %w", err)
	}
	doer := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	transport := genpromptsclient.NewClient(u.Scheme, u.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	return genprompts.NewClient(transport.ListPrompts(), transport.OverridePrompt()), nil
}

// newLiveKey returns a new random key for one live target.
func newLiveKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("create live target key: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// resolveLivePromptClient selects the prompt client and owning service_key for
// a draft_override call against lt. Single-binary targets have no Services map
// and refuse an explicit service_key; multi-service targets route explicit
// service_key directly, auto-route a unique prompt_id when service_key is
// omitted, and refuse duplicate prompt_ids across services with invalid_prompt.
func resolveLivePromptClient(lt *liveTarget, serviceKey, promptID string) (*genprompts.Client, string, error) {
	if len(lt.services) == 0 {
		if serviceKey != "" {
			return nil, "", genhighbay.MakePromptNotFound(fmt.Errorf(
				"the running live target does not expose multi-service routing, so service_key %q was not found; nothing changed",
				serviceKey,
			))
		}
		return lt.client, "", nil
	}
	if serviceKey != "" {
		svc, ok := lt.services[serviceKey]
		if !ok {
			return nil, "", genhighbay.MakePromptNotFound(fmt.Errorf(
				"the running live target has no service %q; nothing changed",
				serviceKey,
			))
		}
		if !slices.Contains(svc.promptIDs, promptID) {
			return nil, "", genhighbay.MakePromptNotFound(fmt.Errorf(
				"service %q on the running live target has no prompt %q; nothing changed",
				serviceKey, promptID,
			))
		}
		return svc.client, serviceKey, nil
	}
	var matches []string
	for _, key := range slices.Sorted(maps.Keys(lt.services)) {
		if slices.Contains(lt.services[key].promptIDs, promptID) {
			matches = append(matches, key)
		}
	}
	switch len(matches) {
	case 0:
		return nil, "", genhighbay.MakePromptNotFound(fmt.Errorf(
			"no service on the running live target has prompt %q; nothing changed",
			promptID,
		))
	case 1:
		return lt.services[matches[0]].client, matches[0], nil
	default:
		return nil, "", genhighbay.MakeInvalidPrompt(fmt.Errorf(
			"prompt %q is registered by multiple services (%s); pass service_key to choose which service to update; nothing changed",
			promptID, strings.Join(matches, ", "),
		))
	}
}
