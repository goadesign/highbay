// Package controlplane implements the Highbay MCP software factory control
// plane: authenticated intent & ambiguity resolution (CP1), evaluated C4
// architecture & cost/safety guardrail preview (CP2), target-bound Fast Draft
// Mode prompt overrides (CP3), and recorded promotion approval of a passed
// verification report (CP5).
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/server"
	genmcphighbay "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/server"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/buildversion"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/diff"
	"github.com/goadesign/highbay/internal/goldenpath"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/traceview"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/gorilla/websocket"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
)

type (
	// Principal identifies the authenticated operator invoking the Highbay control plane.
	Principal struct {
		// ID is the stable authenticated operator identifier (for example, "alice@example.com").
		ID string
		// CallerID identifies the browser session or agent responsible for an action.
		CallerID string
		// Kind is established by the credential owner, never by request payloads.
		Kind CallerKind
	}

	// RequestAuthenticator verifies an incoming HTTP request and returns the
	// authenticated Principal.
	RequestAuthenticator func(r *http.Request) (Principal, error)

	// ObservedService supplies the Highbay endpoints and their operation
	// accounting to the HTTP and MCP transports.
	ObservedService interface {
		genhighbay.Service
		BeginOperation(Principal) func()
	}

	// principalContextKey is the context key storing the authenticated Principal.
	principalContextKey struct{}

	// PromotionTarget is the promotion owner's view of a candidate being
	// promoted at Checkpoint 5. The project server binds it from the stored
	// promotion settings; approve_merge never takes these facts from its
	// caller, because a caller-supplied report or binary digest would let the
	// caller approve its own claims.
	PromotionTarget interface {
		// LoadReport returns the verification report that verify.Run wrote
		// under digest, from storage only the evaluator writes. It fails when
		// no such report exists.
		LoadReport(ctx context.Context, digest string) (verify.Report, error)
		// CurrentArtifacts returns the SHA-256 digests of the candidate
		// binaries measured independently for candidateCommit, as one coherent
		// snapshot the implementation does not change after returning it. It
		// fails when those binaries cannot be measured. approve_merge checks a
		// report against it, and get_change and confirm_intent return a saved
		// approval only while its binary digests still match.
		CurrentArtifacts(ctx context.Context, candidateCommit string) (map[string]string, error)
	}

	// Options configures a ControlPlane instance.
	Options struct {
		// CardsDir is the directory where the control plane saves its CP1
		// Change Cards, one file per card. It is required, and one process at
		// a time may use it.
		CardsDir string
		// TracerProvider optionally supplies the host-owned SDK provider used
		// to record authenticated operation diagnostics from construction.
		// When nil, operations keep global telemetry but ListTraces returns
		// not_implemented. The host shuts down this provider after Close, or
		// if New fails; the control plane never shuts it down.
		TracerProvider *sdktrace.TracerProvider
		// WorkspaceDir is the required initial filesystem workspace bound to this
		// control plane. Cards, runs, and reports must live outside
		// it, and CP1/CP2/CP3/CP4/CP5 can read or derive project inputs from
		// the bound workspace.
		WorkspaceDir string
		// ObserveWorkspace is the required source of repository evidence for
		// the bound workspace.
		ObserveWorkspace ObserveWorkspace
		// InitStageDir is an optional operator-owned staging parent directory
		// outside WorkspaceDir on the same filesystem device used by
		// init_project before atomic publication.
		InitStageDir string
		// Checker runs check_project and update_dependencies containers on
		// the local Docker engine. When nil, both tools return
		// not_implemented.
		Checker *candidate.ContainerRunner
		// CheckHelper starts the check helper process that runs each
		// check_project and update_dependencies operation, so its containers
		// are removed even if this server dies. It is required when Checker
		// is set; the composition root binds it (see CheckHelper).
		CheckHelper CheckHelper
		// CheckTimeout bounds one whole check or dependency operation. It
		// must be positive when Checker is set; New rejects zero or a
		// negative value. Per-operation directories live under CardsDir; each
		// is owned by the check helper that holds its lock, and this server's
		// recovery acts on one only once that lock is free.
		CheckTimeout time.Duration
		// GoProxyEnv holds the operator's GOPROXY, GOSUMDB, GOPRIVATE,
		// GONOPROXY, GONOSUMDB and GOINSECURE settings as KEY=value, passed
		// to dependency-download containers and nothing else.
		GoProxyEnv []string
		// Evaluator evaluates Goa design snapshots for refresh_story and
		// diff. When nil, New constructs a default designeval.Evaluator (using
		// <CardsDir>/designeval as its protected temporary parent). A host-supplied
		// Evaluator must use a protected directory outside WorkspaceDir.
		// The default uses BuildCacheDir when supplied; embedded hosts can pass
		// it through designeval.NewEvaluatorWithCache too.
		Evaluator *designeval.Evaluator
		// ResolveProtobuf supplies the host's pinned compiler directory to
		// default generators if their staged design declares gRPC.
		ResolveProtobuf func(context.Context) (string, error)
		// NewGenerator constructs a fresh scaffold.Generator for each
		// init_project call. When nil, InitProject constructs a fresh
		// evaluator under "<CardsDir>/designeval" per call, sharing BuildCacheDir
		// when supplied. When a host supplies NewGenerator, each generator must
		// use a protected directory outside WorkspaceDir.
		NewGenerator func() scaffold.Generator
		// InitRunner runs external commands (`git`, `go`) during init_project.
		// When nil, scaffold.RunCommand is used.
		InitRunner scaffold.Runner
		// HighbayVersion is the exact canonical Highbay module version pinned in
		// `eval/go.mod` by init_project. When empty, init_project returns
		// not_implemented.
		HighbayVersion string
		// PromotionTarget optionally supplies CP5 verification reports and
		// measured release binary digests. When nil and ResolvePromotionTarget
		// resolves nil, approve_merge loads reports from the configured
		// verifier's ReportDir and records approvals without release-file
		// digests.
		PromotionTarget PromotionTarget
		// ResolvePromotionTarget dynamically resolves an optional
		// PromotionTarget from the currently bound workspace directory when
		// PromotionTarget is nil.
		ResolvePromotionTarget func(ctx context.Context, workspaceDir string) (PromotionTarget, error)
		// Verification is the operator's stored evaluator: the CP4
		// configuration stored with `highbay verification set`. Every change
		// verifies with it and needs no build; New refuses it together with
		// WrittenTestRuns, because a project verifies with one source.
		Verification *VerificationConfig
		// VerificationEnv overlays host-owned settings on the verification
		// executor's inherited environment, such as the installed tools directory.
		VerificationEnv []string
		// RunsDir is the protected verification runs directory used by
		// get_verification, list_verifications, and init_project when
		// Verification is nil. WrittenTestRuns requires it.
		RunsDir string
		// BuildCacheDir is the retained Go package cache for project design
		// evaluation, initialization, test-report checking, live targets and
		// verification. Verification or WrittenTestRuns requires it. It must lie
		// outside the workspace. Concurrent operations share it on one machine
		// using a local filesystem; operation cleanup never removes it.
		BuildCacheDir string
		// CheckModuleCacheDir is an optional retained Go module cache for Docker
		// checks and dependency updates. Supply an existing, private 0700 directory
		// owned by this account, outside source and operation storage. Only trusted
		// preparation/tidy containers may write it; tests mount it read-only.
		// Cleanup never removes it. Empty keeps the operation-local cache default;
		// Checker alone requires neither this directory nor BuildCacheDir.
		CheckModuleCacheDir string
		// CheckBuildCacheDir is an optional retained Linux Go build cache (GOCACHE)
		// for Docker checks. Supply an existing, private 0700 directory owned by
		// this account, outside source, operation storage, and CheckModuleCacheDir.
		// Cleanup never removes it. Empty keeps the per-container scratch cache.
		CheckBuildCacheDir string
		// WrittenTestRuns lets verify_change run, in RunsDir, the tests
		// accepted for each change's build, in a project without a stored
		// evaluator. start_live_target uses the same accepted tests, both
		// read from the repository holding WorkspaceDir,
		// which it requires. Without it and without Verification, neither
		// runs.
		WrittenTestRuns *WrittenTestRuns
		// Live lets start_live_target build and run CP3 live targets in
		// <CardsDir>/live. Without it, or without Verification or
		// WrittenTestRuns, start_live_target fails.
		Live *LiveConfig
		// Team is the required project owner and service composed before this
		// control plane. New validates and copies the binding before serving.
		Team *TeamBinding
		// OperationObserver is the required project owner of authorized operation
		// lifetimes. Its callbacks run inside the HTTP and MCP endpoint policy.
		OperationObserver OperationObserver
		// OpenViews mints and opens a browser session through the project credential owner.
		// It must never return a private link in the operation's model-visible result.
		OpenViews func(context.Context) error
		// Stopping ends when the host begins to stop this server, before it
		// stops serving requests and well before Close. The workers' waiting
		// reads return then, so an open wait never holds the host's shutdown.
		// Nil never ends.
		Stopping context.Context
		// Model is the model state this control plane starts with: the one
		// a server that replaced itself with a newer build took from its
		// predecessor with ModelState. The zero value holds nothing and
		// chooses no model, as every other start does.
		Model ModelState
	}

	// ModelState is what a control plane holds about models in memory only:
	// the provider request settings handed over to it and the model choice
	// live targets receive. It carries setting values, so it is never
	// returned by an operation, saved or logged; a server that replaces
	// itself with a newer build passes it to the next process directly.
	ModelState struct {
		// Settings are the held request settings, one per provider.
		Settings []modelsettings.Settings
		// Connection is the model choice; the zero value chooses none.
		Connection genhighbay.ModelEndpoint
	}

	// storedChangeCard holds a versioned Change Card alongside its authenticated
	// owner principal, server-observed design source snapshot, optional
	// adopted domain Stories, and the revision proposed beside it, if any.
	storedChangeCard struct {
		// card is the revision in force.
		card *genhighbay.ChangeCard
		// owner is the authenticated Principal.ID that created the card.
		owner string
		// designCommit identifies the evaluated files saved for this revision.
		designCommit string
		// designDeps maps each loaded design module to "<version_or_replace>#<sum>",
		// bound into request_revision when non-empty.
		designDeps map[string]string
		// stories holds the evaluated domain Stories adopted for this revision,
		// or nil when none were adopted.
		stories []designeval.StorySummary
		// architecture is the evaluated topology retained outside the revision hash.
		architecture *savedArchitecture
		// systemEval retains the evaluated 4-layer SystemEvaluation outside the revision hash.
		systemEval *designeval.SystemEvaluation
		// madeFrom is this revision's immutable design provenance, absent on older cards.
		madeFrom *madeFromSnapshot
		// baselineCommit identifies the repository commit read when evaluating the card's baseline.
		baselineCommit string
		// baselineDesignCommit identifies the saved design from baselineCommit, empty for a new system.
		baselineDesignCommit string
		// baselineEval holds the evaluated 4-layer SystemEvaluation at baselineCommit when available.
		baselineEval *designeval.SystemEvaluation
		// skepticStatus records the Skeptic review state of the revision in force.
		skepticStatus string
		// skepticPass identifies the review started for this design.
		skepticPass savedSkepticPass
		// earlyAgreementReview tracks the waived review of this agreement.
		earlyAgreementReview savedEarlyAgreementReview
		// skepticFindings holds the server-owned Skeptic findings on the revision in force.
		skepticFindings []*genhighbay.SkepticFinding
		// deferredSkepticFindings carries late findings on superseded drafts
		// into the next proposal, when an agreement is already in force.
		deferredSkepticFindings []*genhighbay.SkepticFinding
		// decisionAnswers holds the revision-bound Studio Decision answers on the revision in force.
		decisionAnswers []*genhighbay.DecisionAnswerState
		// pendingOptionChecks maps decision_key to the answered Option's delta
		// expectation and pre-answer StructuralSnapshot for multi-revision verification.
		pendingOptionChecks map[string]pendingDecisionOptionCheck
		// verifiedTransitions holds chronological verified Decision transitions for supersession checks.
		verifiedTransitions []designeval.VerifiedDecisionTransition
		// revisionTargets maps each 4-layer request_revision saved on this card to
		// its target_key -> SHA-256 fingerprint map for Skeptic carry-forward.
		revisionTargets map[string]map[string]string
		// revisionOrder records saved request_revisions in chronological order so
		// delayed Skeptic replays never overwrite newer revision findings.
		revisionOrder []string
		// draftSeq is the monotonic Architect draft sequence assigned on ProposeChange or ReviseChange.
		draftSeq uint64
		// diagramLayouts holds saved C4 ViewLayout JSON objects keyed by view_key,
		// merged into diagram/layout.json at MergeChange.
		diagramLayouts map[string]json.RawMessage
		// agreedLayoutJSON fixes the arrangement from the moment the user agreed.
		agreedLayoutJSON string
		// designUpdates records accepted edits and their outcomes in acceptance order.
		designUpdates []savedDesignUpdate
		// deferredProposalRevision is the exact proposal the owner chose to review later.
		deferredProposalRevision string
		// designHistory maps prior revision IDs to the evaluation and design they held.
		designHistory map[string]savedHistoricalDesign
		// editableDocuments identifies the saved text each local editor copy came from.
		editableDocuments map[string]editableDesignCopy
		// savedAt is when the card store last wrote this card; zero for a
		// record not yet saved. It is not part of request_revision.
		savedAt time.Time
		// proposed is the revision the guide proposed beside a confirmed card,
		// waiting for the user to adopt or decline it; nil otherwise. card
		// stays the revision in force until then.
		proposed *storedRevision
		// answers holds the answers the user chose on the latest revision and
		// has not confirmed; nil when there are none. See answerDraft.
		answers *answerDraft
	}

	// storedRevision is a proposed revision saved beside a confirmed card, with
	// the design source and Stories it was made from, so its request_revision
	// is computed and checked on its own.
	storedRevision struct {
		// card is the proposed revision, always in needs_confirmation status.
		card *genhighbay.ChangeCard
		// designCommit identifies the evaluated files saved for the proposal.
		designCommit string
		// designDeps maps each loaded design module to "<version_or_replace>#<sum>".
		designDeps map[string]string
		// stories holds the proposal's evaluated domain Stories, or nil.
		stories []designeval.StorySummary
		// architecture is the evaluated topology retained outside the revision hash.
		architecture *savedArchitecture
		// systemEval retains the proposal's evaluated 4-layer SystemEvaluation.
		systemEval *designeval.SystemEvaluation
		// madeFrom is this revision's immutable design provenance, absent on older cards.
		madeFrom *madeFromSnapshot
		// baselineCommit identifies the repository commit read for this revision's baseline.
		baselineCommit string
		// baselineDesignCommit identifies the saved design from baselineCommit, empty for a new system.
		baselineDesignCommit string
		// baselineEval holds the evaluated 4-layer SystemEvaluation at baselineCommit when available.
		baselineEval *designeval.SystemEvaluation
		// skepticStatus records the Skeptic review state of this proposed revision.
		skepticStatus string
		// skepticPass identifies the review started for this proposal.
		skepticPass savedSkepticPass
		// skepticFindings holds the server-owned Skeptic findings on this proposed revision.
		skepticFindings []*genhighbay.SkepticFinding
		// decisionAnswers holds the revision-bound Studio Decision answers on this proposed revision.
		decisionAnswers []*genhighbay.DecisionAnswerState
		// pendingOptionChecks maps decision_key to the answered Option's delta
		// expectation and pre-answer StructuralSnapshot for multi-revision verification.
		pendingOptionChecks map[string]pendingDecisionOptionCheck
		// verifiedTransitions holds chronological verified Decision transitions up to this proposal.
		verifiedTransitions []designeval.VerifiedDecisionTransition
		// draftSeq is the monotonic Architect draft sequence assigned on ReviseChange.
		draftSeq uint64
		// agreedLayoutJSON is present for a revision with a saved agreement arrangement.
		agreedLayoutJSON string
	}

	// pendingDecisionOptionCheck records the exact OptionExpectation and
	// pre-answer StructuralSnapshot captured when the user answered a Decision
	// so multi-revision Architect updates verify R_answered -> R_next accurately.
	pendingDecisionOptionCheck struct {
		// Expectation holds the structural deltas declared on the chosen Option.
		Expectation designeval.OptionExpectation `json:"expectation"`
		// Before is the StructuralSnapshot at the revision where the answer was recorded.
		Before designeval.StructuralSnapshot `json:"before"`
	}

	// canonicalAnswerPair is a deterministic key/value entry for JSON hashing.
	canonicalAnswerPair struct {
		// ID is the ambiguity question ID.
		ID string `json:"id"`
		// Answer is the selected option value.
		Answer string `json:"answer"`
	}

	// canonicalDepPair is a deterministic module/digest entry hashed into
	// RequestRevision when a 4-layer revision binds transitive DesignDeps.
	canonicalDepPair struct {
		// Module is the Go module path loaded by the design packages.
		Module string `json:"module"`
		// Digest is "<effective_version_or_replace>#<go_sum_digest>".
		Digest string `json:"digest"`
	}

	// canonicalCardRevision is the canonical JSON structure hashed to produce
	// RequestRevision without delimiter ambiguity.
	canonicalCardRevision struct {
		// QuestionCarries binds Agreement to the exact earlier answer and Story option shown.
		QuestionCarries []*genhighbay.QuestionCarry `json:",omitempty"`
		// ChangeID is the Change Card identifier.
		ChangeID string `json:"change_id"`
		// Owner is the authenticated creator principal ID.
		Owner string `json:"owner"`
		// Status is the Change Card status.
		Status string `json:"status"`
		// Prompt is the change's complete feature request as this revision
		// states it.
		Prompt string `json:"prompt"`
		// DesignCommit is the private Git commit containing the evaluated files.
		DesignCommit string `json:"design_commit"`
		// DesignDeps is the sorted slice of transitive design dependency digests,
		// omitted when empty so pre-cutover fixtures retain exact digests.
		DesignDeps []canonicalDepPair `json:"design_deps,omitempty"`
		// BasedOn identifies the earlier exact agreements implemented by this design.
		BasedOn []changeRevision `json:"based_on,omitempty"`
		// Stories is the ordered slice of evaluated domain Stories adopted for
		// this revision.
		Stories []designeval.StorySummary `json:"stories"`
		// Summary is the plain-English summary.
		Summary string `json:"summary"`
		// Ambiguities is the ordered slice of surfaced domain questions.
		Ambiguities []*genhighbay.AmbiguityQuestion `json:"ambiguities"`
		// Answers is the key-sorted slice of confirmed ambiguity answers.
		Answers []canonicalAnswerPair `json:"answers"`
		// Examples is the ordered slice of confirmed example checks.
		Examples []*genhighbay.AcceptanceExample `json:"examples"`
		// PreservedBehaviors is the ordered slice of preserved contract invariants.
		PreservedBehaviors []string `json:"preserved_behaviors"`
		// ConfirmedBy is the authenticated principal ID that confirmed the card.
		ConfirmedBy string `json:"confirmed_by"`
	}

	// ControlPlane implements genhighbay.Service.
	ControlPlane struct {
		// traces owns the bounded diagnostic records under the card-store lock.
		traces *traceview.Store
		// traceProvider is fixed at construction; only this control plane's
		// operation tracers record into its private store.
		traceProvider *sdktrace.TracerProvider
		// mu serializes every read-check-write of a saved card in this
		// process; the cards directory lock keeps other processes out.
		// A progress report holds mu before taking the project state lock so
		// its assignment cannot change while the project saves the report.
		mu sync.RWMutex
		// cards saves pending and confirmed CP1 Change Cards by change_id.
		cards *cardStore
		// lastDraftSeq tracks the highest assigned Architect draft sequence under mu.
		lastDraftSeq uint64
		// answerSends admits one revise_answers message at a time, from the
		// check of its answers through the posting of the message to the
		// recording of the answers. Answers are therefore recorded in the
		// order their messages reach the guide, and only for a message that
		// was posted.
		answerSends sync.Mutex
		// modelMu guards liveModel and heldSettings, which a hand-over can
		// change together; a launch or an accepted verification snapshots
		// them under it.
		modelMu sync.Mutex
		// liveModel is the model choice the next CP3 live target receives:
		// none until a hand-over brings a provider's default or
		// configure_model replaces it. get_model_connection reports it.
		liveModel genhighbay.ModelEndpoint
		// heldSettings maps each provider whose request settings the highbay
		// command handed over to those settings. It lives in memory only,
		// never shrinks while the server runs, and is never returned.
		heldSettings map[string]modelsettings.Settings
		// promotionTarget supplies CP5 reports and current promotion inputs;
		// nil when the project server bound none.
		promotionTarget PromotionTarget
		// resolvePromotionTarget dynamically resolves a PromotionTarget from
		// the currently bound workspace when promotionTarget is nil.
		resolvePromotionTarget func(ctx context.Context, workspaceDir string) (PromotionTarget, error)
		// verifier is how this control plane verifies changes, fixed by New:
		// no verification, the stored evaluator, or each change's accepted
		// tests. Every reader switches on it.
		verifier verifier
		// verificationEnv supplies host-owned environment entries to each run.
		verificationEnv []string
		// runsDir is the protected verification runs directory: RunsDir, or
		// the stored evaluator's when RunsDir is empty.
		runsDir string
		// buildCacheDir is the project-owned package cache, independent of run cleanup.
		buildCacheDir string
		// checkModuleCacheDir is retained dependency input, never operation scratch.
		checkModuleCacheDir string
		// checkBuildCacheDir retains Linux GOCACHE artifacts across Docker checks.
		checkBuildCacheDir string
		// evaluator evaluates designs for preview_architecture and diff. It
		// creates its build workspace on the first evaluation, and Close
		// removes it.
		evaluator *designeval.Evaluator
		// workspaceMu serializes InitProject and guards activeWorkspaceDir,
		// boundWorkspaceDev and boundWorkspaceIno.
		workspaceMu sync.RWMutex
		// initialWorkspaceRoot is the cleaned physical path of
		// Options.WorkspaceDir at startup.
		initialWorkspaceRoot string
		// protectedDirs holds the deduplicated physical paths of
		// initialWorkspaceRoot and its enclosing Git working tree root,
		// computed once at startup.
		protectedDirs []string
		// initialWorkspaceDev, initialWorkspaceIno, and initialWorkspaceVolumeID
		// record the device, inode, and durable OS volume ID of
		// initialWorkspaceRoot at startup.
		initialWorkspaceDev      uint64
		initialWorkspaceIno      uint64
		initialWorkspaceVolumeID string
		// activeWorkspaceDir is the currently bound workspace directory.
		activeWorkspaceDir string
		// boundWorkspaceDev and boundWorkspaceIno record the device and inode
		// of activeWorkspaceDir.
		boundWorkspaceDev uint64
		boundWorkspaceIno uint64
		// initStageDir is Options.InitStageDir.
		initStageDir string
		// checker is Options.Checker.
		checker *candidate.ContainerRunner
		// checkHelper is Options.CheckHelper.
		checkHelper CheckHelper
		// checkWorkDir is <cards dir>/check-work when Checker is set, the
		// parent of per-operation directories; empty otherwise. The card
		// store's exclusive lock keeps other servers out of it; each
		// operation directory is owned by the check helper that holds its
		// lock, possibly started by an earlier server, and recovery acts on
		// one only once that lock is free.
		checkWorkDir string
		// checkTimeout is Options.CheckTimeout.
		checkTimeout time.Duration
		// checkWait overrides defaultCheckWait in tests when positive.
		checkWait time.Duration
		// activeChecksMu guards activeChecks.
		activeChecksMu sync.Mutex
		// activeChecks tracks per-slot server-owned check_project operations.
		activeChecks map[int]*activeProjectCheck
		// goProxyEnv is Options.GoProxyEnv.
		goProxyEnv []string
		// work tracks finite operations before they start so Close and idle shutdown can observe them.
		work ownedWork
		// activeAdoptionBaseline identifies the check this server owns. A saved
		// running check without this live operation was interrupted. Guarded by mu.
		activeAdoptionBaseline string
		// repositoryWork is the active isolated repository operation, guarded by mu.
		repositoryWork *repositoryWorkTask
		// observeWorkspace is the source of current repository evidence.
		observeWorkspace ObserveWorkspace
		// storyRefreshMu guards storyRefreshes and each storyRefreshOp's state.
		storyRefreshMu sync.Mutex
		// storyRefreshes holds the current in-memory Story refresh operation per
		// authenticated principal and bound workspace identity.
		storyRefreshes map[storyRefreshKey]*storyRefreshOp
		// storyRefreshWithTimeout injects the refresh deadline in deterministic tests.
		storyRefreshWithTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
		// storyRefreshWait overrides defaultStoryRefreshWait in tests; negative skips waiting.
		storyRefreshWait time.Duration
		// changesWait and changesPoll override defaultChangesWait and
		// defaultChangesPoll in tests when positive.
		changesWait, changesPoll time.Duration
		// assignmentWait and assignmentPoll override defaultAssignmentWait
		// and defaultAssignmentPoll in tests when positive.
		assignmentWait, assignmentPoll time.Duration
		// initPhase is the sentence naming what the admitted init_project is
		// doing, for the change list; nil when none is admitted.
		initPhase atomic.Pointer[string]
		// initOwner and draftOwner record the principal whose starter
		// initialization or update_draft completed in this server run so
		// another principal's calls cannot move an empty project's version.
		initOwner  atomic.Pointer[string]
		draftOwner atomic.Pointer[string]
		// initTurn admits one init_project at a time. Its holder alone
		// publishes and clears initPhase; a second call waits here and
		// publishes nothing until the first has cleared its phase.
		initTurn sync.Mutex
		// initGate orders the change list's workspace reads against an
		// initialization taking the workspace for minutes. A list read
		// holds it shared while it decides whether an initialization runs
		// and, when none does, while it reads the workspace. The admitted
		// init_project takes it exclusively to publish its first phase, so
		// it takes the workspace only after every such read has finished,
		// and every later read sees the phase and stays off the workspace.
		initGate sync.RWMutex
		// newGenerator constructs a fresh scaffold.Generator for each
		// InitProject call when non-nil.
		newGenerator func() scaffold.Generator
		// resolveProtobuf is also used by fresh init_project generators.
		resolveProtobuf func(context.Context) (string, error)
		// initRunner runs external commands during InitProject.
		initRunner scaffold.Runner
		// highbayVersion pins new test modules and identifies older runtimes.
		highbayVersion string
		// initStepHook is an optional test hook invoked in InitProject at
		// "after_wal" (after Step 1 writeWorkspaceRecord before renameat.NoReplace)
		// and "after_rename" (after renameat.NoReplace and Fsync before verifyPublishedTarget).
		initStepHook func(step string)
		// liveState holds the live CP3 target state.
		liveState
		// buildCopyFactory replaces the copy owner only in deterministic start tests.
		buildCopyFactory func(context.Context, string, scaffold.Layout) (buildCopy, error)
		// studioGenerate replaces g0 code generation only in deterministic Studio start tests.
		studioGenerate func(context.Context, designeval.ModuleSnapshot) (map[string][]byte, error)
		// buildIdentityCheck replaces the host identity check in tests.
		buildIdentityCheck func(context.Context, string) error
		// builderCopyTurn reserves the builder's copy independently of test checks.
		// Later copy operations take it without waiting before workingCopyTurn.
		builderCopyTurn chan struct{}
		// builderSlotTurns reserves parallel Studio Builder copies (.highbay-build-1..4)
		// per slot; index 0 aliases builderCopyTurn (.highbay-build).
		builderSlotTurns [testwriter.MaxParallelBuilders + 1]chan struct{}
		// baseGenMu serializes Studio update_dependencies base_generation transitions.
		baseGenMu sync.Mutex
		// studioRunMu serializes Studio VerifyChange run acceptance against
		// maybeReopenStudioSlicesForRepair slice reopening so a newly started or
		// late-finishing verification run is never invalidated by an older failure.
		// Lock order: workspaceMu -> studioRunMu -> mu.
		studioRunMu sync.Mutex
		// studioRepairBeforeLock is an optional test hook invoked in
		// maybeReopenStudioSlicesForRepair between its unlocked preflight and
		// acquiring studioRunMu.
		studioRepairBeforeLock func()
		// workingCopyTurn is the one lock on the project's test working copy,
		// a channel with room for one value: a sender takes the turn, a
		// receive releases it, and a waiter can give up when its context
		// ends. Whoever holds the turn is the only one opening the copy,
		// writing the required tests into it, checking it or recording its
		// accepted tests, for the whole of that step: a build start takes it
		// without waiting, and the report checker holds it for each report it
		// judges. With workspaceMu as the outer lifetime gate, locks are taken in
		// the order builderCopyTurn, workingCopyTurn, reportMu, draftMu, mu,
		// never the other way: the turn's steps run for minutes, and mu guards
		// every card and build read.
		workingCopyTurn chan struct{}
		// reportMu serializes report_tests_finished with the report
		// checker's last step, which confirms that a build is still the one
		// it checked, records accepted tests and saves the verdict. A report
		// thus never falls between that confirmation and the commit; it
		// waits for one Record, which takes milliseconds. Taken after
		// workingCopyTurn and before mu.
		reportMu sync.Mutex
		// draftMu serializes the draft and its made-from list. Git and evaluation
		// work never run under mu; only draft file copies and merge-file run
		// under draftMu. The new draft owners activate this lock in later slices.
		draftMu sync.Mutex
		// reportWake tells the report checker that a report was recorded.
		// It has room for one value; report_tests_finished sends without
		// waiting, and a full channel already says the same.
		reportWake chan struct{}
		// reports is the project's report checker;
		// reportWorker runs it and drains before stores close.
		reports *reportChecker
		// openViews is injected by the project composition root and owns private browser exchange.
		openViews func(context.Context) error
		// stopping is closed when the host begins to stop the server; nil
		// when the host gave no such signal.
		stopping     <-chan struct{}
		reportWorker sync.WaitGroup
		// buildStartWithTimeout injects the phase deadline in deterministic tests.
		buildStartWithTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
		// team is the single injected owner; teamWorker drains before stores close.
		team       TeamBinding
		teamWorker sync.WaitGroup
		// operationObserver observes only the Highbay operations the caller may run.
		operationObserver OperationObserver
		// editableDesignWorker notices saves to the person's local document copies.
		editableDesignWorker sync.WaitGroup
	}
)

const (
	// StatusNeedsConfirmation indicates CP1 halted on genuine domain ambiguity.
	StatusNeedsConfirmation = "needs_confirmation"
	// StatusConfirmed indicates CP1 is locked and ready for codegen/verification.
	StatusConfirmed = "confirmed"
)

// WithPrincipal returns a child context carrying the authenticated Principal.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFromContext extracts the authenticated Principal from ctx. It
// reports none when the ID is empty or not valid UTF-8: the ID is saved as a
// card's owner, and invalid bytes would be saved as U+FFFD, so the same
// principal would no longer own its own card.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	if !ok || strings.TrimSpace(p.ID) == "" || !utf8.ValidString(p.ID) {
		return Principal{}, false
	}
	p.ID = strings.TrimSpace(p.ID)
	return p, true
}

// New constructs a ControlPlane that saves its Change Cards under
// opts.CardsDir, so cards written by an earlier process are served again. Team
// and a physical WorkspaceDir are required; invalid bindings fail before the
// card store is opened or created. New copies the validated Team binding. It
// creates the directory when missing and holds its lock until Close; it fails
// when CardsDir is empty or another process holds the lock.
func New(opts Options) (*ControlPlane, error) {
	return newWithWorkspaceGitTimeout(opts, context.WithTimeout)
}

// newWithWorkspaceGitTimeout preserves New's construction and cleanup while
// allowing deterministic tests to shorten only its workspace Git deadline.
func newWithWorkspaceGitTimeout(
	opts Options,
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc),
) (*ControlPlane, error) {
	cleanupFailedNew := func() error {
		var evalErr error
		if opts.Evaluator != nil {
			evalErr = opts.Evaluator.Close()
		}
		return evalErr
	}
	if opts.Team == nil {
		return nil, errors.Join(errors.New("Team is required"), cleanupFailedNew())
	}
	if opts.Team.Owner == "" || opts.Team.Service == nil {
		return nil, errors.Join(errors.New("Team requires an owner and service"), cleanupFailedNew())
	}
	if opts.OperationObserver == nil {
		return nil, errors.Join(errors.New("OperationObserver is required"), cleanupFailedNew())
	}
	if opts.ObserveWorkspace == nil {
		return nil, errors.Join(errors.New("ObserveWorkspace is required"), cleanupFailedNew())
	}
	highbayVersion := strings.TrimSpace(opts.HighbayVersion)
	if highbayVersion != "" && !buildversion.ValidVersion(highbayVersion) {
		err := fmt.Errorf("highbay version %q must be a canonical semantic version such as v0.1.0", opts.HighbayVersion)
		return nil, errors.Join(err, cleanupFailedNew())
	}
	wsRoot, wsDev, wsIno, wsVolID, err := openWorkspaceRootAndStat(opts.WorkspaceDir)
	if err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	if opts.Verification != nil && opts.WrittenTestRuns != nil {
		err := errors.New("set either Verification or WrittenTestRuns, not both: a project verifies with its stored evaluator or with each change's accepted tests")
		return nil, errors.Join(err, cleanupFailedNew())
	}
	if opts.WrittenTestRuns != nil && opts.RunsDir == "" {
		err := errors.New("WrittenTestRuns requires RunsDir, where its runs are kept")
		return nil, errors.Join(err, cleanupFailedNew())
	}
	if (opts.Verification != nil || opts.WrittenTestRuns != nil) && opts.BuildCacheDir == "" {
		return nil, errors.Join(errors.New("Verification and WrittenTestRuns require BuildCacheDir"), cleanupFailedNew())
	}
	if opts.BuildCacheDir != "" {
		var err error
		opts.BuildCacheDir, err = abspath.EvalMissing(opts.BuildCacheDir)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("resolve build cache directory: %w", err), cleanupFailedNew())
		}
	}
	if opts.CheckModuleCacheDir, err = resolveStartupCheckCache("check module cache directory", opts.CheckModuleCacheDir); err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	if opts.CheckBuildCacheDir, err = resolveStartupCheckCache("check build cache directory", opts.CheckBuildCacheDir); err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	runsDir, initStageDir, verif, protectedDirs, err := normalizeAndValidateStartupPaths(opts, wsRoot, withTimeout)
	if err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	if err := validateStartupCheckCaches(opts, runsDir, initStageDir, verif, protectedDirs); err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	cards, err := openCardStore(opts.CardsDir)
	if err != nil {
		return nil, errors.Join(err, cleanupFailedNew())
	}
	traces, err := traceview.Open(cards.dir)
	if err != nil {
		return nil, errors.Join(err, cards.close(), cleanupFailedNew())
	}
	eval := opts.Evaluator
	if eval == nil {
		parent := filepath.Join(cards.dir, "designeval")
		if opts.BuildCacheDir != "" {
			eval, err = designeval.NewEvaluatorWithCache(parent, opts.BuildCacheDir)
			if err != nil {
				return nil, errors.Join(err, traces.Close(), cards.close(), cleanupFailedNew())
			}
		} else {
			eval = designeval.NewEvaluatorInDir(parent)
		}
		eval.SetProtobufResolver(opts.ResolveProtobuf)
	}
	cp := &ControlPlane{
		cards:                    cards,
		traces:                   traces,
		traceProvider:            opts.TracerProvider,
		liveModel:                genhighbay.NewModelEndpointNone(&genhighbay.ModelNone{}),
		heldSettings:             map[string]modelsettings.Settings{},
		promotionTarget:          opts.PromotionTarget,
		resolvePromotionTarget:   opts.ResolvePromotionTarget,
		verifier:                 verif,
		verificationEnv:          slices.Clone(opts.VerificationEnv),
		runsDir:                  runsDir,
		buildCacheDir:            opts.BuildCacheDir,
		checkModuleCacheDir:      opts.CheckModuleCacheDir,
		checkBuildCacheDir:       opts.CheckBuildCacheDir,
		evaluator:                eval,
		initialWorkspaceRoot:     wsRoot,
		protectedDirs:            protectedDirs,
		initialWorkspaceDev:      wsDev,
		initialWorkspaceIno:      wsIno,
		initialWorkspaceVolumeID: wsVolID,
		activeWorkspaceDir:       wsRoot,
		observeWorkspace:         opts.ObserveWorkspace,
		boundWorkspaceDev:        wsDev,
		boundWorkspaceIno:        wsIno,
		initStageDir:             initStageDir,
		checker:                  opts.Checker,
		checkHelper:              opts.CheckHelper,
		checkTimeout:             opts.CheckTimeout,
		goProxyEnv:               opts.GoProxyEnv,
		newGenerator:             opts.NewGenerator,
		resolveProtobuf:          opts.ResolveProtobuf,
		initRunner:               opts.InitRunner,
		highbayVersion:           highbayVersion,
		liveState:                newLiveState(opts.Live, cards.dir),
		builderCopyTurn:          make(chan struct{}, 1),
		workingCopyTurn:          make(chan struct{}, 1),
		reportWake:               make(chan struct{}, 1),
		team:                     *opts.Team,
		operationObserver:        opts.OperationObserver,
		openViews:                opts.OpenViews,
	}
	cp.builderSlotTurns[0] = cp.builderCopyTurn
	for slot := 1; slot <= testwriter.MaxParallelBuilders; slot++ {
		cp.builderSlotTurns[slot] = make(chan struct{}, 1)
	}
	if opts.Stopping != nil {
		cp.stopping = opts.Stopping.Done()
	}
	if err := cp.startWithModel(opts.Model); err != nil {
		return nil, errors.Join(err, cp.Close())
	}
	if err := cp.restoreWorkspace(); err != nil {
		return nil, errors.Join(err, cp.Close())
	}
	if err := validateStartupSeparation(cards.dir, runsDir, initStageDir, opts.BuildCacheDir, verifierRuns(verif), protectedDirs...); err != nil {
		return nil, errors.Join(err, cp.Close())
	}
	if opts.Checker != nil {
		if opts.CheckTimeout <= 0 {
			return nil, errors.Join(fmt.Errorf("check timeout must be positive, got %s", opts.CheckTimeout), cp.Close())
		}
		if opts.CheckHelper == nil {
			return nil, errors.Join(errors.New("check operations need Options.CheckHelper when Options.Checker is set: they run in a helper process the composition root binds"), cp.Close())
		}
		cp.checkWorkDir = filepath.Join(cards.dir, checkWorkFolder)
		if err := os.MkdirAll(cp.checkWorkDir, 0o700); err != nil {
			return nil, errors.Join(fmt.Errorf("create check work directory: %w", err), cp.Close())
		}
		// Retry removal of containers that a previous server with this card
		// store could not confirm. A failed retry keeps its directory for
		// Close and the next start, and its span records the failure, so it
		// does not stop this server from starting.
		cp.recoverCheckOperations()
	}
	if err := cp.reconcilePendingBaseGeneration(cp.serverCtx); err != nil {
		return nil, errors.Join(err, cp.Close())
	}
	if err := cp.cards.recoverDesignUpdateInputs(); err != nil {
		_, span := cp.tracer("highbay/controlplane").Start(cp.serverCtx, "highbay.controlplane.recover_design_update_inputs")
		span.RecordError(err)
		span.SetStatus(codes.Error, "recover design update inputs")
		span.End()
	}
	cp.startTeamSupervisor()
	cp.startReportChecker()
	if err := cp.resumeSavedBuildSetup(); err != nil {
		return nil, errors.Join(err, cp.Close())
	}
	cp.editableDesignWorker.Go(cp.watchEditableDesigns)
	cp.resumeFirstUseWork()
	return cp, nil
}

// BeginOperation starts the project owner's observation of an allowed operation.
func (c *ControlPlane) BeginOperation(principal Principal) func() {
	return c.operationObserver(principal)
}

// NewHTTPHandler mounts both the Goa HTTP endpoints and the MCP JSON-RPC
// server (`/mcp`) for svc onto a single HTTP handler protected by auth. The
// HTTP endpoints decode JSON bodies with StrictJSONRequestDecoder; the MCP
// server keeps Goa's decoder for its JSON-RPC envelope, because its generated
// tool codecs already refuse undeclared argument fields.
// auth is required and is supplied by the project credential owner. A request
// sent with GET carries a private mark the diagnostics history uses to leave
// out the user's reads that succeed or are refused. A WebSocket upgrade is
// also sent with GET but is not a read: it opens a terminal stream that can
// type, so it carries no such mark. The terminal route answers only such an
// upgrade from a page loaded from this server's own address, and refuses
// anything else as forbidden before the team owner is asked.
func NewHTTPHandler(svc ObservedService, auth RequestAuthenticator) http.Handler {
	mux := goahttp.NewMuxer()
	endpoints := genhighbay.NewEndpoints(svc)
	recorder := otel.Tracer("highbay/requests")
	var begin operationActivity
	if owner, ok := svc.(*ControlPlane); ok {
		recorder = owner.tracer("highbay/requests")
		begin = owner.beginOperationActivity
	}
	applyOperationPolicy(endpoints, recorder, begin, svc.BeginOperation)
	httpServer := genhighbayhttp.New(
		endpoints,
		mux,
		StrictJSONRequestDecoder,
		goahttp.ResponseEncoder,
		nil,
		nil,
		&terminalUpgrader{upgrader: websocket.Upgrader{CheckOrigin: sameOriginUpgrade, HandshakeTimeout: terminalWriteWait}},
		nil,
	)
	httpServer.AttachRoleTerminal = terminalUpgradeOnly(httpServer.AttachRoleTerminal)
	genhighbayhttp.Mount(mux, httpServer)

	mcpAdapter := genmcpadapter.NewMCPAdapter(endpoints, &genmcpadapter.MCPAdapterOptions{
		ErrorMapper: mapMCPRefusal,
	})
	mcpEndpoints := genmcpadapter.NewEndpoints(mcpAdapter)
	filterMCPDiscovery(mcpEndpoints)
	toolsCall := mcpEndpoints.ToolsCall
	mcpEndpoints.ToolsCall = func(ctx context.Context, req any) (any, error) {
		if observe, ok := ctx.Value(mcpToolObserverKey{}).(func(Principal)); ok {
			ctx = context.WithValue(ctx, mcpToolAdmissionKey{}, observe)
		}
		return toolsCall(ctx, req)
	}
	mcpServer := genmcphighbay.New(
		mcpEndpoints,
		mux,
		goahttp.RequestDecoder,
		goahttp.ResponseEncoder,
		func(ctx context.Context, _ http.ResponseWriter, err error) {
			_, span := recorder.Start(ctx, "highbay.mcp.transport_error")
			defer span.End()
			span.SetAttributes(attribute.String("error.classification", "mcp_transport"))
			span.RecordError(err)
			span.SetStatus(codes.Error, "MCP transport failure")
		},
	)
	genmcphighbay.Mount(mux, mcpServer)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := auth(r)
		if err != nil {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			if encodeErr := goahttp.ResponseEncoder(r.Context(), w).Encode(goahttp.NewErrorResponse(r.Context(), genhighbay.MakeForbidden(errors.New("session or credential is no longer valid; run highbay in the project folder, or ask your coding agent to open Highbay views")))); encodeErr != nil {
				otel.Handle(encodeErr)
			}
			return
		}
		ctx := WithPrincipal(r.Context(), principal)
		if r.Method == http.MethodGet && !websocket.IsWebSocketUpgrade(r) {
			ctx = context.WithValue(ctx, operationReadKey{}, true)
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

// terminalUpgradeOnly guards the terminal stream's route. The generated
// handler upgrades the connection only when the stream is first used, after
// the team owner has consumed the request's ticket and attached the terminal,
// so the upgrader's own origin check would come too late. This refuses,
// before any of that, a request that is not a WebSocket upgrade from the
// server's own page.
func terminalUpgradeOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) && sameOriginUpgrade(r) {
			// The holder receives the connection when the stream upgrades.
			ctx := context.WithValue(r.Context(), terminalConnKey{}, &terminalConn{})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		refusal := genhighbay.MakeForbidden(errors.New("a role's terminal opens only from this project's Highbay page"))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		if err := goahttp.ResponseEncoder(r.Context(), w).Encode(goahttp.NewErrorResponse(r.Context(), refusal)); err != nil {
			otel.Handle(err)
		}
	})
}

// sameOriginUpgrade accepts a WebSocket upgrade only from a page loaded from
// the address the request was sent to. A browser always names the page's
// origin on an upgrade; a request without one is not from the views page.
func sameOriginUpgrade(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && origin.Scheme == "http" && origin.Host != "" && origin.Host == r.Host
}

// GoldenPath returns the Markdown `highbay://golden-path` serves.
func (c *ControlPlane) GoldenPath(_ context.Context) (string, error) {
	return goldenpath.ResourceMarkdown(), nil
}

// ModelDiagramWriting serves Highbay's Model guide to the Architect and Skeptic.
func (c *ControlPlane) ModelDiagramWriting(_ context.Context) (string, error) {
	return goldenpath.ModelDiagramMarkdown(), nil
}

// ProposeChange saves a new Checkpoint 1 (CP1) Change Card from the caller's
// feature request and analysis. It first checks p against the design's rules
// with the generated genhighbay.ValidateProposeChangePayloadValue, so a Go
// caller gets the same structural checks the HTTP and MCP decoders apply
// (required, non-blank and valid UTF-8 text, minimum counts, enums, no null
// list items); invalid UTF-8 matters because a change_id saved as U+FFFD
// could not be found again. It then checks the rule that spans fields (each
// ambiguity's options are distinct), numbers ambiguities
// <change_id>-ambiguity-NN and examples check_NN in list order, records the
// design source and optional Stories (when story_refresh_op_id is given, the
// design/*.go snapshot and evaluated Stories from that succeeded
// refresh_story operation; otherwise design/*.go
// from the bound workspace; else none), and binds the card to the
// authenticated principal. Every proposed card waits in needs_confirmation for the user, including a card without ambiguities. A change_id that
// already has a card is a conflict; a payload that breaks a rule, a blank
// change_id or prompt, an invalid or stale story_refresh_op_id, or an
// unreadable workspace design is unprocessable, and none saves anything.
func (c *ControlPlane) ProposeChange(ctx context.Context, p *genhighbay.ProposeChangePayload) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateProposeChangePayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if strings.TrimSpace(p.ChangeID) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("change_id is required"))
	}
	brief, found, err := c.lookupOwnedBrief(principal.ID, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change; call begin_change for a new request in this session"))
	}
	if err := c.requireProposalAdoption(ctx, brief); err != nil {
		return nil, err
	}
	var snapshot refreshedSnapshot
	if p.StoryRefreshOpID != nil {
		var err error
		snapshot, err = c.adoptStoryRefresh(principal, *p.StoryRefreshOpID)
		if err != nil {
			return nil, err
		}
	} else if err := c.requireRefreshForModule(); err != nil {
		return nil, err
	}

	_, span := c.tracer("highbay/controlplane").Start(
		ctx,
		"highbay.controlplane.propose_change",
		trace.WithAttributes(attribute.String("highbay.change_id", p.ChangeID)),
	)
	defer span.End()

	ambiguities, examples, preserved, err := proposedCardContent(p.ChangeID, p.Analysis, snapshot.systemEval != nil)
	if err != nil {
		span.SetAttributes(attribute.String("highbay.public_summary", cp1RejectedAnalysisSummary(false)))
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid analysis: %w", err))
	}
	status := StatusNeedsConfirmation
	var skepticStatus string
	if snapshot.systemEval != nil {
		if isCompleteStudioDraft(snapshot.systemEval) {
			skepticStatus = skepticStatusPending
		} else {
			skepticStatus = skepticStatusDidNotRun
		}
	}

	card := &genhighbay.ChangeCard{
		EarlierAnswerReviews:    []*genhighbay.EarlierAnswerReview{},
		EarlierExampleReviews:   []*genhighbay.EarlierExampleReview{},
		EarlierPreservedReviews: []*genhighbay.EarlierPreservedReview{},
		QuestionCarries:         []*genhighbay.QuestionCarry{},
		ChangeID:                p.ChangeID,
		Status:                  status,
		Prompt:                  brief.Brief,
		Summary:                 p.Analysis.Summary,
		Ambiguities:             ambiguities,
		Examples:                examples,
		PreservedBehaviors:      preserved,
		Stories:                 storySummaryItemsOrNil(snapshot.stories),
		BasedOn:                 revisionReferences(precedingChangeRevisions(snapshot.revisions, p.ChangeID)),
	}
	if skepticStatus != "" {
		s := skepticStatus
		card.SkepticStatus = &s
		card.SkepticFindings = []*genhighbay.SkepticFinding{}
	}
	design := snapshot.prepared
	if p.StoryRefreshOpID != nil && design.commit == "" {
		design, err = c.cards.prepareDesignCommit(ctx, snapshot.files)
		if err != nil {
			return nil, err
		}
	}
	authored, _ := splitAuthoredAndManifests(snapshot.files)

	var baselineCommit string
	var baselineDesign preparedDesignCommit
	var baselineEval *designeval.SystemEvaluation
	if snapshot.systemEval != nil && snapshot.madeFrom != nil && snapshot.madeFrom.projectCommit() != "" {
		baselineCommit = snapshot.madeFrom.projectCommit()
		var baseErr error
		if snapshot.baseline != nil {
			baselineEval, baselineDesign = snapshot.baseline.evaluation, snapshot.baseline.design
		} else {
			baselineEval, baselineDesign, baseErr = c.evaluateProjectCommitBaseline(ctx, baselineCommit)
		}
		if baseErr != nil {
			span.RecordError(baseErr)
			span.SetStatus(codes.Error, "evaluate baseline commit for cp1 change card")
			return nil, baseErr
		}
	}

	unlockLocks := func() {
		c.mu.Unlock()
		if snapshot.madeFrom != nil {
			c.draftMu.Unlock()
		}
	}
	if snapshot.madeFrom != nil {
		c.draftMu.Lock()
	}
	c.mu.Lock()
	_, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultStorageRead)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "load cp1 change card")
		return nil, err
	}
	if exists {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", "This brief already has a Change Card. Read it with get_change and update it with revise_change."))
		return nil, genhighbay.MakeConflict(fmt.Errorf("change_id %q already exists", p.ChangeID))
	}
	if err := c.checkProposalBrief(brief, snapshot.madeFrom, authored); err != nil {
		unlockLocks()
		return nil, err
	}
	if snapshot.madeFrom != nil {
		if err := c.recordRefreshedSnapshot(span, snapshot); err != nil {
			unlockLocks()
			return nil, err
		}
	}
	designCommit, err := c.cards.anchorDesignCommit(ctx, design)
	if err != nil {
		unlockLocks()
		return nil, err
	}
	baselineDesignCommit, err := c.cards.anchorDesignCommit(ctx, baselineDesign)
	if err != nil {
		unlockLocks()
		return nil, err
	}
	rev, err := computeCanonicalRevisionWithDeps(card, principal.ID, designCommit, snapshot.designDeps)
	if err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultRevision)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "compute cp1 card revision")
		return nil, err
	}
	card.RequestRevision = rev
	var revTargets map[string]map[string]string
	var revOrder []string
	var draftSeq uint64
	var skepticPass savedSkepticPass
	if snapshot.systemEval != nil {
		draftSeq = c.nextDraftSeqLocked()
		if skepticStatus == skepticStatusPending {
			skepticPass.DraftSeq = draftSeq
		}
		if isCompleteStudioDraft(snapshot.systemEval) {
			revTargets = map[string]map[string]string{
				rev: allTargetFingerprints(snapshot.systemEval),
			}
		}
		revOrder = []string{rev}
	}
	if err := c.cards.save(storedChangeCard{
		card:                 card,
		owner:                principal.ID,
		designCommit:         designCommit,
		designDeps:           snapshot.designDeps,
		stories:              snapshot.stories,
		architecture:         snapshot.architecture,
		systemEval:           snapshot.systemEval,
		madeFrom:             snapshot.madeFrom,
		baselineCommit:       baselineCommit,
		baselineDesignCommit: baselineDesignCommit,
		baselineEval:         baselineEval,
		skepticStatus:        skepticStatus,
		skepticPass:          skepticPass,
		revisionTargets:      revTargets,
		revisionOrder:        revOrder,
		draftSeq:             draftSeq,
	}); err != nil {
		unlockLocks()
		span.SetAttributes(attribute.String("highbay.public_summary", cp1SafeFaultSummary(false, cp1FaultStorageSave)))
		span.RecordError(err)
		span.SetStatus(codes.Error, "save cp1 change card")
		return nil, err
	}
	c.suppressDraftDropNote(snapshot.madeFrom)
	unlockLocks()
	span.SetAttributes(attribute.String("highbay.public_summary", fmt.Sprintf("Proposed Change Card (%s).", status)))
	if updated, ok := c.triggerSkepticIfReady(ctx, principal.ID, p.ChangeID); ok {
		return updated, nil
	}
	return card, nil
}

// Close shuts the control plane down. It first refuses new live targets,
// then stops the live target, then cancels the design evaluations in
// progress, waits for them, and removes their build workspace, and finally
// releases the card store's lock so another process can use the directory.
// Local tracing stays active through owned work and cleanup; its
// file then closes, and later spans are discarded. The host flushes its other
// exporters afterward.
// It always attempts the evaluator cleanup, and joins its error with
// any other. If the live target cannot be confirmed stopped, the cards
// directory stays locked on this and every later call,
// because the target's processes may still use its files. Card cleanup waits for a
// card read or save in progress; requests that reach the cards afterwards,
// such as one still waiting on a promotion target, fail without
// writing. A later call returns the same evaluator result and, if the live
// target could not be stopped, the same failure; the card store's lock
// is released only once.
func (c *ControlPlane) Close() error {
	c.cancelServer()
	c.teamWorker.Wait()
	c.editableDesignWorker.Wait()
	teamErr := c.team.Service.Close()
	c.reportWorker.Wait()
	// Wait out any check admission in progress: an operation admitted under
	// workspaceMu before this point is already registered, and every later
	// one sees the server context ended and is refused (see
	// admitCheckOperation).
	c.workspaceMu.Lock()
	c.workspaceMu.Unlock()
	c.work.wait(buildStartWork)
	// Running checks see the server context end, remove their containers
	// and return; then any container still unconfirmed gets one more try.
	c.work.wait(checkWork)
	checkErr := c.recoverCheckOperations()
	c.closeStoryRefreshes()
	liveErr := c.closeLive()
	evalErr := c.evaluator.Close()
	if liveErr != nil || teamErr != nil {
		return errors.Join(evalErr, checkErr, fmt.Errorf("stop project processes; cards directory %s stays locked: %w", c.cards.dir, errors.Join(liveErr, teamErr)))
	}
	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return errors.Join(evalErr, checkErr, c.traces.Close(), c.cards.close())
}

// GetChange returns the owner's current card and any waiting proposal, with
// the last landed revision and its recorded approval when available. That past
// decision is separate from the current approval checked by currentCard.
// The owning user also receives Design updates. An unknown or unowned card
// fails the read. Nothing is saved.
func (c *ControlPlane) GetChange(ctx context.Context, p *genhighbay.GetChangePayload) (*genhighbay.ChangeCard, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.RLock()
	record, err := c.ownedCard(principal, p.ChangeID)
	var builds projectBuilds
	if err == nil {
		builds, err = c.cards.loadProjectBuilds()
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	result, err := c.changeResult(ctx, record)
	if err != nil {
		return nil, err
	}
	result.LastMerge = builds.mergedAgreements()[p.ChangeID].change(record)
	result.LandedApproval = record.landedApproval(result.LastMerge)
	if principal.Kind == CallerUser {
		result.DesignUpdates = record.designUpdateView()
	}
	return result, nil
}

// PreviewArchitecture returns the evaluated architecture saved with the
// revision the caller names: the revision in force, confirmed or awaiting
// confirmation, or the revision proposed beside a confirmed card. The user
// reads it before agreeing, because agreeing queues the change to build. It
// reads no workspace and runs no evaluation, so a later draft or project edit
// cannot change a saved revision's preview, and a digest that names neither
// saved revision, such as a proposal another proposal replaced, is refused
// with conflict. Older cards without architecture must adopt a succeeded
// refresh first.
func (c *ControlPlane) PreviewArchitecture(ctx context.Context, p *genhighbay.PreviewArchitecturePayload) (*genhighbay.ArchitecturePreviewResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if p == nil || strings.TrimSpace(p.ChangeID) == "" || strings.TrimSpace(p.RequestRevision) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("change_id and request_revision are required"))
	}

	c.mu.RLock()
	record, exists, err := c.cards.load(p.ChangeID)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	var architecture *savedArchitecture
	switch {
	case record.card.RequestRevision == p.RequestRevision:
		architecture = record.architecture
	case record.proposed != nil && record.proposed.card.RequestRevision == p.RequestRevision:
		architecture = record.proposed.architecture
	default:
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"request_revision %q of %q is neither the revision in force nor the proposed revision; read the change again with get_change",
			p.RequestRevision, p.ChangeID,
		))
	}

	if architecture == nil {
		if principal.Kind == CallerUser {
			return nil, genhighbay.MakeUnprocessable(errors.New("no architecture to show yet; ask the Architect to refresh the Story and update this plan"))
		}
		return nil, genhighbay.MakeUnprocessable(errors.New("no architecture to show; call refresh_story, then revise_change with its op_id"))
	}
	evaluated := designeval.Result{
		SystemName: architecture.SystemName, Containers: architecture.Containers,
		Edges: architecture.Edges, AgentPolicies: architecture.AgentPolicies,
		Tools: architecture.Tools,
	}
	if evaluated.SystemName == "" || len(evaluated.Containers) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("design must declare at least one Goa API or Service container"))
	}
	for _, pol := range evaluated.AgentPolicies {
		if pol.MaxExecutionSeconds <= 0 || pol.MaxToolCalls <= 0 {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("agent %q must declare positive TimeBudget and DefaultCaps(MaxToolCalls) in RunPolicy", pol.AgentID))
		}
	}

	designDigest := architecture.DesignDigest
	banner := evaluated.Summary()

	return &genhighbay.ArchitecturePreviewResult{
		ChangeID:        p.ChangeID,
		RequestRevision: p.RequestRevision,
		DesignDigest:    designDigest,
		SystemName:      evaluated.SystemName,
		Containers:      evaluated.Containers,
		Edges:           evaluated.Edges,
		AgentPolicies:   evaluated.AgentPolicies,
		Tools:           evaluated.Tools,
		Banner:          banner,
	}, nil
}

// DraftOverride replaces a prompt template on the live target Highbay started
// and returns the accepted version. A caller without a running target receives
// no_live_target, with the step to start one.
func (c *ControlPlane) DraftOverride(ctx context.Context, p *genhighbay.DraftOverridePayload) (*genhighbay.DraftOverrideResult, error) {
	if _, ok := PrincipalFromContext(ctx); !ok {
		return nil, errors.New("authenticated principal is required")
	}
	serviceKey := ""
	if p.ServiceKey != nil {
		serviceKey = strings.TrimSpace(*p.ServiceKey)
	}
	lt, err := c.boundLive()
	if err != nil {
		return nil, err
	}
	return c.draftLive(ctx, lt, serviceKey, strings.TrimSpace(p.PromptID), p.NewContent)
}

// Diff compares two Goa design sources and go.mod snapshots and returns the
// structural diff without emitting a blanket compatibility verdict.
func (c *ControlPlane) Diff(ctx context.Context, p *genhighbay.DiffPayload) (*genhighbay.DiffResult, error) {
	if p == nil {
		return nil, errors.New("diff payload is required")
	}
	rep, err := diff.Compare(ctx, c.evaluator,
		designeval.ModuleSnapshot{Files: p.Old.Files}, designeval.ModuleSnapshot{Files: p.New.Files})
	if err != nil {
		return nil, err
	}
	return &genhighbay.DiffResult{
		HasChanges:           rep.HasChanges,
		AddedDeclarations:    rep.AddedDeclarations,
		RemovedDeclarations:  rep.RemovedDeclarations,
		ModifiedDeclarations: rep.ModifiedDeclarations,
		VersionDeltas:        rep.VersionDeltas,
		Summary:              rep.Summary,
	}, nil
}

// StrictJSONRequestDecoder is the request body decoder of every HTTP route
// NewHTTPHandler mounts. It returns goahttp.RequestDecoder's decoder for r's
// Content-Type and, when that is a JSON decoder (application/json, or no
// Content-Type), makes it refuse object fields the route's design does not
// declare, at any depth. The generated route decoder reports such a body as a
// decode_payload error, HTTP 400, naming the field; for example a
// propose_change analysis carrying a caller-chosen ambiguity "id". Bodies in
// other formats Goa accepts (XML, gob, text) decode exactly as before.
func StrictJSONRequestDecoder(r *http.Request) goahttp.Decoder {
	dec := goahttp.RequestDecoder(r)
	if jsonDec, ok := dec.(*json.Decoder); ok {
		jsonDec.DisallowUnknownFields()
	}
	return dec
}

// computeCanonicalRevision computes a collision-free SHA-256 hex digest over
// the canonical JSON encoding of the ChangeCard, its owner principal, and
// its inspected design source without transitive DesignDeps.
func computeCanonicalRevision(card *genhighbay.ChangeCard, owner, designCommit string) (string, error) {
	return computeCanonicalRevisionWithDeps(card, owner, designCommit, nil)
}

// computeCanonicalRevisionWithDeps computes a collision-free SHA-256 hex digest
// over the canonical JSON encoding of card, owner, designCommit, and (when
// non-empty) key-sorted transitive DesignDeps.
func computeCanonicalRevisionWithDeps(
	card *genhighbay.ChangeCard,
	owner, designCommit string,
	designDeps map[string]string,
) (string, error) {
	keys := make([]string, 0, len(card.Answers))
	for k := range card.Answers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	answers := make([]canonicalAnswerPair, 0, len(keys))
	for _, k := range keys {
		answers = append(answers, canonicalAnswerPair{
			ID:     k,
			Answer: card.Answers[k],
		})
	}
	var deps []canonicalDepPair
	if len(designDeps) > 0 {
		depKeys := make([]string, 0, len(designDeps))
		for k := range designDeps {
			depKeys = append(depKeys, k)
		}
		slices.Sort(depKeys)
		deps = make([]canonicalDepPair, 0, len(depKeys))
		for _, k := range depKeys {
			deps = append(deps, canonicalDepPair{
				Module: k,
				Digest: designDeps[k],
			})
		}
	}
	var confirmedBy string
	if card.ConfirmedBy != nil {
		confirmedBy = *card.ConfirmedBy
	}
	payload := canonicalCardRevision{
		QuestionCarries:    card.QuestionCarries,
		ChangeID:           card.ChangeID,
		Owner:              owner,
		Status:             card.Status,
		Prompt:             card.Prompt,
		DesignCommit:       designCommit,
		DesignDeps:         deps,
		BasedOn:            changeRevisions(card.BasedOn),
		Stories:            canonicalStorySummariesFromItems(card.Stories),
		Summary:            card.Summary,
		Ambiguities:        card.Ambiguities,
		Answers:            answers,
		Examples:           card.Examples,
		PreservedBehaviors: card.PreservedBehaviors,
		ConfirmedBy:        confirmedBy,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical change card revision: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
