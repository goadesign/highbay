// Package designeval evaluates Go/Goa/Goa-AI/Model/Story design sources by compiling a
// standalone evaluator binary and running it with verify/candidate.Run, each
// command in its own process group. The design's code, its init functions and
// the generators it loads, runs as an ordinary process with the user's file
// and network access. Registered generators return source bytes; the evaluator
// hashes those bytes and reads Goa-AI's existing tool catalogs. Protobuf
// comparisons include Goa's .proto sources, without invoking protoc or
// claiming that generated source equality proves runtime compatibility.
package designeval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/goadesign/highbay"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
	"github.com/goadesign/highbay/verify/candidate"
	"golang.org/x/mod/modfile"
)

type (
	// ModuleSnapshot carries the selected main-module files and provides access
	// to any local replacement named by go.mod. The source is only needed if
	// a replacement points to a directory.
	ModuleSnapshot struct {
		Files  map[string]string
		Source ModuleSource
		// Embedded is the captured authored source when the draft or agreed
		// tree differs from the module providing its replacement packages.
		Embedded ModuleSource
	}

	// programOutput identifies files and the exact Go module used by the
	// compiler. Collection runs before the staging directories are removed.
	programOutput struct {
		stateDir  string
		targetDir string
		// packageStage can extend the staged module for external client mocks.
		packageStage *projectPackageStage
		// targetFiles identifies the root packages already staged for generation.
		targetFiles map[string]string
		// moduleEnv allows Go to resolve SDK imports after generation using
		// the same operator settings as the initial design dependency load.
		moduleEnv []string
	}

	// preparedProgram owns the staged inputs and current phase while the
	// resolved harness is available. withPreparedHarness removes its files
	// unless a child process still needs them.
	preparedProgram struct {
		// tmpDir owns the staged build, logs, and generated output.
		tmpDir string
		// buildDir and targetDir are the harness module and its staged project.
		buildDir  string
		targetDir string
		// workDir and buildCacheDir belong to the evaluator and may be shared.
		workDir       string
		buildCacheDir string
		// packageStage can load further inputs for generated client mocks.
		packageStage *projectPackageStage
		// toolchain identifies the Go installation and resolved module cache.
		toolchain toolchainEnv
		// modelPlugin records whether the harness loads the legacy Model plugin.
		modelPlugin bool
		// phase identifies the operation to report if preparation or use fails.
		phase string
	}

	// programExecution supplies a harness's arguments and execution requirements.
	programExecution struct {
		// designDir is the module-relative package the harness imports.
		designDir string
		// args names the compiler's operation and its result files in stateDir.
		args func(stateDir string) []string
		// isGeneration enables generation arguments, environment, and protobuf negotiation.
		isGeneration bool
		// requireSystemMatrix checks Studio's dependency requirements before compilation.
		requireSystemMatrix bool
		// resolveProtobuf supplies the pinned native tools only when generation needs them.
		resolveProtobuf func(context.Context) (string, error)
		// suiteBase is the frozen contract staged beside a separate eval module.
		suiteBase *ContractFilesClosure
		// progress, when set, receives each SystemStep the program enters.
		progress func(SystemStep)
	}

	// Result holds the canonical declarations, C4 topology, agent policies,
	// tool contracts, and domain Stories extracted from an evaluated design.
	Result struct {
		// SystemName is the evaluated API name, Model system name, or primary service name.
		SystemName string `json:"system_name"`
		// Declarations contains generated source digests under Generated:<path>
		// and domain, Model, and agent-policy declaration records under scoped names.
		Declarations map[string]string `json:"declarations"`
		// Containers lists the C4 containers derived from evaluated Services, Agents, Toolsets, and Model containers.
		Containers []*genhighbay.C4Container `json:"containers"`
		// Edges lists the validated directed contract edges between C4 containers.
		Edges []*genhighbay.C4Edge `json:"edges"`
		// AgentPolicies lists the evaluated Goa-AI RunPolicy settings per agent.
		AgentPolicies []*genhighbay.AgentPolicy `json:"agent_policies"`
		// Tools lists the public tools selected by each agent, with compiled input
		// choices; it does not claim which binding the application installs.
		Tools []*genhighbay.ToolContract `json:"tools"`
		// Stories lists the domain Stories declared by the design, in declaration order.
		Stories []StorySummary `json:"stories,omitempty"`
	}

	// evaluatedDesign carries the compiler's core records and the viewer's Model
	// document when evaluating the full Studio contract.
	evaluatedDesign struct {
		Result
		// ModelJSON is the Model serialization itself, with no Highbay envelope.
		ModelJSON json.RawMessage `json:"model_json,omitempty"`
		// ModelDiagnostics describes bindings Highbay could not reconcile.
		ModelDiagnostics map[string]string `json:"model_diagnostics,omitempty"`
		// StoryLayer captures causal Story declarations and Pulse contract names.
		StoryLayer evaluatedStoryLayer `json:"story_layer"`
		// Services contains the declared transports and their mounted operations.
		Services []evaluatedService `json:"services"`
		// PackageOwnership is the plan observed by an authorized proposal evaluation.
		PackageOwnership map[string]importguard.ServicePackageOwnership `json:"package_ownership,omitempty"`
		// PackageOwnershipError identifies a failed proposal package plan.
		PackageOwnershipError string `json:"package_ownership_error,omitempty"`
	}

	// evaluatedService holds the Goa and MCP declaration data used to bind a
	// Studio service to C4, without relying on generated filenames or routes.
	evaluatedService struct {
		// ServiceKey is the authored Goa service name used for Model binding.
		ServiceKey string
		// ContractImport is the Goa package selected for the service contract.
		ContractImport string
		// AgentImports are generated agent roots for a service with no Goa methods.
		AgentImports []string
		// Title and Description are displayed before a Model container is bound.
		Title       string
		Description *string
		// Transports lists the installed protocol declarations.
		Transports []string
		// Methods lists the operations exposed by those protocols.
		Methods []evaluatedMethod
		// Types lists named Goa values used by the service contract.
		Types []*genhighbay.StudioContractType
		// MethodKeys includes unmounted Goa methods for structural comparison.
		MethodKeys []string
	}

	// evaluatedMethod identifies the Go method behind a possibly renamed MCP
	// operation so structural changes use the owning method's signature.
	evaluatedMethod struct {
		genhighbay.StudioMethod
		// GoaMethod names the declaration behind the displayed operation.
		GoaMethod string
		// HTTPClientBlocker explains which mounted contract the C4 wrapper cannot call.
		HTTPClientBlocker string
	}

	// evaluatedStoryLayer carries the evaluated Story and Pulse rows. Empty
	// slices represent a system without declarations for that layer.
	evaluatedStoryLayer struct {
		// Areas identifies the Story's business responsibilities in source order.
		Areas []*genhighbay.StudioArea
		// Flows preserves the steps, alternatives, examples, and decisions of each Story.
		Flows []evaluatedStoryFlow
		// PulseStreams enumerates the event topics declared in the design.
		PulseStreams []*genhighbay.StudioPulseStream
		// PulsePools enumerates the worker-pool jobs declared in the design.
		PulsePools []*genhighbay.StudioPulsePool
	}

	// evaluatedStoryFlow carries the compiler's step tool declarations until
	// cross-layer validation. The Studio flow is the shape saved in a proposal.
	evaluatedStoryFlow struct {
		*genhighbay.StudioFlow
		ToolsByStep map[string][]string
	}

	// StorySummary describes one evaluated domain Story in declaration order.
	StorySummary struct {
		// Name is the human-facing Story title.
		Name string `json:"name"`
		// Description is the optional longer explanation of the Story.
		Description string `json:"description,omitempty"`
		// Actors lists the domain roles declared in the Story, in declaration order.
		Actors []StoryActor `json:"actors,omitempty"`
		// Flows lists the timeline paths declared in the Story, in declaration order.
		Flows []StoryFlow `json:"flows,omitempty"`
	}

	// StoryActor describes one domain role declared in a Story.
	StoryActor struct {
		// Key is the raw Story-scoped actor key.
		Key string `json:"key"`
		// Title is the human-facing actor label.
		Title string `json:"title"`
		// Description is the optional longer explanation of the actor role.
		Description string `json:"description,omitempty"`
	}

	// StoryFlow describes one ordered timeline path through a Story.
	StoryFlow struct {
		// Key is the raw Story-scoped flow key.
		Key string `json:"key"`
		// Title is the human-facing flow title.
		Title string `json:"title"`
		// Description is the optional longer explanation of the flow.
		Description string `json:"description,omitempty"`
		// Complete reports whether the trigger reaches every step and the main
		// path and each branch have an outcome.
		Complete bool `json:"complete"`
		// Steps lists the starting, intermediate, and outcome steps in declaration order.
		Steps []StoryStep `json:"steps,omitempty"`
		// Questions stays readable because e6748c06 cards include it in
		// request_revision. It remains part of the saved identity after
		// one-step conversions expire.
		Questions []StoryQuestion `json:"questions,omitempty"`
		// ExampleIDs names the Examples supplied by the evaluated Studio flow.
		ExampleIDs []string `json:"example_ids,omitempty"`
		// DecisionKeys names the Decisions anchored to this flow, in declaration
		// order. It is empty outside Studio flows.
		DecisionKeys []string `json:"decision_keys,omitempty"`
	}

	// StoryStep describes one starting event, intermediate action, or outcome in a flow.
	StoryStep struct {
		// Key is the raw flow-scoped step key.
		Key string `json:"key"`
		// ActorKey is the Story-scoped key of the actor performing or observing the step.
		ActorKey string `json:"actor_key"`
		// Summary is the step's timeline sticky-note sentence.
		Summary string `json:"summary"`
		// Description is the optional longer explanation of the step.
		Description string `json:"description,omitempty"`
		// Kind is "start", "step", or "outcome".
		Kind string `json:"kind"`
		// Questions stays readable because e6748c06 cards include it in
		// request_revision. It remains part of the saved identity after
		// one-step conversions expire.
		Questions []StoryQuestion `json:"questions,omitempty"`
	}

	// StoryQuestion is the question data included in the previous build's
	// saved Story summaries and change revision hashes.
	StoryQuestion struct {
		// Key is the raw flow-scoped question key.
		Key string `json:"key"`
		// Prompt is the human-facing question text.
		Prompt string `json:"prompt"`
		// Description is the optional longer context for the question.
		Description string `json:"description,omitempty"`
		// Options lists suggested choices in declaration order.
		Options []string `json:"options,omitempty"`
	}

	// StoryScenario describes one complete Story flow mapped to an evaluation
	// scenario and hook method.
	StoryScenario struct {
		// Story is the human-facing Story name that owns the flow.
		Story string `json:"story"`
		// Key is the raw Story-scoped flow key.
		Key string `json:"key"`
		// Scenario is the lower_snake_case scenario name added to the suite.
		Scenario string `json:"scenario"`
		// Hook is the Go-exported hook method name generated on the suite's Hooks interface.
		Hook string `json:"hook"`
		// ExampleIDs lists the flow-level Example keys declared on this flow, if any.
		ExampleIDs []string `json:"example_ids,omitempty"`
		// QuestionIDs lists the Decision keys anchored to this flow, if any. They
		// are coverage candidates only after intersecting with confirmed answers.
		QuestionIDs []string `json:"question_ids,omitempty"`
	}

	// StoryDraft identifies one incomplete Story flow excluded from scenario
	// generation.
	StoryDraft struct {
		// Story is the human-facing Story name that owns the flow.
		Story string `json:"story"`
		// Key is the raw Story-scoped flow key.
		Key string `json:"key"`
	}

	// harnessProgram returns the main package files by name for the target's
	// loaded module set, with {{DESIGN_IMPORT}} and {{GEN_IMPORT}} placeholders.
	harnessProgram func(loaded designLoad) (map[string]string, error)

	// Evaluator evaluates design snapshots for one owner, such as a
	// ControlPlane or one `highbay preview` or `highbay diff` command. Its
	// evaluations share one private build workspace for compiler scratch. By
	// default the package cache lives there too; NewEvaluatorWithCache instead
	// selects retained storage supplied by the owner. The first admitted call
	// creates the workspace; construction creates nothing. Close removes the
	// workspace while preserving a supplied cache. Evaluate may be called
	// concurrently. After Close, Evaluate fails and creates nothing. The owner
	// must call Close; an unclosed Evaluator leaves its workspace behind.
	Evaluator struct {
		// ctx ends when Close starts; every admitted evaluation runs under it
		// and under its caller's context.
		ctx context.Context
		// cancel ends ctx.
		cancel context.CancelFunc
		// closeResult runs the cleanup once and returns its result to every
		// Close call.
		closeResult func() error
		// active counts admitted evaluations that have not finished their own
		// cleanup. Add is called only under mu while closed is false.
		active sync.WaitGroup
		// mu guards workDir, closed and unsafe. It is never held across a
		// command, a build or a wait.
		mu sync.Mutex
		// workDir is the shared build workspace, empty until first use.
		workDir string
		// buildCacheDir is an explicitly supplied compiler cache, or empty when
		// the evaluator owns a private cache inside workDir. Close never removes
		// an explicitly supplied cache.
		buildCacheDir string
		// protobufResolver is supplied by the host and used only for a gRPC generator.
		protobufResolver func(context.Context) (string, error)
		// tempParentDir is the owner's temporary storage parent; empty uses
		// the host default for embedded callers without a workspace.
		tempParentDir string
		// closed is set when Close starts; later evaluations are refused.
		closed bool
		// unsafe is set, and never cleared, once an evaluation's processes
		// could not be confirmed stopped: they may still use workDir, so Close
		// keeps it.
		unsafe bool
	}

	// toolchainEnv holds the Go toolchain root and module cache one
	// evaluation resolves and uses for both module resolution and the build.
	toolchainEnv struct {
		// goroot is the resolved Go toolchain root.
		goroot string
		// modCache is the read-only Go module cache directory.
		// Dependency preparation may create it; before a build it is resolved
		// to its physical directory, the spelling the build and its diagnostics use.
		modCache string
	}

	// generatedFile is one entry of the generation program's sources.json.
	generatedFile struct {
		// Path is the module-relative, slash-separated path.
		Path string `json:"path"`
		// Bytes is the file's content.
		Bytes []byte `json:"bytes"`
	}
)

// groupStopGrace bounds how long a canceled build or design program gets to
// exit after it is killed, and how long its process group may take to empty.
const groupStopGrace = 10 * time.Second

// protobufRequiredExit asks the parent to resolve the pinned compiler and
// plugins. Only the generation program uses this exit to request a retry.
const protobufRequiredExit = 78

// errEvaluatorClosed is the cause of an evaluation canceled by Close, and
// the error Evaluate returns after Close.
var errEvaluatorClosed = errors.New("design evaluator is closed")

// NewEvaluator returns an Evaluator. It runs no command and creates no file.
func NewEvaluator() *Evaluator {
	return NewEvaluatorInDir("")
}

// NewEvaluatorInDir returns an evaluator whose compiler workspace and
// evaluation directories are created under tempParentDir, never the process's
// TMPDIR. Filesystem hosts pass a parent outside their builder's write grant
// with read, write, and search permission for allocation and cleanup.
// An empty parent preserves NewEvaluator's host-default behavior. Construction
// creates nothing; the first operation creates the parent if needed, and Close
// removes only this evaluator's temporary directories, keeping them when an
// evaluation's processes may still use them.
func NewEvaluatorInDir(tempParentDir string) *Evaluator {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Evaluator{ctx: ctx, cancel: cancel, tempParentDir: tempParentDir}
	e.closeResult = sync.OnceValue(e.close)
	return e
}

// NewEvaluatorWithCache returns an evaluator with temporary files under
// tempParentDir and a separate, owner-retained Go package cache. The cache
// must be an absolute path outside the evaluator's temporary files and its
// callers' source folders. The owner supplies trusted compiler storage on a
// local filesystem; it may be shared by concurrent builds. Construction creates
// no files, and Close removes only this evaluator's scratch, never the cache.
// An empty or unresolved cache path is rejected before any evaluation starts.
func NewEvaluatorWithCache(tempParentDir, buildCacheDir string) (*Evaluator, error) {
	if !filepath.IsAbs(buildCacheDir) {
		return nil, errors.New("design compiler build cache directory must be absolute")
	}
	cache, err := abspath.EvalMissing(buildCacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolve design compiler build cache directory: %w", err)
	}
	e := NewEvaluatorInDir(tempParentDir)
	e.buildCacheDir = cache
	return e, nil
}

// Evaluate evaluates the Goa/Goa-AI/Model/Story design in a module snapshot
// and returns its declarations, C4 topology, agent policies, tool contracts,
// and domain Stories. It runs until it finishes, ctx ends, or Close is called,
// and fails at once after Close.
//
// files is the module's exact content keyed by module-relative path (see
// validateSnapshot). The snapshot is staged byte for byte; no host path it
// names is read. Its dependencies are resolved only from its go.mod and
// go.sum, and evaluation fails rather than use different versions (see
// prepareHarnessModule). The evaluator program is then compiled with
// candidate.BuildModule, offline, and run with candidate.Run, each in its own
// process group. The design's code runs as an ordinary process with the
// user's file and network access.
func (e *Evaluator) Evaluate(ctx context.Context, snapshot ModuleSnapshot) (Result, error) {
	var res Result
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var err error
		res, err = evaluate(ctx, snapshot, workDir, e.buildCacheDir)
		return err
	})
	return res, err
}

// SetProtobufResolver installs the host's pinned-tool resolver. The owner
// calls it during construction, before sharing the evaluator with callers.
func (e *Evaluator) SetProtobufResolver(resolve func(context.Context) (string, error)) {
	e.protobufResolver = resolve
}

// Close cancels the evaluations in progress, waits until each has released
// its files, and removes the shared workspace. If any evaluation's build
// processes could not be confirmed stopped, it keeps the workspace and its
// error names it. Every call, including concurrent ones, returns the result
// of that one cleanup once it has finished.
func (e *Evaluator) Close() error {
	return e.closeResult()
}

// Summary returns a one-line count of what r declares, such as
// `"incidents": 3 container(s), 2 boundary edge(s), 1 agent policy(s), 4 tool contract(s)`.
// The system name is Go-quoted, so the line stays a single line whatever the
// design names its system. `highbay preview` prints it to stderr, and
// preview_architecture returns it as its banner.
func (r Result) Summary() string {
	return fmt.Sprintf(
		"%q: %d container(s), %d boundary edge(s), %d agent policy(s), %d tool contract(s)",
		r.SystemName, len(r.Containers), len(r.Edges), len(r.AgentPolicies), len(r.Tools),
	)
}

// readSources reads the generation program's sources.json from stateDir. The
// program is untrusted, so the file is opened through a root confined to
// stateDir, must be a regular file, and is decoded strictly: unknown fields,
// trailing data, and repeated paths are errors.
func readSources(stateDir string) (_ map[string][]byte, err error) {
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, fmt.Errorf("open generation output: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	info, err := root.Lstat("sources.json")
	if err != nil {
		return nil, fmt.Errorf("read generation output: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("generation output sources.json is not a regular file (%s)", info.Mode().Type())
	}
	f, err := root.Open("sources.json")
	if err != nil {
		return nil, fmt.Errorf("read generation output: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var listed []generatedFile
	if err := dec.Decode(&listed); err != nil {
		return nil, fmt.Errorf("decode generation output: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode generation output: unexpected data after the file list")
	}
	out := make(map[string][]byte, len(listed))
	for _, g := range listed {
		if _, dup := out[g.Path]; dup {
			return nil, fmt.Errorf("decode generation output: %s is listed twice", g.Path)
		}
		out[g.Path] = g.Bytes
	}
	return out, nil
}

// evaluate runs one evaluation in a temporary directory of its own, with
// workDir as the build's TMPDIR and buildCacheDir as its package cache.
func evaluate(
	ctx context.Context, snapshot ModuleSnapshot, workDir, buildCacheDir string,
) (Result, error) {
	execution := programExecution{designDir: repoclass.StandardDesignDir}
	res, _, err := evaluateSnapshot(ctx, snapshot, workDir, buildCacheDir, execution,
		func(loaded designLoad) (map[string]string, error) { return evaluateProgram(loaded, false), nil },
	)
	return res.Result, err
}

// evaluateSnapshot runs the selected evaluator and returns the design and its
// pinned dependencies. The program execution owns matrix checks and progress.
func evaluateSnapshot(
	ctx context.Context, snapshot ModuleSnapshot, workDir, buildCacheDir string,
	execution programExecution, program harnessProgram,
) (evaluatedDesign, map[string]string, error) {
	var res evaluatedDesign
	execution.args = func(stateDir string) []string {
		return []string{"-out", filepath.Join(stateDir, "evaluated.json")}
	}
	deps, err := runProgram(ctx, snapshot, workDir, buildCacheDir, program, execution,
		func(output programOutput) error {
			rawJSON, err := os.ReadFile(filepath.Join(output.stateDir, "evaluated.json"))
			if err != nil {
				return fmt.Errorf("read evaluated design output: %w", err)
			}
			if err := json.Unmarshal(rawJSON, &res); err != nil {
				return fmt.Errorf("decode evaluated Goa design: %w", err)
			}
			return nil
		})
	return res, deps, err
}

// runProgram prepares the resolved harness, compiles and runs it, and
// collects its output. It returns the identities of its design dependencies.
func runProgram(
	ctx context.Context, snapshot ModuleSnapshot, workDir, buildCacheDir string,
	program harnessProgram, execution programExecution, collect func(programOutput) error,
) (map[string]string, error) {
	return withPreparedHarness(ctx, snapshot, workDir, buildCacheDir, program, execution,
		func(run *preparedProgram) error {
			return run.execute(ctx, snapshot.Files, execution, collect)
		},
	)
}

// withPreparedHarness stages the selected files and resolves the harness
// module with the target's dependency versions. It owns scratch and reports
// the phase of any error from preparation, use, or cleanup. The caller can
// use the resolved dependencies without compiling or running the harness.
func withPreparedHarness(
	ctx context.Context, snapshot ModuleSnapshot, workDir, buildCacheDir string,
	program harnessProgram, execution programExecution, use func(*preparedProgram) error,
) (_ map[string]string, err error) {
	files := snapshot.Files
	if buildCacheDir == "" {
		buildCacheDir = filepath.Join(workDir, "gocache")
	}
	prepared := preparedProgram{phase: phaseCheckFiles}
	defer func() {
		if err != nil {
			err = &phaseError{phase: prepared.phase, err: err}
		}
	}()
	input := harnessTarget{moduleDir: "target", designDir: execution.designDir}
	var parent *modfile.File
	var packageStage *projectPackageStage
	if execution.suiteBase != nil {
		var err error
		parent, err = validateSuiteClosure(*execution.suiteBase)
		if err != nil {
			return nil, &snapshotValidationError{err: err}
		}
		input.suiteParent = parent.Module.Mod.Path
		input.suiteParentEntry = cmp.Or(execution.suiteBase.EntryDir, repoclass.StandardDesignDir)
		input.agreedDeps = execution.suiteBase.DesignDeps
		input.contractPatterns = authoredDesignPatterns(execution.suiteBase.Files, input.suiteParent, input.suiteParentEntry)
		input.moduleDir = filepath.Join("target", gomod.TestModuleDir)
	} else {
		input.contractPatterns = authoredDesignPatterns(files, ".", input.designDir)
	}
	target, err := validateModuleSnapshot(files, parent, input.designDir)
	if err != nil {
		return nil, &snapshotValidationError{err: err}
	}
	input.module = target
	prepared.phase = "preparing the design compiler"
	evalMod, err := evaluatorGoMod()
	if err != nil {
		return nil, err
	}
	tc, err := resolveToolchainEnv(ctx)
	if err != nil {
		return nil, err
	}

	prepared.phase = "preparing the temporary compiler files"
	tmpDir, err := os.MkdirTemp(filepath.Dir(workDir), "highbay-designeval-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	storeDir := filepath.Join(tmpDir, "store")
	defer func() {
		operationErr := err
		err = releaseTemp(tmpDir, storeDir, err)
		if operationErr == nil && err != nil {
			prepared.phase = "removing the temporary compiler files"
		}
	}()

	buildDir := filepath.Join(tmpDir, "build")
	logDir := filepath.Join(tmpDir, "logs")
	for _, d := range []string{buildDir, storeDir, logDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("mkdir %q: %w", d, err)
		}
	}
	if execution.suiteBase != nil {
		baseDir := filepath.Join(buildDir, "target")
		if err := stageSnapshot(baseDir, execution.suiteBase.Manifests); err != nil {
			return nil, err
		}
		if err := stageSnapshot(baseDir, execution.suiteBase.Files); err != nil {
			return nil, err
		}
		embedded := execution.suiteBase.Embedded
		if embedded == nil {
			embedded = execution.suiteBase.Source
		}
		if err := stageRootEmbeddedFiles(ctx, baseDir, execution.suiteBase.Files,
			embedded, input.suiteParentEntry); err != nil {
			return nil, err
		}
		packageStage, err = stagePackageInputs(ctx, baseDir, parent, execution.suiteBase.Source,
			execution.suiteBase.Files, authoredDesignPatterns(execution.suiteBase.Files, ".", input.suiteParentEntry))
		if err != nil {
			return nil, err
		}
	}
	targetDir := filepath.Join(buildDir, input.moduleDir)
	if err := stageSnapshot(targetDir, files); err != nil {
		return nil, err
	}
	if parent == nil {
		embedded := snapshot.Embedded
		if embedded == nil {
			embedded = snapshot.Source
		}
		if err := stageRootEmbeddedFiles(ctx, targetDir, files, embedded, input.designDir); err != nil {
			return nil, err
		}
		packageStage, err = stagePackageInputs(ctx, targetDir, target, snapshot.Source,
			files, input.contractPatterns)
		if err != nil {
			return nil, err
		}
	}
	input.packageStage = packageStage
	gocmd := goCommand{bin: filepath.Join(tc.goroot, "bin", "go"), modCache: tc.modCache}
	prepared.phase = phaseLoadModules
	execution.enter(SystemStepCompiling)
	harness, err := prepareHarnessModule(
		ctx, gocmd, buildDir, logDir, input, evalMod, program, execution.requireSystemMatrix,
	)
	if err != nil {
		// A load that was canceled or timed out says nothing about the
		// module's requirements.
		if ctx.Err() == nil {
			err = withStoryRequirementStep(err, files, target, evalMod, designPackagePattern(input.designDir))
		}
		return nil, err
	}
	// The dependency loader owns creation of a missing module cache. Resolve
	// the directory it used before passing that fact to the build and its
	// diagnostic output, which use physical paths.
	tc.modCache, err = abspath.Eval(tc.modCache)
	if err != nil {
		return nil, fmt.Errorf("resolve compiler module cache: %w", err)
	}
	prepared.tmpDir = tmpDir
	prepared.buildDir, prepared.targetDir = buildDir, targetDir
	prepared.workDir, prepared.buildCacheDir = workDir, buildCacheDir
	prepared.packageStage = packageStage
	prepared.toolchain = tc
	prepared.modelPlugin = harness.modelPlugin
	return harness.designDeps, use(&prepared)
}

// execute compiles and runs the prepared harness in supervised process groups,
// then collects its output before the staging files are released.
func (run *preparedProgram) execute(
	ctx context.Context, files map[string]string, execution programExecution,
	collect func(programOutput) error,
) error {
	tmpDir, workDir, buildCacheDir := run.tmpDir, run.workDir, run.buildCacheDir
	tc := run.toolchain
	buildDir, targetDir := run.buildDir, run.targetDir
	storeDir := filepath.Join(tmpDir, "store")
	stateDir := filepath.Join(tmpDir, "state")
	outDir := filepath.Join(tmpDir, "out")
	run.phase = "preparing the temporary compiler files"
	for _, dir := range []string{outDir, stateDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("mkdir %q: %w", dir, err)
		}
	}
	paths := diagnosticPaths{
		source: targetDir, temporary: tmpDir, work: workDir, buildCache: buildCacheDir,
		goroot: tc.goroot, modCache: tc.modCache,
	}
	rawBin := filepath.Join(outDir, "designeval-bin")
	buildLog := filepath.Join(tmpDir, "build.log")
	run.phase = phaseCompile
	if err := candidate.BuildModule(ctx, candidate.BuildSpec{
		SourceDir:     buildDir,
		ModuleDir:     buildDir,
		Package:       ".",
		Out:           rawBin,
		GOROOT:        tc.goroot,
		ModCache:      tc.modCache,
		WorkDir:       workDir,
		BuildCacheDir: buildCacheDir,
		LogFile:       buildLog,
	}, func(cmd *exec.Cmd) error { return runInGroup(cmd, syscall.SIGKILL) }); err != nil {
		// A stuck build's processes may still be writing its log.
		if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
			return fmt.Errorf("compile Goa design: %w", err)
		}
		logBytes, readErr := os.ReadFile(buildLog)
		if readErr != nil {
			return fmt.Errorf("compile Goa design: %w", err)
		}
		return &commandOutputError{
			err: fmt.Errorf("compile Goa design: %w", err), output: strings.TrimSpace(string(logBytes)), paths: paths,
		}
	}

	run.phase = "starting the design generator"
	execution.enter(SystemStepGenerating)
	art, err := candidate.Pin(storeDir, rawBin)
	if err != nil {
		return fmt.Errorf("pin design evaluator binary: %w", err)
	}
	logPath := filepath.Join(tmpDir, "designeval.log")
	// Suite declaration evaluation runs the DSL without invoking Goa generators.
	legacyValidation := run.modelPlugin && (execution.suiteBase == nil || execution.isGeneration)
	usesGo := execution.isGeneration || legacyValidation
	// Run calls the runner only after admitting the artifact, so a failure
	// before the program starts keeps the phase above.
	evaluate := func(cmd *exec.Cmd) error {
		run.phase = phaseEvaluateDSL
		if legacyValidation {
			// The legacy validator resolves Model's import path relative to
			// the staged module and runs Go inside this same process group.
			cmd.Dir = targetDir
		}
		if usesGo {
			// Like BuildModule, generation gives Go explicit working paths.
			// Without HOME, its telemetry reporter cannot detach and write
			// under the evaluation directory after we remove it.
			cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
				return strings.HasPrefix(entry, "HOME=")
			})
		}
		return runInGroup(cmd, syscall.SIGKILL)
	}
	spec := candidate.Spec{Args: execution.args(stateDir), StateDir: stateDir, LogFile: logPath}
	if execution.isGeneration {
		spec.Args = append(spec.Args, "-module", targetDir)
	}
	if usesGo {
		spec.Env = generatorEnv(tc, buildCacheDir, "")
	}
	runErr := candidate.Run(ctx, art, spec, evaluate)
	var exit *exec.ExitError
	var stuck *procgroup.StopError
	if execution.isGeneration && ctx.Err() == nil && !errors.As(runErr, &stuck) &&
		errors.As(runErr, &exit) && exit.ExitCode() == protobufRequiredExit {
		run.phase = phaseBuildTools
		if execution.resolveProtobuf == nil {
			return errors.New("gRPC generation requires Highbay's pinned protobuf tools; run highbay up -protobuf -yes, then retry")
		}
		protobufDir, err := execution.resolveProtobuf(ctx)
		if err != nil {
			return err
		}
		spec.Args = append(spec.Args, "-protobuf")
		spec.Env = generatorEnv(tc, buildCacheDir, protobufDir)
		runErr = candidate.Run(ctx, art, spec, evaluate)
	}
	if err := runErr; err != nil {
		// A stuck program's processes may still be writing its log.
		if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
			return fmt.Errorf("evaluate Goa design: %w", err)
		}
		excerpt, _, exErr := candidate.ExcerptFile(logPath, 16<<10)
		if exErr != nil {
			return fmt.Errorf("evaluate Goa design: %w", err)
		}
		return &commandOutputError{
			err: fmt.Errorf("evaluate Goa design: %w", err), output: strings.TrimSpace(excerpt), paths: paths,
		}
	}
	run.phase = "reading the generated output"
	output := programOutput{stateDir: stateDir, targetDir: targetDir, packageStage: run.packageStage, targetFiles: files}
	if execution.isGeneration {
		output.moduleEnv = append(GoEnv(),
			"PATH="+filepath.Join(tc.goroot, "bin"), "GOROOT="+tc.goroot,
			"GOMODCACHE="+tc.modCache, "GOCACHE="+buildCacheDir, "GOENV=off",
		)
	}
	return collect(output)
}

// generatorEnv lets Goa locate the Go tool and the selected protobuf
// executables while excluding ambient tool, workspace and proxy settings.
func generatorEnv(tc toolchainEnv, buildCacheDir, protobufDir string) []string {
	path := filepath.Join(tc.goroot, "bin")
	if protobufDir != "" {
		path = protobufDir + string(os.PathListSeparator) + path
	}
	return []string{
		"PATH=" + path, "GOROOT=" + tc.goroot, "GOMODCACHE=" + tc.modCache,
		"GOCACHE=" + buildCacheDir, "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off",
		"GOPROXY=off", "GONOSUMDB=*", "GOFLAGS=-mod=readonly", "CGO_ENABLED=0",
	}
}

// resolveToolchainEnv reads the selected Go settings and resolves the toolchain
// root before using its go binary. The selected module cache may not exist yet;
// runProgram resolves it after dependency preparation. ctx bounds the command.
func resolveToolchainEnv(ctx context.Context) (toolchainEnv, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOMODCACHE")
	cmd.Env = GoEnv()
	out, err := cmd.Output()
	if err != nil {
		return toolchainEnv{}, fmt.Errorf("resolve go env GOROOT GOMODCACHE: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) == "" || strings.TrimSpace(lines[1]) == "" {
		return toolchainEnv{}, fmt.Errorf("unexpected go env output %q", string(out))
	}
	goroot, err := abspath.Eval(strings.TrimSpace(lines[0]))
	if err != nil {
		return toolchainEnv{}, fmt.Errorf("resolve compiler toolchain directory: %w", err)
	}
	return toolchainEnv{goroot: goroot, modCache: strings.TrimSpace(lines[1])}, nil
}

// evaluatorGoMod returns the go.mod Highbay was built from (highbay.GoMod), which
// supplies the goa version a target that does not require goa is evaluated
// with, and the version a dependency update moves a module below Highbay's
// minimum to. It is compiled into the binary, so the result is the same
// whatever directory highbay runs in.
func evaluatorGoMod() (*modfile.File, error) {
	mod, err := modfile.Parse("go.mod", []byte(highbay.GoMod()), nil)
	if err != nil {
		return nil, fmt.Errorf("parse evaluator go.mod: %w", err)
	}
	return mod, nil
}

// runInGroup runs one command of an evaluation in its own process group, the
// owning boundary of that command: whatever ends it, every process it started
// that is still in the group is killed and waited for before the caller
// continues. sig is what a cancellation sends the group first: SIGKILL for
// the build and the design program, which get no chance to delay, and
// ModuleCommandStop for the Go commands that may download modules. A group
// that does not empty is a *procgroup.StopError, reported together with the
// command's own error: its processes may still use the command's folder, so
// the caller keeps it. A process that leaves the group (setsid) is not
// stopped.
func runInGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	runErr, stopErr := procgroup.Run(cmd, sig, groupStopGrace, groupStopGrace)
	return errors.Join(stopErr, runErr)
}

// releaseTemp owns the evaluation's temporary directory once Evaluate ends
// with err. It removes the artifact store and then the whole directory and
// reports their removal errors with err, unless err holds a
// *procgroup.StopError: the processes of one of the evaluation's commands may
// then still use the directory, so it is kept and err names it.
func releaseTemp(tmpDir, storeDir string, err error) error {
	if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
		return fmt.Errorf("%w; the temporary directory %s is kept because the evaluation's processes may still use it", err, tmpDir)
	}
	return errors.Join(err, candidate.RemoveStore(storeDir), os.RemoveAll(tmpDir))
}

// admitted runs op as one admitted evaluation: it registers it, runs it with
// a context that also ends when Close starts, and, once op has released its
// own files, releases the context and records whether its build got stuck.
func (e *Evaluator) admitted(ctx context.Context, op func(ctx context.Context, workDir string) error) (err error) {
	workDir, err := e.admit()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(e.ctx, func() { cancel(errEvaluatorClosed) })
	// This runs after op's own deferred cleanup of its temporary directory,
	// and marks the evaluation finished only after everything it started has
	// been released.
	defer func() {
		// A command that Close ended fails in whatever phase it was in, with
		// an error that does not mention Close. The evaluation failed because
		// the evaluator stopped, so say so: FailedOnModule relies on it.
		if err != nil && errors.Is(context.Cause(ctx), errEvaluatorClosed) && !errors.Is(err, errEvaluatorClosed) {
			err = fmt.Errorf("%w: %w", errEvaluatorClosed, err)
		}
		stop()
		cancel(nil)
		e.finish(err)
	}()
	return op(ctx, workDir)
}

// admit registers one evaluation and returns the shared workspace, creating
// it on first use. It fails once Close has started; a failure to create the
// workspace is returned and not remembered.
func (e *Evaluator) admit() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", errEvaluatorClosed
	}
	if e.workDir == "" {
		if e.tempParentDir != "" {
			if err := os.MkdirAll(e.tempParentDir, 0o700); err != nil {
				return "", fmt.Errorf("create design evaluator parent: %w", err)
			}
		}
		dir, err := os.MkdirTemp(e.tempParentDir, "highbay-designeval-work-*")
		if err != nil {
			return "", fmt.Errorf("create design evaluator workspace: %w", err)
		}
		physical, err := abspath.Eval(dir)
		if err != nil {
			// No operation has used this empty allocation yet. Remove only
			// that directory if resolving its physical path fails.
			return "", errors.Join(fmt.Errorf("resolve design evaluator workspace: %w", err), os.Remove(dir))
		}
		e.workDir = physical
	}
	e.active.Add(1)
	return e.workDir, nil
}

// finish ends one admitted evaluation that returned err, after it released
// its own files and context: a stuck build or program marks the evaluator
// unsafe for good, and only then does the evaluation stop counting as active.
func (e *Evaluator) finish(err error) {
	if stuck := (*procgroup.StopError)(nil); errors.As(err, &stuck) {
		e.mu.Lock()
		e.unsafe = true
		e.mu.Unlock()
	}
	e.active.Done()
}

// close is the one cleanup Close runs: it refuses new evaluations, cancels
// the ones in progress, waits for them, and then removes the workspace or,
// when it may still be in use, keeps it and says so.
func (e *Evaluator) close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.cancel()
	e.active.Wait()
	switch {
	case e.unsafe:
		return fmt.Errorf("design evaluator workspace %s is kept because an evaluation's processes may still use it", e.workDir)
	case e.workDir == "":
		return nil
	default:
		return os.RemoveAll(e.workDir)
	}
}

// enter tells the caller's progress observer, when there is one, that the
// program reached step.
func (x programExecution) enter(step SystemStep) {
	if x.progress != nil {
		x.progress(step)
	}
}
