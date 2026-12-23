package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/goadesign/highbay/internal/gitenv"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

type (
	// Plan says what to verify: an exact candidate commit, the binaries to
	// build from it, and an exact evaluator suite commit.
	Plan struct {
		// CandidateRepo is the git repository holding the candidate.
		CandidateRepo string
		// CandidateCommit is the full commit ID to build, in the repository's
		// object format. Branch names and other revision expressions are
		// rejected.
		CandidateCommit string
		// CandidateModule is the Go module directory inside the candidate
		// repository that the binaries are built from, such as
		// "examples/incidents" or ".". After symbolic links are resolved it must
		// still be inside the checkout.
		CandidateModule string
		// Binaries maps each artifact name to its package path inside
		// CandidateModule, such as "./services/intake/cmd/intake". A name is the artifact ID
		// the suite receives as --artifact name=path: it must be non-empty,
		// not "." or "..", and contain no "/", "\\", "=" or NUL. Each package
		// path is "." or starts with "./", and after symbolic links are
		// resolved it must name a directory inside CandidateModule.
		Binaries map[string]string
		// SuiteRepo is the git repository holding the evaluator suite.
		SuiteRepo string
		// SuiteCommit is the full ID of the suite commit to run.
		SuiteCommit string
		// SuiteModule is the suite's Go module directory inside SuiteRepo.
		// Like CandidateModule, it must resolve to a directory inside the
		// checkout.
		SuiteModule string
		// SuiteCommand is the suite command's package path inside
		// SuiteModule, following the suite command contract. Like a candidate
		// package path, it is "." or starts with "./" and must resolve to a
		// directory inside SuiteModule.
		SuiteCommand string
		// RequestRevision identifies the confirmed request being verified.
		RequestRevision string
		// WorkDir is a private directory for clones, build scratch, outputs and
		// evidence. It must not be shared with the candidate's builder. It is
		// required and must be missing or empty. Retained compiled packages are
		// a separate trusted input supplied to Run or Prepare. A relative path
		// is made absolute against the current directory.
		WorkDir string
		// ReportDir receives the report, named by its digest.
		ReportDir string
		// Tests says who wrote the test program, which decides the
		// environment it starts with (see ProgramEnv): TestsEvaluator for
		// the operator's evaluator, TestsWritten for a test module agents on
		// this machine wrote.
		Tests TestsSource
		// BaseCommit, when non-empty, names the immutable Studio build base
		// commit (highbay/base-<n>-g<k>) for this run. When set, Prepare
		// forbids go.work/go.work.sum in the candidate checkout and, for
		// TestsWritten, in the base and suite checkouts. For TestsWritten,
		// Prepare stages only {go.mod, go.sum} and ContractFilesClosure
		// from BaseCommit beside <SuiteCommit>/<SuiteModule> while checking
		// module graph compatibility before compiling the suite.
		BaseCommit string `json:",omitempty"`
		// Startup pins the approved setup for a Studio build that runs
		// project-owned commands. The control plane derives this requirement
		// from the accepted service inventory.
		Startup *ServiceStartup `json:",omitempty"`
	}

	// TestsSource says who wrote a plan's test program.
	TestsSource string

	// Stage names the work a verification is doing or where it stopped.
	Stage string

	// Progress reports the current work to the owner of an accepted run.
	Progress struct {
		// Stage is the current step.
		Stage Stage `json:"stage"`
		// ScenarioTotal counts all declared scenarios once the suite declares them.
		ScenarioTotal *int `json:"scenario_total,omitempty"`
	}

	// ProgressRecorder saves a stage before the verifier begins its work.
	// An error stops the run at the stage the verifier could not record.
	ProgressRecorder func(Progress) error

	// StageError is every error Run returns: the step that failed, a summary
	// that is safe to show builders, and the full error. Err may quote command
	// output and must stay with the evaluator.
	StageError struct {
		// Stage is the step that failed.
		Stage Stage
		// Summary describes the failure in one sentence without command output.
		Summary string
		// Err is the full error.
		Err error
		// Startup names the resource that could not start, when Stage is startup.
		Startup *suite.StartupFailure
	}

	// Prepared is what Prepare built: the binding of the exact commits and
	// candidate binary digests, the suite program, and the --artifact flags
	// that hand the built candidate binaries to it.
	Prepared struct {
		// Binding names the candidate and suite commits, the request revision
		// and every built binary's digest. Its SuiteID and Environment are
		// empty until the suite describes itself.
		Binding Binding
		// SuiteBin is the built suite program.
		SuiteBin string
		// CandidateModuleDir is the private checkout that contains cited files.
		CandidateModuleDir string
		// ArtifactFlags are the suite's --artifact name=path arguments, in
		// binary-name order.
		ArtifactFlags []string
		// EvidenceDir holds every preparation command's output.
		EvidenceDir string
		// TmpDir is the empty folder inside WorkDir that a test program
		// agents wrote gets as TMPDIR in a verification run.
		TmpDir string
		// runner runs Run's later suite commands with the same evidence
		// directory.
		runner *runner
	}

	// runner runs the verifier's commands with file-backed output.
	runner struct {
		// evidenceDir receives every command's stdout and stderr.
		evidenceDir string
		// download stops Go and its Git children together if the run is canceled.
		download DownloadRunner
	}

	// DownloadRunner runs only go mod download. A supervised executor keeps
	// the command in its own group. Direct callers give the download its own
	// group so stopping it cannot signal the caller or other work.
	DownloadRunner func(*exec.Cmd) error

	// buildToolchain is what a candidate build runs with.
	buildToolchain struct {
		// goroot is the resolved toolchain the candidate module selects.
		goroot string
		// modCache is the module cache holding the candidate's dependencies.
		modCache string
		// workDir is the build's operation-owned TMPDIR and staging parent.
		workDir string
	}
)

const (
	// StageCheckout covers the plan, work directory, and candidate checkout.
	StageCheckout Stage = "checkout"
	// StageBuild covers preparing and building the candidate services.
	StageBuild Stage = "build"
	// StageCompile covers preparing and compiling the accepted tests.
	StageCompile Stage = "compile"
	// StageDescribe is the suite's --describe.
	StageDescribe Stage = "describe"
	// StageSuite is running the suite against the candidate.
	StageSuite Stage = "suite"
	// StageStartup means the approved service or dependency could not start.
	StageStartup Stage = "startup"
	// StageReport is assembling and saving the report.
	StageReport Stage = "report"

	// holdoutTag marks a scenario whose details builders must never see.
	holdoutTag = "holdout"
	// maxErrorExcerpt bounds how much of a failed command's output an error
	// message quotes; the full output stays in the evidence directory.
	maxErrorExcerpt = 4 << 10
	// DownloadStopGrace gives Git time to release fetch locks after SIGTERM.
	DownloadStopGrace = time.Second
	// downloadDrainTimeout bounds waiting for a standalone download's group.
	downloadDrainTimeout = 5 * time.Second
	// suiteStopGrace is how long the suite gets to stop its candidates and
	// report after SIGTERM before it is killed.
	suiteStopGrace = 30 * time.Second
	// summaryPlan is the builder-safe summary of an invalid verification plan
	// or work directory, which the operator configures.
	summaryPlan = "The operator's verification configuration is invalid."
	// summaryCandidateBuild is the builder-safe summary of a candidate that
	// did not build.
	summaryCandidateBuild = "The candidate did not build."
	// summarySuiteBuild is the builder-safe summary of an evaluator suite that
	// did not build.
	summarySuiteBuild = "The evaluator suite did not build."
)

// commitID matches a full commit ID in either Git object format: 40 hex digits
// for SHA-1 repositories, 64 for SHA-256 ones. The checkout then requires HEAD
// to equal it, which only the full ID in the repository's own format can.
var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// IsCommitID reports whether commit is a full commit ID in either Git object
// format: 40 lowercase hex digits for SHA-1 repositories, 64 for SHA-256 ones.
func IsCommitID(commit string) bool {
	return commitID.MatchString(commit)
}

// Run verifies a plan. Prepare first clones the candidate at its exact commit
// and builds its binaries into WorkDir/candidate-bin, then clones the suite at
// its exact commit and builds it into WorkDir/suite-bin. Run then asks the
// suite for its declaration, runs it against the built binaries, and returns
// the CP4 report bound to everything that was tested. The report is also
// written to ReportDir as <digest>.json.
//
// Both builds compile offline (GOPROXY=off, -mod=readonly, GOWORK=off) with
// the dependencies and toolchain prepareBuild resolves for each module. A
// module can replace dependencies with siblings in its checkout. Go builds
// are ordinary processes of the user, so a committed link or replace can
// also read files outside the checkout. Run requires an empty work directory
// and checks out the suite after building the candidate. Checkout, dependency
// download, toolchain lookup and evaluator protocol diagnostics stay in
// private evidence files. Errors name the files without quoting their output.
// Compiler failures retain bounded build-output excerpts.
//
// Run gives dependency downloads their own process group. It starts the
// offline builds, the suite and the candidates the suite runs in the
// caller's process group and does not stop processes they leave behind: its
// caller must run it inside an owning group that it stops afterwards, as
// `highbay verify-run execute` does under its supervisor.
//
// Preparation runs with the process environment. environ is the
// environment the test program's own is derived from (ProgramEnv): the
// process environment plus the provider request settings the run was
// given, which the caller removed from its own process so preparation
// never sees them.
//
// Every error is a *StageError naming the step that failed and a summary
// safe to show builders; its Err may quote command output and stays with the
// evaluator. A suite that produces no decodable eval.Report is an error.
// Otherwise the report keeps the suite's evidence and exit status: a suite
// that ran and failed, or that exited abnormally after writing partial
// results, yields a report that does not pass.
//
// The accepted run starts at checkout. record receives each subsequent stage.
// Callers without an accepted run pass nil.
func Run(
	ctx context.Context, p Plan, environ []string, buildCacheDir string, record ProgressRecorder,
) (Report, error) {
	return RunWithStartup(ctx, p, environ, nil, buildCacheDir, record, runDownload)
}

// RunWithStartup verifies the prepared candidate with the selected local
// development values carried separately from the test program's environment.
// The caller supplies the runner that stops its dependency downloads.
func RunWithStartup(
	ctx context.Context, p Plan, environ []string, values map[string]string,
	buildCacheDir string, record ProgressRecorder, download DownloadRunner,
) (Report, error) {
	prep, err := prepare(ctx, p, buildCacheDir, record, download)
	if err != nil {
		return Report{}, err
	}
	return runPrepared(ctx, p, prep, environ, values, record)
}

// CandidateBinariesDir names the output folder Prepare owns inside the run's
// work directory. Run readers use the same location to identify the binaries
// retained after verification; callers supply the recorded absolute WorkDir.
func CandidateBinariesDir(workDir string) string {
	return filepath.Join(workDir, "candidate-bin")
}

// Prepare runs the trusted preparation Run starts with: it checks the plan,
// clones the candidate at its exact commit and builds its binaries into
// WorkDir/candidate-bin, then clones the suite at its exact commit and builds
// it into WorkDir/suite-bin, with the same build and evidence rules Run
// documents. Run and PrepareLive use the same preparation. Prepare gives
// dependency downloads their own group. The caller owns the group for other
// commands, as for Run.
// buildCacheDir is required and retains compiled packages independently
// of WorkDir. It is a trusted compiler input: same-user code can change it
// and affect a later binary or test program without changing the selected source.
// Every error is a *StageError.
func Prepare(ctx context.Context, p Plan, buildCacheDir string) (Prepared, error) {
	return prepare(ctx, p, buildCacheDir, nil, runDownload)
}

// PrepareLive builds a live target using its executor's download runner.
func PrepareLive(
	ctx context.Context, p Plan, buildCacheDir string, download DownloadRunner,
) (Prepared, error) {
	return prepare(ctx, p, buildCacheDir, nil, download)
}

// prepare builds the candidate and suite for both live targets and accepted runs.
func prepare(
	ctx context.Context, p Plan, buildCacheDir string, record ProgressRecorder, download DownloadRunner,
) (Prepared, error) {
	if buildCacheDir == "" {
		return Prepared{}, stageError(StageCheckout, summaryPlan, errors.New("build cache directory is required"))
	}
	for name, commit := range map[string]string{"candidate": p.CandidateCommit, "suite": p.SuiteCommit} {
		if !IsCommitID(commit) {
			return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("%s commit %q is not a full commit ID", name, commit))
		}
	}
	if p.BaseCommit != "" && !IsCommitID(p.BaseCommit) {
		return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("base commit %q is not a full commit ID", p.BaseCommit))
	}
	for name, pkg := range p.Binaries {
		if err := ValidateArtifactName(name); err != nil {
			return Prepared{}, stageError(StageCheckout, summaryPlan, err)
		}
		if err := validatePackagePath(pkg); err != nil {
			return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("binary %q: %w", name, err))
		}
	}
	if err := validatePackagePath(p.SuiteCommand); err != nil {
		return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("suite command: %w", err))
	}
	if err := p.Tests.Check(); err != nil {
		return Prepared{}, stageError(StageCheckout, summaryPlan, err)
	}
	if p.Startup != nil {
		if err := p.Startup.Validate(); err != nil {
			return Prepared{}, stageError(StageCheckout, summaryPlan, err)
		}
		for key, command := range p.Startup.Commands {
			if p.Binaries[key] != "./"+command {
				return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("startup service %q does not match the candidate command", key))
			}
		}
	}
	if p.WorkDir == "" {
		return Prepared{}, stageError(StageCheckout, summaryPlan, errors.New("work directory is required"))
	}
	workDir, err := filepath.Abs(p.WorkDir)
	if err != nil {
		return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("work directory: %w", err))
	}
	p.WorkDir = workDir
	switch entries, err := os.ReadDir(p.WorkDir); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("work directory: %w", err))
	case len(entries) > 0:
		return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("work directory %s must be missing or empty", p.WorkDir))
	}
	evidenceDir := filepath.Join(p.WorkDir, "evidence")
	candidateBinDir := CandidateBinariesDir(p.WorkDir)
	suiteBinDir := filepath.Join(p.WorkDir, "suite-bin")
	tmpDir := filepath.Join(p.WorkDir, "tmp")
	for _, dir := range []string{evidenceDir, candidateBinDir, suiteBinDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Prepared{}, stageError(StageCheckout, summaryPlan, fmt.Errorf("create %s: %w", dir, err))
		}
	}
	r := &runner{evidenceDir: evidenceDir, download: download}
	binding := Binding{
		CandidateCommit: p.CandidateCommit,
		RequestRevision: p.RequestRevision,
		SuiteCommit:     p.SuiteCommit,
		Artifacts:       map[string]string{},
	}

	candidateDir := filepath.Join(p.WorkDir, "candidate")
	if err := r.checkout(ctx, "candidate", p.CandidateRepo, p.CandidateCommit, candidateDir); err != nil {
		return Prepared{}, stageError(StageCheckout, "Checking out the candidate commit failed.", err)
	}
	moduleDir, err := resolveInside(candidateDir, p.CandidateModule)
	if err != nil {
		return Prepared{}, stageError(StageCheckout, "The candidate commit does not contain the configured module.", fmt.Errorf("candidate module %q: %w", p.CandidateModule, err))
	}
	for name, pkg := range p.Binaries {
		if _, err := resolveInside(moduleDir, pkg); err != nil {
			return Prepared{}, stageError(StageCheckout, "The candidate commit does not contain a configured binary package.", fmt.Errorf("binary %q package %q: %w", name, pkg, err))
		}
	}
	if p.BaseCommit != "" {
		if err := rejectGoWorkFiles(candidateDir, moduleDir); err != nil {
			return Prepared{}, stageError(StageCheckout, "The candidate commit contains a Go workspace file (go.work), which is not allowed.", err)
		}
	}
	if err := record.advance(Progress{Stage: StageBuild}); err != nil {
		return Prepared{}, err
	}
	toolchain, err := r.prepareBuild(ctx, "candidate", moduleDir, p.WorkDir)
	if err != nil {
		return Prepared{}, stageError(StageBuild, summaryCandidateBuild, err)
	}
	var artifactFlags []string
	for _, name := range slices.Sorted(maps.Keys(p.Binaries)) {
		out := filepath.Join(candidateBinDir, name)
		logFile := filepath.Join(r.evidenceDir, "build-"+name+".log")
		if err := candidate.BuildModule(ctx, candidate.BuildSpec{
			SourceDir: candidateDir, ModuleDir: moduleDir, Package: p.Binaries[name], Out: out,
			GOROOT: toolchain.goroot, ModCache: toolchain.modCache, WorkDir: toolchain.workDir,
			BuildCacheDir: buildCacheDir, LogFile: logFile,
		}, (*exec.Cmd).Run); err != nil {
			// The private error carries the end of the compiler's output and
			// the log that holds all of it; the summary builders see does not.
			return Prepared{}, stageError(StageBuild, summaryCandidateBuild,
				fmt.Errorf("build candidate %s: %w%s", name, err, excerptFile(logFile, "build output")))
		}
		digest, err := sha256File(out)
		if err != nil {
			return Prepared{}, stageError(StageBuild, summaryCandidateBuild, err)
		}
		binding.Artifacts[name] = digest
		artifactFlags = append(artifactFlags, "--artifact", name+"="+out)
	}

	if err := record.advance(Progress{Stage: StageCompile}); err != nil {
		return Prepared{}, err
	}
	var suiteBin string
	if p.BaseCommit != "" && p.Tests == TestsWritten {
		suiteBin, err = r.prepareWrittenStudioSuite(ctx, p, buildCacheDir, suiteBinDir)
		if err != nil {
			return Prepared{}, err
		}
	} else {
		suiteDir := filepath.Join(p.WorkDir, "suite")
		if err := r.checkout(ctx, "suite", p.SuiteRepo, p.SuiteCommit, suiteDir); err != nil {
			return Prepared{}, stageError(StageCompile, "Checking out the evaluator suite failed.", err)
		}
		suiteModuleDir, err := resolveInside(suiteDir, p.SuiteModule)
		if err != nil {
			return Prepared{}, stageError(StageCompile, summaryPlan, fmt.Errorf("suite module %q: %w", p.SuiteModule, err))
		}
		if _, err := resolveInside(suiteModuleDir, p.SuiteCommand); err != nil {
			return Prepared{}, stageError(StageCompile, summaryPlan, fmt.Errorf("suite command %q: %w", p.SuiteCommand, err))
		}
		// Both sources build with the suite module's dependencies. Keep its
		// full checkout so a declaration can replace a module with a sibling.
		suiteToolchain, err := r.prepareBuild(ctx, "suite", suiteModuleDir, p.WorkDir)
		if err != nil {
			return Prepared{}, stageError(StageCompile, summarySuiteBuild, err)
		}
		suiteBin = filepath.Join(suiteBinDir, "suite")
		suiteLog := filepath.Join(r.evidenceDir, "build-suite.log")
		if err := candidate.BuildModule(ctx, candidate.BuildSpec{
			SourceDir: suiteDir, ModuleDir: suiteModuleDir, Package: p.SuiteCommand, Out: suiteBin,
			GOROOT: suiteToolchain.goroot, ModCache: suiteToolchain.modCache, WorkDir: suiteToolchain.workDir,
			BuildCacheDir: buildCacheDir, LogFile: suiteLog,
		}, (*exec.Cmd).Run); err != nil {
			// As for the candidate: compiler output goes only into the private error.
			return Prepared{}, stageError(StageCompile, summarySuiteBuild,
				fmt.Errorf("build suite: %w%s", err, excerptFile(suiteLog, "build output")))
		}
	}
	return Prepared{
		Binding:            binding,
		SuiteBin:           suiteBin,
		CandidateModuleDir: moduleDir,
		ArtifactFlags:      artifactFlags,
		EvidenceDir:        evidenceDir,
		TmpDir:             tmpDir,
		runner:             r,
	}, nil
}

// Error returns the step, the summary and the full error.
func (e *StageError) Error() string {
	return fmt.Sprintf("%s: %s %v", e.Stage, e.Summary, e.Err)
}

// Unwrap returns the full error.
func (e *StageError) Unwrap() error {
	return e.Err
}

// runPrepared is Run after Prepare: it describes and runs the suite prep
// built for p, both with the environment ProgramEnv gives p's test program
// from environ, then assembles the report and saves it in p.ReportDir.
func runPrepared(
	ctx context.Context, p Plan, prep Prepared, environ []string, values map[string]string, record ProgressRecorder,
) (Report, error) {
	r, binding, suiteBin, artifactFlags := prep.runner, prep.Binding, prep.SuiteBin, prep.ArtifactFlags
	env := ProgramEnv(p, environ, prep.TmpDir)
	if err := record.advance(Progress{Stage: StageDescribe}); err != nil {
		return Report{}, err
	}
	declaration, err := r.describe(ctx, env, suiteBin)
	if err != nil {
		return Report{}, stageError(StageDescribe, "The evaluator suite did not describe its scenarios.", err)
	}
	declared := Suite{ID: declaration.ID, Environment: declaration.Environment}
	for _, scenario := range declaration.Scenarios {
		declared.Scenarios = append(declared.Scenarios, Scenario{ID: scenario.ID, Holdout: slices.Contains(scenario.Tags, holdoutTag)})
	}
	binding.SuiteID, binding.Environment = declared.ID, declared.Environment
	total := len(declared.Scenarios)
	step := StageSuite
	if p.Startup != nil {
		step = StageStartup
	}
	if err := record.advance(Progress{Stage: step, ScenarioTotal: &total}); err != nil {
		return Report{}, err
	}
	launch, err := prepareLaunchInvocation(ctx, p.Startup, prep, values)
	if err != nil {
		return Report{}, err
	}
	evidence, exit, err := r.runSuite(ctx, env, suiteBin, artifactFlags, launch, func() error {
		return record.advance(Progress{Stage: StageSuite, ScenarioTotal: &total})
	})
	if err != nil {
		if errors.Is(err, errStartupReadinessUnconfirmed) {
			return Report{}, stageError(StageSuite, "The suite did not confirm that the approved services started.", err)
		}
		var step *StageError
		if errors.As(err, &step) && step.Startup != nil {
			return Report{}, err
		}
		return Report{}, stageError(StageSuite, "The evaluator suite ended without a report.", err)
	}
	if err := record.advance(Progress{Stage: StageReport, ScenarioTotal: &total}); err != nil {
		return Report{}, err
	}
	report, err := Assemble(binding, declared, evidence, exit)
	if err != nil {
		return Report{}, stageError(StageReport, "The evaluator suite's report does not match its declaration or the binaries it was given.", err)
	}
	if err := writeReport(p.ReportDir, report); err != nil {
		return Report{}, stageError(StageReport, "Saving the verification report failed.", err)
	}
	return report, nil
}

// resolveInside resolves rel, a path relative to the directory root, following
// every symbolic link in root and rel, and returns the resolved path. It fails
// when the path does not exist or is not root itself or inside it, so a
// committed link cannot point a build at source outside the commit the report
// names.
func resolveInside(root, rel string) (string, error) {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", root, err)
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(base, rel))
	if err != nil {
		return "", err
	}
	inner, err := filepath.Rel(base, dir)
	if err != nil || !filepath.IsLocal(inner) {
		return "", fmt.Errorf("resolves to %s, outside %s", dir, base)
	}
	return dir, nil
}

// validatePackagePath rejects a Go package argument that is not "." or a
// "./"-relative directory, such as a standard library import path or a go
// build flag, before it reaches `go build`.
func validatePackagePath(pkg string) error {
	if pkg != "." && !strings.HasPrefix(pkg, "./") {
		return fmt.Errorf("package path %q must be \".\" or start with \"./\"", pkg)
	}
	return nil
}

// ValidateArtifactName returns an error unless name can serve both as the
// artifact ID passed to the suite as --artifact name=path and as one file name
// inside WorkDir/candidate-bin and WorkDir/evidence: non-empty, not . or ..,
// and free of /, \, = and NUL.
func ValidateArtifactName(name string) error {
	switch {
	case name == "", name == ".", name == "..":
		return fmt.Errorf("binary name %q is not a valid artifact name", name)
	case strings.ContainsAny(name, "/\\=\x00"):
		return fmt.Errorf("binary name %q must not contain /, \\, = or NUL", name)
	}
	return nil
}

// checkout clones repo into dir and checks out commit, detached. The source
// repository is only read; clone hooks and templates are disabled. Its git
// commands run without the variables that point git at another repository
// (gitenv.WithoutRedirects), so only repo and dir are ever used, whatever
// repository the process's own environment names. Every other variable
// stays, protocol, identity and credential settings among them, because a
// plan's repository may be remote (highbay verify -candidate-repo <url>).
func (r *runner) checkout(ctx context.Context, label, repo, commit, dir string) error {
	env := gitenv.WithoutRedirects(os.Environ())
	if err := r.run(ctx, "clone-"+label, "", env, (*exec.Cmd).Run, "git", "-c", "core.hooksPath=/dev/null",
		"clone", "--quiet", "--no-checkout", "--template=", repo, dir); err != nil {
		return fmt.Errorf("check out %s: %w", label, err)
	}
	if err := r.run(ctx, "checkout-"+label, dir, env, (*exec.Cmd).Run, "git", "-c", "core.hooksPath=/dev/null",
		"-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", commit+"^{commit}"); err != nil {
		return fmt.Errorf("check out %s: %w", label, err)
	}
	if err := r.run(ctx, "head-"+label, dir, env, (*exec.Cmd).Run, "git", "rev-parse", "HEAD"); err != nil {
		return fmt.Errorf("check out %s: %w", label, err)
	}
	head, err := os.ReadFile(filepath.Join(r.evidenceDir, "head-"+label+".stdout"))
	if err != nil {
		return fmt.Errorf("read %s head: %w", label, err)
	}
	if got := strings.TrimSpace(string(head)); got != commit {
		return fmt.Errorf("check out %s: HEAD does not match the requested commit; diagnostic output is private in %s",
			label, filepath.Join(r.evidenceDir, "head-"+label+".stdout"))
	}
	return nil
}

// describe reads the scenario declarations before launch.
func (r *runner) describe(ctx context.Context, env []string, suiteBin string) (suite.Declaration, error) {
	if err := r.run(ctx, "describe", "", env, (*exec.Cmd).Run, suiteBin, "--describe"); err != nil {
		return suite.Declaration{}, fmt.Errorf("describe suite: %w", err)
	}
	var d suite.Declaration
	if err := decodeFile(filepath.Join(r.evidenceDir, "describe.stdout"), &d); err != nil {
		return suite.Declaration{}, fmt.Errorf("decode suite declaration: malformed output; diagnostic output is private in %s",
			filepath.Join(r.evidenceDir, "describe.stdout"))
	}
	return d, nil
}

// runSuite runs the suite with env and returns its eval.Report and exit
// status. The suite and the candidates it starts run in the caller's process
// group, which stops and reaps them (highbay verify-run supervise owns that
// group).
// Cancellation sends SIGTERM to the suite so it can stop its candidates and
// report what it has; it is killed after suiteStopGrace. A report is decoded
// whatever the outcome; a canceled or abnormal end gets exit status -1 and
// never passes. Only a missing or undecodable report is an error.
func (r *runner) runSuite(
	ctx context.Context, env []string, suiteBin string, artifactFlags []string, launch *launchInvocation,
	onReady func() error,
) (eval.Report, int, error) {
	stdout, stderr, err := r.outputs("suite")
	if err != nil {
		return eval.Report{}, 0, err
	}
	defer stdout.Close()
	defer stderr.Close()
	args := artifactFlags
	if launch != nil {
		args = slices.Concat(args, []string{"--launch-setup", launch.file})
	}
	cmd := exec.CommandContext(ctx, suiteBin, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Cancellation asks the suite to stop its candidates and report; it gets
	// suiteStopGrace before it is killed. The suite and whatever it starts
	// stay in the caller's process group, which owns their cleanup.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = suiteStopGrace
	runErr := runSuiteCommand(cmd, launch, onReady)
	if errors.Is(runErr, errStartupReadinessUnconfirmed) {
		return eval.Report{}, 0, runErr
	}
	var result struct {
		eval.Report
		StartupFailure *suite.StartupFailure `json:"startup_failure"`
	}
	decodeErr := decodeFile(filepath.Join(r.evidenceDir, "suite.stdout"), &result)
	exit := 0
	var exitErr *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exitErr):
		exit = exitErr.ExitCode()
	default:
		if launch != nil && ctx.Err() == nil {
			return eval.Report{}, 0, runErr
		}
		// Canceled or otherwise not a clean exit: whatever the suite reported
		// is kept, and the verification can never pass.
		exit = -1
	}
	if decodeErr != nil {
		if runErr != nil {
			return eval.Report{}, 0, fmt.Errorf("suite ended without a decodable report: %w; diagnostic output is private in %s and %s",
				runErr, stdout.Name(), stderr.Name())
		}
		return eval.Report{}, 0, fmt.Errorf("suite ended without a decodable report: malformed output; diagnostic output is private in %s and %s",
			stdout.Name(), stderr.Name())
	}
	if result.StartupFailure != nil {
		if launch == nil || exit == 0 || !launch.validFailure(*result.StartupFailure) {
			return eval.Report{}, 0, errors.New("suite returned an invalid startup failure")
		}
		return eval.Report{}, exit, startupStageError(*result.StartupFailure, errors.New("see the private suite diagnostics"))
	}
	return result.Report, exit, nil
}

// run runs one command with its stdout and stderr in evidence files named by
// label. Only the fixed operation, wrapped process cause and evidence filename
// leave this owner: child output may contain operator credentials. env, when
// non-nil, replaces the inherited environment.
func (r *runner) run(
	ctx context.Context, label, dir string, env []string, run func(*exec.Cmd) error,
	name string, args ...string,
) error {
	stdout, stderr, err := r.outputs(label)
	if err != nil {
		return err
	}
	defer stdout.Close()
	defer stderr.Close()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := run(cmd); err != nil {
		return fmt.Errorf("%s: %w; diagnostic output is private in %s", label, err, stderr.Name())
	}
	return nil
}

// outputs creates the evidence files for one command.
func (r *runner) outputs(label string) (*os.File, *os.File, error) {
	stdout, err := os.Create(filepath.Join(r.evidenceDir, label+".stdout"))
	if err != nil {
		return nil, nil, fmt.Errorf("create evidence file: %w", err)
	}
	stderr, err := os.Create(filepath.Join(r.evidenceDir, label+".stderr"))
	if err != nil {
		_ = stdout.Close()
		return nil, nil, fmt.Errorf("create evidence file: %w", err)
	}
	return stdout, stderr, nil
}

// prepareBuild downloads the selected module's dependencies and resolves its
// toolchain using the operator's settings. The following offline compile uses
// the same module with GOWORK=off. Command output stays in private evidence.
func (r *runner) prepareBuild(
	ctx context.Context, label, moduleDir, workDir string,
) (buildToolchain, error) {
	env := append(gitenv.WithoutRedirects(os.Environ()), "GOWORK=off")
	downloadEnv := gitenv.WithPackedFetches(env)
	if err := r.run(ctx, "go-mod-download-"+label, moduleDir, downloadEnv, r.download, "go", "mod", "download"); err != nil {
		return buildToolchain{}, fmt.Errorf("download %s modules: %w", label, err)
	}
	if err := r.run(ctx, "go-env-"+label, moduleDir, env, (*exec.Cmd).Run, "go", "env", "GOROOT", "GOMODCACHE"); err != nil {
		return buildToolchain{}, fmt.Errorf("resolve %s toolchain: %w", label, err)
	}
	out, err := os.ReadFile(filepath.Join(r.evidenceDir, "go-env-"+label+".stdout"))
	if err != nil {
		return buildToolchain{}, fmt.Errorf("read toolchain: %w", err)
	}
	lines := strings.Fields(string(out))
	if len(lines) != 2 {
		return buildToolchain{}, fmt.Errorf("resolve %s toolchain: malformed Go settings output; diagnostic output is private in %s",
			label, filepath.Join(r.evidenceDir, "go-env-"+label+".stdout"))
	}
	toolchain := buildToolchain{
		goroot: lines[0], modCache: lines[1], workDir: filepath.Join(workDir, "build-home-"+label),
	}
	if err := os.MkdirAll(toolchain.workDir, 0o700); err != nil {
		return buildToolchain{}, fmt.Errorf("create build home: %w", err)
	}
	return toolchain, nil
}

// runDownload owns the command's group for a caller with no executor group.
// When a download is canceled, it lets Git remove its locks before draining
// any processes the command left behind.
func runDownload(cmd *exec.Cmd) error {
	runErr, stopErr := procgroup.Run(cmd, syscall.SIGTERM, DownloadStopGrace, downloadDrainTimeout)
	return errors.Join(runErr, stopErr)
}

// excerptFile returns the end of the evidence file at path, described as
// what, for an error message: a note of truncation, the file's path, and its
// last maxErrorExcerpt bytes. It returns "" when the file is missing, empty
// or unreadable, so an error never points at output that was not written.
func excerptFile(path, what string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	start := max(info.Size()-maxErrorExcerpt, 0)
	b := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(b, start); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	note := ""
	if start > 0 {
		note = " (last " + strconv.Itoa(maxErrorExcerpt) + " bytes)"
	}
	return "\n" + what + note + ", full output in " + path + ":\n" + strings.TrimSpace(string(b))
}

// decodeFile decodes one JSON value from a file.
func decodeFile(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(f).Decode(v)
}

// writeReport saves the report as <ReportDir>/<digest>.json.
func writeReport(dir string, r Report) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create report directory: %w", err)
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, r.Digest+".json"), b, 0o600)
}

// sha256File returns the lowercase hex SHA-256 of a file.
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// stageError wraps err as the *StageError Run returns.
func stageError(stage Stage, summary string, err error) error {
	return &StageError{Stage: stage, Summary: summary, Err: err}
}

// advance makes a progress write failure a safe failure of the stage about to start.
func (record ProgressRecorder) advance(progress Progress) error {
	if record == nil {
		return nil
	}
	if err := record(progress); err != nil {
		return stageError(progress.Stage, "Saving verification progress failed.", err)
	}
	return nil
}
