// This file defines the shared Wave 1.5 compiler contract between 4-layer
// system/suite evaluation (2A-1..3) and the Studio control plane / verification
// runner (2B-1..3): authored contract file walking, ContractFilesClosure path
// classification, transitive DesignDeps maps, SystemEvaluation, and SuiteEvaluation.
package designeval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval/designdoc"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// ServiceChange identifies a Builder's affected service and the
	// evidence Agreement needs for it.
	ServiceChange struct {
		// ServiceKey names the affected service in the evaluated system.
		ServiceKey string
		// CanReuseFlow allows a finished Flow that already exercises the
		// service when only its specification or implementation changes.
		CanReuseFlow bool
	}

	// ServicePackagePlan is the transient package ownership produced by the
	// same evaluation that returned the proposal's authored contracts.
	ServicePackagePlan struct {
		// Services contains unlocated ownership for each service in the plan.
		Services map[string]importguard.ServicePackageOwnership
		// Failure identifies why the plan could not determine package ownership.
		Failure error
	}

	// SystemEvaluation holds the complete 4-layer compiler result produced from
	// an authored system snapshot (Goa/Goa-AI/MCP + Pulse + C4 Model + Story +
	// modular docs/design/ Markdown) plus its resolved module manifests.
	SystemEvaluation struct {
		// Result preserves the core declarations, C4 preview containers/edges,
		// Goa-AI agent policies/tools, and legacy Story summaries.
		Result `json:"result"`

		// Outcome is OutcomeSucceeded ("succeeded"), OutcomeSucceededWithDiagnostics
		// ("succeeded_with_diagnostics"), or OutcomeFailed ("failed").
		Outcome string `json:"outcome"`

		// DesignDeps binds the archive modules and repository packages the Go
		// loader selected for the design. Repository package keys start with ./.
		DesignDeps map[string]string `json:"design_deps,omitempty"`

		// ModelJSON is the serialized goa.design/model JSON string consumed by
		// ModelViewer and written to diagram/design.json during generation; empty
		// when the draft has not yet declared a C4 Model (Frame 1 Story-only draft).
		ModelJSON string `json:"model_json,omitempty"`

		// Bindings supplies resolved Area->Container, Service->Container, and
		// multi-edge C4 relationship mappings for TraceTick compilation.
		Bindings CrossLayerBindings `json:"bindings"`

		// Structural captures container, call, stream, confirmation, and area
		// fingerprints for VerifyOptionTransition and FindSupersededDecisions.
		Structural StructuralSnapshot `json:"structural"`

		// Areas lists declared Story domain Areas in declaration order.
		Areas []*genhighbay.StudioArea `json:"areas,omitempty"`

		// Flows lists declared causal Flows (complete and draft) in declaration order.
		Flows []*genhighbay.StudioFlow `json:"flows,omitempty"`

		// Decisions lists all declared Decision Pins across Flows in declaration order.
		Decisions []*genhighbay.StudioDecision `json:"decisions,omitempty"`

		// TraceTicks lists compiled Step-through TraceTickItems across Flows,
		// Branches, and Examples.
		TraceTicks []*genhighbay.TraceTick `json:"trace_ticks,omitempty"`

		// ServiceContracts lists per-service Contract Sheet summaries (methods,
		// agents, tools, streams, pools, and generated isolated client packages).
		ServiceContracts []*genhighbay.StudioServiceContract `json:"service_contracts,omitempty"`

		// ServicePackages holds the generator's exact imports during evaluation.
		ServicePackages map[string]string `json:"-"`

		// WorkerAgentPackages holds the exact generated agent roots for worker
		// placement during proposal or Build evaluation.
		WorkerAgentPackages map[string][]string `json:"-"`

		// ServiceSelections disambiguates existing packages in the evaluated Model.
		ServiceSelections map[string]ProjectServiceSelection `json:"-"`

		// ServiceLocations records the proposal's resolved service packages.
		// The accepted revision supplies them to Build.
		ServiceLocations map[string]importguard.ServiceLocation `json:"service_locations,omitempty"`
		// NewServiceCode names the placements reserved for source not yet
		// present in the project commit this evaluation read.
		NewServiceCode []string `json:"new_service_code,omitempty"`
		// AdoptedPrograms counts committed files in each existing command's
		// writable scope. Its service keys distinguish these commands from new
		// commands when a Build checks a moved project base.
		AdoptedPrograms map[string]AdoptedProgram `json:"-"`

		// PulseStreams lists declared story/pulse Streams and topic payload types.
		PulseStreams []*genhighbay.StudioPulseStream `json:"pulse_streams,omitempty"`

		// PulsePools lists declared story/pulse Worker Pools and job payload types.
		PulsePools []*genhighbay.StudioPulsePool `json:"pulse_pools,omitempty"`

		// ParsedDocs holds the raw designdoc inventory and @symbol references.
		ParsedDocs *designdoc.ParsedDocs `json:"parsed_docs,omitempty"`

		// Diagnostics lists all structured 4-layer evaluation diagnostics
		// (compile_error, unresolved_key, missing_c4_edge, option_mismatch,
		// missing_doc_anchor, missing_service_doc, client_package_name).
		Diagnostics []*genhighbay.StudioDesignDiagnostic `json:"diagnostics,omitempty"`
	}

	// ContractFilesClosure bundles the immutable contract files ({design/**/*.go,
	// services/*/design/**/*.go, diagram/**/*.go, diagram/design.json, gen/**}),
	// root Go module manifests ({go.mod, go.sum}), and resolved transitive
	// DesignDeps staged beside eval/ during EvaluateSuite and GenerateSuite.
	ContractFilesClosure struct {
		// Files maps clean repository-relative ContractFilesClosure paths to contents.
		Files map[string]string `json:"files"`
		// Manifests holds the agreed root {"go.mod": ..., "go.sum": ...}.
		Manifests map[string]string `json:"manifests"`
		// DesignDeps binds the agreed loaded archives and repository packages
		// before Highbay executes the eval/ DSL.
		DesignDeps map[string]string `json:"design_deps"`
		// Source reads repository packages from the same agreed tree as Files.
		Source ModuleSource `json:"-"`
		// Embedded holds the authored assets if they come from a draft
		// instead of the tree supplying repository packages.
		Embedded ModuleSource `json:"-"`
		// EntryDir names the system's Goa package in that tree.
		EntryDir string `json:"-"`
	}

	// SystemSnapshot is the authored design and module inputs evaluated for a
	// Studio revision. Source supplies repository packages at the same commit.
	SystemSnapshot struct {
		Authored  map[string]string
		Manifests map[string]string
		Source    ModuleSource
		// EntryDir names the selected Goa package relative to the module.
		// A conventional system snapshot uses design/.
		EntryDir string
		// Embedded holds the authored assets if they come from a draft or an
		// agreed tree instead of the commit supplying replacement packages.
		Embedded ModuleSource
		// Progress, when set, receives each SystemStep as the evaluation
		// enters it, on the evaluating goroutine. It must return promptly.
		Progress func(SystemStep)
	}

	// SystemStep names a stage of EvaluateSystem that a caller can report
	// while the evaluation runs. Checking and staging the files before
	// SystemStepCompiling report no step.
	SystemStep string

	// SuiteScenario describes one repair or holdout scenario declared in eval/.
	SuiteScenario struct {
		// ID is the scenario identifier.
		ID string `json:"id"`
		// Holdout is true when the scenario has the Suite DSL tag "holdout".
		Holdout bool `json:"holdout"`
		// FlowKey is the linked finished Story Flow key when derived from Story.
		FlowKey string `json:"flow_key,omitempty"`
		// CoveredExampleIDs lists the Flow's Examples assigned to the scenario by the generated Story table.
		CoveredExampleIDs []string `json:"covered_example_ids,omitempty"`
	}

	// SuiteEvaluation holds the result of evaluating an eval/ test module staged
	// beside a stripped parent ContractFilesClosure (zero services/* implementation).
	SuiteEvaluation struct {
		// SuiteID is the evaluated Goa-AI Suite name.
		SuiteID string `json:"suite_id"`
		// Scenarios lists every declared repair and holdout scenario in order.
		Scenarios []SuiteScenario `json:"scenarios,omitempty"`
		// DesignDeps maps the effective design dependency graph resolved when
		// loading eval/, verified equal to the agreed base's DesignDeps.
		DesignDeps map[string]string `json:"design_deps,omitempty"`
	}
)

const (
	// OutcomeSucceeded indicates zero compile errors and zero 4-layer diagnostics.
	OutcomeSucceeded = "succeeded"
	// OutcomeSucceededWithDiagnostics indicates valid Go/DSL evaluation with
	// structured cross-layer diagnostics (such as Story-only Frame 1).
	OutcomeSucceededWithDiagnostics = "succeeded_with_diagnostics"
	// OutcomeFailed indicates a Go syntax/type error or fatal DSL failure.
	OutcomeFailed = "failed"

	// SystemStepCompiling covers loading the design's module dependencies
	// and compiling the design program.
	SystemStepCompiling SystemStep = "compiling"
	// SystemStepGenerating covers running the compiled design program, which
	// evaluates the design and generates its Goa code in memory to read the
	// services, flows and contracts. Nothing generated is written to the project.
	SystemStepGenerating SystemStep = "generating"
)

// IsAuthoredDesignPath reports whether cleanPath belongs to the authored system
// contract map saved in DesignSource ({design/**/*.go, services/*/design/**/*.go,
// diagram/**/*.go, docs/design/**/*.md}, excluding *_test.go,
// *_gen.go, hidden paths, and testdata). Generated files (gen/**,
// diagram/design.json), diagram/layout.json, SVGs, and Go module manifests stay
// outside DesignSource.
func IsAuthoredDesignPath(cleanPath string) bool {
	if !fs.ValidPath(cleanPath) || strings.ContainsRune(cleanPath, '\\') || hasHiddenOrTestdataSegment(cleanPath) {
		return false
	}
	parts := strings.Split(cleanPath, "/")
	if strings.HasPrefix(cleanPath, "docs/design/") && strings.HasSuffix(cleanPath, ".md") {
		return true
	}
	if !strings.HasSuffix(cleanPath, ".go") ||
		strings.HasSuffix(cleanPath, "_test.go") ||
		strings.HasSuffix(cleanPath, "_gen.go") {
		return false
	}
	if parts[0] == "design" || parts[0] == "diagram" {
		return true
	}
	return len(parts) >= 4 && parts[0] == "services" && parts[2] == "design"
}

// IsContractClosurePath reports whether cleanPath belongs to ContractFilesClosure:
// the immutable design + generated contract tree ({design/**/*.go,
// services/*/design/**/*.go, diagram/**/*.go, diagram/design.json, gen/**})
// staged beside eval/ and checked byte-for-byte across base_generation updates
// and candidate verification.
func IsContractClosurePath(cleanPath, entryDir string) bool {
	if !fs.ValidPath(cleanPath) || strings.ContainsRune(cleanPath, '\\') || hasHiddenSegment(cleanPath) {
		return false
	}
	switch path.Base(cleanPath) {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return false
	}
	if cleanPath == "diagram/design.json" || strings.HasPrefix(cleanPath, "gen/") {
		return true
	}
	if IsGoaEntrySourcePath(cleanPath, entryDir) {
		return true
	}
	if strings.HasPrefix(cleanPath, "docs/") {
		return false
	}
	return IsAuthoredDesignPath(cleanPath)
}

// IsContractClosureDirPath reports whether cleanPath names a directory ancestor
// inside ContractFilesClosure (design, diagram, gen, services, services/<svc>,
// or services/<svc>/design) so symlinked closure roots are refused uniformly
// across verification, test-writer, and control-plane gates.
func IsContractClosureDirPath(cleanPath, entryDir string) bool {
	if !fs.ValidPath(cleanPath) || strings.ContainsRune(cleanPath, '\\') || hasHiddenSegment(cleanPath) {
		return false
	}
	if cleanPath == entryDir || strings.HasPrefix(entryDir, cleanPath+"/") {
		return true
	}
	parts := strings.Split(cleanPath, "/")
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "design", "diagram", "gen":
		return true
	case "services":
		return len(parts) == 1 || len(parts) == 2 || (len(parts) >= 3 && parts[2] == "design")
	default:
		return false
	}
}

// ReadSystemDesignFromRoot returns the authored files and root Go manifests
// from an opened module. It includes the selected Goa package and the
// conventional service designs, diagrams and design documents.
func ReadSystemDesignFromRoot(
	root *os.Root, entryDir string,
) (authored, manifests map[string]string, err error) {
	if root == nil {
		return nil, nil, errors.New("system root is nil")
	}
	authored = make(map[string]string)
	manifests = make(map[string]string, 2)

	rootDir, err := root.Open(".")
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, rootDir.Close()) }()

	for _, manifest := range []string{"go.mod", "go.sum"} {
		data, exists, readErr := readRegularNoFollow(rootDir, manifest)
		if readErr != nil {
			return nil, nil, fmt.Errorf("read %s: %w", manifest, readErr)
		}
		if exists {
			manifests[manifest] = string(data)
		}
	}

	read := func(dir *os.File, rel string) error {
		data, exists, err := readRegularNoFollow(dir, path.Base(rel))
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if exists {
			authored[rel] = string(data)
		}
		return nil
	}
	for _, top := range []string{"design", "diagram", "docs", "services"} {
		if walkErr := walkNoFollow(rootDir, top, read); walkErr != nil {
			return nil, nil, walkErr
		}
	}
	if entryDir != "" && entryDir != repoclass.StandardDesignDir {
		entry, err := ReadDesignFilesFromRoot(root.Name(), root, entryDir)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(authored, entry)
	}
	return authored, manifests, nil
}

// HasModularServiceDesignFromRoot checks whether the committed module has
// authored Go files under services/<service>/design. It visits only service
// paths, follows no symbolic links, and opens no files to read their contents.
func HasModularServiceDesignFromRoot(root *os.Root) (found bool, err error) {
	dir, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	err = walkNoFollow(dir, "services", func(_ *os.File, _ string) error {
		found = true
		return nil
	})
	return found, err
}

// AffectedServices derives the sorted list of service keys whose C4 container,
// Goa/Agent/MCP contracts, isolated client inputs, Flow Examples, or modular
// docs/design/<svc>.md specification changed between before and after.
func AffectedServices(
	before, after *SystemEvaluation,
	beforeAuthored, afterAuthored map[string]string,
	changedAssets []string,
) []string {
	if after == nil {
		return nil
	}
	paths := slices.Clone(changedAssets)
	for path, content := range beforeAuthored {
		if content != afterAuthored[path] {
			paths = append(paths, path)
		}
	}
	for path, content := range afterAuthored {
		if _, existed := beforeAuthored[path]; !existed && content != "" {
			paths = append(paths, path)
		}
	}
	changes := ChangedServices(before, after, paths)
	services := make([]string, len(changes))
	for i, change := range changes {
		services[i] = change.ServiceKey
	}
	return services
}

// ChangedServices compares evaluated Builder inputs and the changed authored
// paths between two revisions. A service with any evaluated or service DSL
// change or a newly reserved project placement requires fresh evidence, even
// when the contract was committed before the implementation was assigned.
func ChangedServices(before, after *SystemEvaluation, paths []string) []ServiceChange {
	return CompareServiceInputs(ServiceInputsOf(before), ServiceInputsOf(after), paths)
}

// AuthoredServiceChanges attributes changed authored paths to the services
// that declare them, for a baseline whose authored sources were saved but
// whose evaluation failed, so no contract comparison exists. A service is
// affected when its own design files (services/<svc>/design/**) changed;
// its specification file alone (docs/design/<svc>.md) is a
// specification-only change. Shared files attribute to no single service.
func AuthoredServiceChanges(services []string, paths []string) []ServiceChange {
	known := make(map[string]bool, len(services))
	for _, svc := range services {
		known[svc] = true
	}
	changes := make(map[string]ServiceChange)
	for _, p := range paths {
		parts := strings.Split(p, "/")
		switch {
		case authoredServiceKey(p) != "":
			svc := authoredServiceKey(p)
			if known[svc] {
				changes[svc] = ServiceChange{ServiceKey: svc}
			}
		case len(parts) == 3 && parts[0] == "docs" && parts[1] == "design" && strings.HasSuffix(parts[2], ".md"):
			svc := strings.TrimSuffix(parts[2], ".md")
			if known[svc] {
				if _, affected := changes[svc]; !affected {
					changes[svc] = ServiceChange{ServiceKey: svc, CanReuseFlow: true}
				}
			}
		}
	}
	result := make([]ServiceChange, 0, len(changes))
	for _, svc := range slices.Sorted(maps.Keys(changes)) {
		result = append(result, changes[svc])
	}
	return result
}

// authoredServiceKey returns the service named by a file in its design folder.
func authoredServiceKey(name string) string {
	if rest, found := strings.CutPrefix(name, "services/"); found {
		key, nested, _ := strings.Cut(rest, "/")
		if strings.HasPrefix(nested, "design/") {
			return key
		}
	}
	return ""
}

// EvaluateSystem evaluates a 4-layer system snapshot (authored files + module
// manifests). It returns the evaluated contracts and diagnostics for any
// unresolved cross-layer references, or an error if the design cannot compile.
func (e *Evaluator) EvaluateSystem(
	ctx context.Context, snapshot SystemSnapshot,
) (*SystemEvaluation, error) {
	eval, _, err := e.evaluateSystem(ctx, snapshot, evaluateStudioProgram)
	return eval, err
}

// EvaluateSystemPackagePlan evaluates an authorized proposal or its committed
// baseline with one Goa run. The caller pairs the returned package facts
// with resolved locations before inspecting committed source. A failure to
// derive the package facts prevents that inspection but keeps design readable.
func (e *Evaluator) EvaluateSystemPackagePlan(
	ctx context.Context, snapshot SystemSnapshot,
) (*SystemEvaluation, ServicePackagePlan, error) {
	return e.evaluateSystem(ctx, snapshot, evaluateOwnershipProgram)
}

// evaluateSystem shares the staged source, dependency checks and Studio
// compilation between the standard evaluator and the package plan reader.
func (e *Evaluator) evaluateSystem(
	ctx context.Context, snapshot SystemSnapshot, program harnessProgram,
) (*SystemEvaluation, ServicePackagePlan, error) {
	module, parsedDocs, err := systemEvaluationInputs(snapshot)
	if err != nil {
		return nil, ServicePackagePlan{}, err
	}
	var res evaluatedDesign
	var deps map[string]string
	if err := e.admitted(ctx, func(ctx context.Context, workDir string) (err error) {
		execution := programExecution{
			designDir:           cmp.Or(snapshot.EntryDir, repoclass.StandardDesignDir),
			requireSystemMatrix: true,
			progress:            snapshot.Progress,
		}
		res, deps, err = evaluateSnapshot(ctx, module, workDir, e.buildCacheDir, execution, program)
		return err
	}); err != nil {
		return nil, ServicePackagePlan{}, err
	}
	out := &SystemEvaluation{
		Result:       res.Result,
		Outcome:      OutcomeSucceeded,
		DesignDeps:   deps,
		ModelJSON:    string(res.ModelJSON),
		Areas:        res.StoryLayer.Areas,
		Flows:        res.StoryLayer.Flows,
		PulseStreams: res.StoryLayer.PulseStreams,
		PulsePools:   res.StoryLayer.PulsePools,
		ParsedDocs:   parsedDocs,
	}
	if err := compileStudio(out, res); err != nil {
		return nil, ServicePackagePlan{}, err
	}
	out.ServicePackages = make(map[string]string, len(res.Services))
	for _, service := range res.Services {
		if service.ContractImport != "" {
			out.ServicePackages[service.ServiceKey] = service.ContractImport
		}
		if len(service.AgentImports) > 0 {
			if out.WorkerAgentPackages == nil {
				out.WorkerAgentPackages = make(map[string][]string)
			}
			out.WorkerAgentPackages[service.ServiceKey] = service.AgentImports
		}
	}
	plan := ServicePackagePlan{Services: res.PackageOwnership}
	if res.PackageOwnershipError != "" {
		plan.Failure = errors.New(res.PackageOwnershipError)
	}
	return out, plan, nil
}

// ResolveSystemDesignDependencies returns the exact authored dependency
// identities that EvaluateSystem would record. Build uses them to check an
// existing Agreement before generating code. It checks the module graph and
// generator compatibility without compiling or running the design harness.
func (e *Evaluator) ResolveSystemDesignDependencies(
	ctx context.Context, snapshot SystemSnapshot,
) (map[string]string, error) {
	module, _, err := systemEvaluationInputs(snapshot)
	if err != nil {
		return nil, err
	}
	execution := programExecution{
		designDir:           cmp.Or(snapshot.EntryDir, repoclass.StandardDesignDir),
		requireSystemMatrix: true, progress: snapshot.Progress,
	}
	var deps map[string]string
	err = e.admitted(ctx, func(ctx context.Context, workDir string) (err error) {
		deps, err = withPreparedHarness(
			ctx, module, workDir, e.buildCacheDir, evaluateStudioProgram, execution,
			func(*preparedProgram) error { return ctx.Err() },
		)
		return err
	})
	return deps, err
}

// systemEvaluationInputs validates the authored inputs and chooses the files
// the System evaluator stages. Imported repository packages are read from
// Source by the module loader. Embedded authored assets come from Embedded.
func systemEvaluationInputs(
	snapshot SystemSnapshot,
) (ModuleSnapshot, *designdoc.ParsedDocs, error) {
	authored, manifests := snapshot.Authored, snapshot.Manifests
	if err := validateModuleManifests(manifests); err != nil {
		return ModuleSnapshot{}, nil, err
	}
	combined := make(map[string]string, len(authored)+len(manifests))
	maps.Copy(combined, manifests)
	for _, file := range slices.Sorted(maps.Keys(authored)) {
		if !IsAuthoredDesignPath(file) && !IsGoaEntrySourcePath(file, snapshot.EntryDir) {
			return ModuleSnapshot{}, nil, fmt.Errorf("file %q is outside the authored system design", file)
		}
		if strings.HasSuffix(file, ".go") {
			combined[file] = authored[file]
		}
	}
	if err := ValidateUTF8Snapshot(authored); err != nil {
		return ModuleSnapshot{}, nil, err
	}
	parsedDocs := designdoc.Parse(authored)
	if err := parsedDocs.ValidatePortableLinks(); err != nil {
		return ModuleSnapshot{}, nil, err
	}
	module := ModuleSnapshot{Files: combined, Source: snapshot.Source, Embedded: snapshot.Embedded}
	return module, parsedDocs, nil
}

// hasHiddenSegment reports whether cleanPath contains any dot-prefixed segment.
func hasHiddenSegment(cleanPath string) bool {
	for _, p := range strings.Split(cleanPath, "/") {
		if strings.HasPrefix(p, ".") {
			return true
		}
	}
	return false
}

// serviceFlowExamples collects the ordered Flow Examples of every Flow whose
// steps host an Area in sc.AreaKeys or call sc.ServiceKey.
func serviceFlowExamples(
	eval *SystemEvaluation, sc *genhighbay.StudioServiceContract,
) []*genhighbay.StudioFlowExample {
	if eval == nil || sc == nil {
		return nil
	}
	areas := make(map[string]bool, len(sc.AreaKeys))
	for _, a := range sc.AreaKeys {
		areas[a] = true
	}
	var out []*genhighbay.StudioFlowExample
	for _, f := range eval.Flows {
		touches := false
		for _, st := range f.Steps {
			if st.AreaKey != nil && areas[*st.AreaKey] {
				touches = true
				break
			}
			for _, c := range st.Calls {
				if c.ServiceKey == sc.ServiceKey || (sc.ContainerKey != nil && c.ServiceKey == *sc.ContainerKey) {
					touches = true
					break
				}
			}
			if touches {
				break
			}
		}
		if touches {
			out = append(out, f.Examples...)
		}
	}
	return out
}

// hasHiddenOrTestdataSegment reports whether cleanPath contains a hidden or testdata segment.
func hasHiddenOrTestdataSegment(cleanPath string) bool {
	for _, p := range strings.Split(cleanPath, "/") {
		if strings.HasPrefix(p, ".") || p == "testdata" {
			return true
		}
	}
	return false
}

// readRegularNoFollow reads name inside parentFD with O_NOFOLLOW, rejecting
// symlinks and non-regular files and returning exists=false when absent.
func readRegularNoFollow(parent *os.File, name string) (_ []byte, exists bool, retErr error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(file)
	return data, err == nil, err
}

// walkNoFollow recursively opens directories with O_DIRECTORY|O_NOFOLLOW from
// parent, visiting entries whose paths match IsAuthoredDesignPath. The visitor
// opens any file it needs relative to the provided parent directory.
func walkNoFollow(parent *os.File, relDir string, visit func(*os.File, string) error) (retErr error) {
	base := path.Base(relDir)
	fd, err := unix.Openat(int(parent.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", relDir, err)
	}
	dir := os.NewFile(uintptr(fd), relDir)
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()

	entries, err := dir.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("readdir %s: %w", relDir, err)
	}
	for _, entry := range entries {
		if gomod.IsModuleManifest(entry.Name(), entry.IsDir()) {
			return nil
		}
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "testdata" {
			continue
		}
		childRel := relDir + "/" + name
		parts := strings.Split(childRel, "/")
		if entry.Type()&fs.ModeSymlink != 0 {
			if IsAuthoredDesignPath(childRel) || isAuthoredDesignDirPrefix(parts) {
				return fmt.Errorf("authored design path %s cannot be a symlink", childRel)
			}
			continue
		}
		if entry.IsDir() {
			if (len(parts) == 2 && parts[0] == "docs" && parts[1] != "design") ||
				(len(parts) == 3 && parts[0] == "services" && parts[2] != "design") {
				continue
			}
			if err := walkNoFollow(dir, childRel, visit); err != nil {
				return err
			}
			continue
		}
		if !IsAuthoredDesignPath(childRel) {
			continue
		}
		if err := visit(dir, childRel); err != nil {
			return err
		}
	}
	return nil
}

// isAuthoredDesignDirPrefix reports whether parts names a directory within the
// authored design hierarchy ({design/**, diagram/**, docs/design/**,
// services/<svc>, services/<svc>/design/**}) so directory symlinks are rejected.
func isAuthoredDesignDirPrefix(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "design", "diagram":
		return true
	case "docs":
		return len(parts) >= 2 && parts[1] == "design"
	case "services":
		return len(parts) == 2 || (len(parts) >= 3 && parts[2] == "design")
	default:
		return false
	}
}
