// This file prepares the required tests in a working copy, judges the copy
// against a Story, and records an accepted copy as a commit on its build
// branch.
//
// Only files inside the test module may change. A check requires the copy to
// have the build's tests branch checked out with no Git operation in progress,
// and measures the copy's changes from the build's base commit, so the test
// writer's own commits on the branch count as changes too.
package testwriter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

type (
	// Suite locates the project's evaluator suite: the Go module holding the
	// evaluation design, its generated gen/ folder and the test writer's
	// scenario hooks, and the suite command in it that follows Highbay's suite
	// command contract (verify/suite). A highbay init starter has Module "eval"
	// and Command names the program the generator writes in every Highbay
	// test module (designeval.SuiteCommandPackage).
	Suite struct {
		// Module is the module's slash-separated path relative to the
		// project folder.
		Module string
		// Command is the suite command's package relative to Module: "." or
		// a path starting with "./".
		Command string
		// DesignDeps supplies the agreed dependency digests for the base's
		// authored contract, which is staged beside the evaluator module.
		DesignDeps map[string]string
	}

	// Checker prepares and checks test writers' working copies. Its methods
	// may be called concurrently, but not for the same working copy.
	Checker struct {
		// evaluator generates the required tests; its owner closes it.
		evaluator *designeval.Evaluator
		// workDir is the owner's private folder, outside every project, that
		// holds check scratch and, by default, the checks' private compiler
		// cache. The owner removes it after the last call.
		workDir string
		// buildCacheDir is supplied by the project owner, or empty for the
		// private cache under workDir. Removing check scratch never removes it.
		buildCacheDir string
		// build and list run a check's two steps that compile and run the
		// author's code: candidate.BuildModule and candidate.Output, each through
		// runInGroup. Tests wrap them with stand-ins that sleep.
		build func(context.Context, candidate.BuildSpec, func(*exec.Cmd) error) error
		list  func(context.Context, candidate.Artifact, candidate.Spec, int, func(*exec.Cmd) error) ([]byte, error)
		// download downloads, with the go command goBin, the dependencies of
		// the module in dir, running the go command through run:
		// downloadDependencies, for which tests stand in so that they need no
		// network.
		download func(ctx context.Context, goBin, dir string, run func(*exec.Cmd) error) error
		// buildLimit and listLimit bound those two steps: buildProgramLimit
		// and listTestsLimit, which tests shorten.
		buildLimit, listLimit time.Duration
	}

	// Verdict is Check's judgment of one working copy against a Story.
	Verdict struct {
		// Findings lists what the test writer must change, in the order the
		// check found them; it is empty exactly when the copy is accepted.
		Findings []Finding
		// DeclaredScenarios are the exact IDs listed from the checked tree,
		// set when the structural check succeeds. The report owner uses them
		// to validate writer statements without another program execution.
		DeclaredScenarios []string
		// copy is the working copy that was judged.
		copy WorkingCopy
		// tree is the git tree that was built and described: the copy's
		// files, as a commit would hold them, with the Story table and the
		// generated folder written again from the Story. It is set exactly
		// when Findings is empty; Record commits it.
		tree string
		// tip is the commit of the tests branch that the check staged the
		// copy's files on, read once when the check began. It is set exactly
		// when Findings is empty, and Record records only on it.
		tip string
	}

	// Finding is one reason a working copy is not accepted, worded for the
	// test writer.
	Finding struct {
		// Kind is what failed.
		Kind FindingKind
		// Message says what failed and how, quoting the tool's output, at
		// most maxFindingBytes long.
		Message string
	}

	// FindingKind names the step of the check that failed.
	FindingKind string

	// AuthorError is a failure of Prepare or Record that the working copy's
	// author can fix: generation failed on module files, a module path cannot
	// be opened/read, or the copy left its branch before recording.
	// Finding states the recovery with paths relative to the working copy.
	// Callers find it with errors.As; other errors retain operational causes.
	AuthorError struct {
		// Finding is what the author must change, with paths relative to the
		// working copy.
		Finding Finding
		// cause is the underlying failure, kept for errors.Is and traces.
		cause error
	}

	// BranchMovedError is Record's refusal when the tests branch no longer
	// points at the commit the check started from, read successfully in
	// both places, so the verdict no longer applies. Record wrote nothing.
	// The tests may be sound and the copy is unchanged: reporting again
	// checks it on the branch's new commit. Callers find it with errors.As.
	BranchMovedError struct {
		// Branch is the tests branch.
		Branch string
		// From is the commit the check staged the copy's files on.
		From string
		// To is the commit the branch was read at instead.
		To string
	}

	// toolchain is the Go toolchain and module cache a check builds with.
	toolchain struct {
		// goroot is the resolved toolchain root.
		goroot string
		// modCache is the module cache the toolchain downloads into.
		modCache string
	}
)

const (
	// FindingGeneration means the required tests could not be generated from
	// the Story with the copy's suite module, for example because its design
	// does not compile, does not declare exactly one evaluation suite, or a
	// folder stands where Highbay writes the module's Story table.
	FindingGeneration FindingKind = "generation"
	// FindingDependencies means the suite module's dependencies could not be
	// downloaded from its go.mod and go.sum, and the cause may be in the
	// author's changes to them (dependencyFailure).
	FindingDependencies FindingKind = "dependencies"
	// FindingBuild means the suite command does not compile, for example
	// because a required hook method is missing. The message quotes the
	// compiler, which names the method.
	FindingBuild FindingKind = "build"
	// FindingListing means the suite command's --describe failed or did not
	// print exactly one suite declaration on standard output.
	FindingListing FindingKind = "listing"
	// FindingMissingScenario means the suite command does not declare a
	// scenario the Story requires. The message names the scenario, its flow
	// and its hook method.
	FindingMissingScenario FindingKind = "missing_scenario"
	// FindingCoverageReference means a report statement names a scenario
	// absent from the exact test program the check listed.
	FindingCoverageReference FindingKind = "coverage_reference"
	// FindingOutsideModule means a file outside the test module differs
	// from the copy's base. The message names the file, the base commit and
	// the required working-copy contents without a Git recipe.
	FindingOutsideModule FindingKind = "outside_module"
	// FindingHiddenTag means a declared scenario is tagged holdout. Tests in
	// files the builder can read are not hidden.
	FindingHiddenTag FindingKind = "hidden_tag"
	// FindingWorkingCopy means the test writer's working copy is not on the
	// build's tests branch, has a Git operation in progress, or its tip no
	// longer belongs to that build. The message names the copy's state and
	// tells the test writer to put its test
	// files uncommitted on the build's tests branch and report again.
	FindingWorkingCopy FindingKind = "working_copy"

	// buildProgramLimit bounds one build of the test program. It
	// compiles the test module and its dependencies with an empty or warm
	// build cache, which takes a few minutes at most for a starter's
	// dependencies; ten leaves room for a slower machine while still
	// leaving the whole check room to finish.
	buildProgramLimit = 10 * time.Minute
	// listTestsLimit bounds one run of the test program's --describe, which
	// declares the scenarios without running any: it should take well under
	// a second, so sixty seconds is reached only by a program that waits on
	// something while starting.
	listTestsLimit = 60 * time.Second
	// maxOutsideFindings bounds how many changed files outside the test
	// module a verdict names one by one; one more finding counts the rest.
	maxOutsideFindings = 20
	// holdoutTag is the scenario tag that marks a hidden test.
	holdoutTag = "holdout"

	// maxFindingBytes bounds one finding's message.
	maxFindingBytes = 8 << 10
	// maxDeclarationBytes bounds what --describe may print.
	maxDeclarationBytes = 1 << 20
	// groupStopGrace bounds how long a canceled build or listing gets to
	// exit, and how long its process group may take to empty.
	groupStopGrace = 10 * time.Second
)

// ErrGeneration and ErrWriteGenerated mark the two steps of Prepare and Check
// that write the required tests, for a failure the copy's author cannot fix.
// Callers tell them apart with errors.Is to say what failed.
var (
	// ErrGeneration marks a failure of the generator itself: while it
	// prepared or removed its own files, started its program or read its
	// output, or because ctx ended; or Story
	// flows that map to the same scenario or hook. It wraps the evaluator's
	// error, from which designeval.GenerationDiagnostic derives the
	// caller-safe text.
	ErrGeneration = errors.New("generate the required tests")
	// ErrWriteGenerated marks a failure to write the test module's Story
	// table, or to replace its generated folder after generation succeeded,
	// for example because the disk is full or the module cannot be written.
	// Its text names files only inside the module, apart from absolute paths
	// that WithoutAbsolutePaths removes.
	ErrWriteGenerated = errors.New("write the generated folder")
)

// errTableIsFolder reports a folder at the path of the test module's Story
// table, which writeStoryTests cannot replace.
var errTableIsFolder = errors.New("a folder is at the Story table's path")

// ErrDependencies reports that the test module's dependencies could not be
// downloaded where Highbay runs, for a cause that is not in the author's
// changes: the module's go.mod and go.sum are the ones of the copy's base, or
// the base's own could not be downloaded either (dependencyFailure). The
// download's output is withheld, so the error's text holds only what Highbay
// decided and the base commit; the user finds the cause by running the
// download where Highbay runs.
var ErrDependencies = errors.New("the test module's dependencies could not be downloaded where Highbay runs")

// absolutePath matches an absolute file path where a word starts: a slash at
// the start of a line or after a space, a quote, a parenthesis, a bracket, an
// equals sign or a comma, followed by a name character, up to the next
// space, quote, parenthesis, bracket, comma or colon (so a compiler's
// file.go:12:3 keeps its line and column). A URL's slashes follow a colon or
// another slash, an import path starts with a name, and a relative path with
// a name or a dot, so none of them matches.
var absolutePath = regexp.MustCompile(`(?m)(^|[\s"'(\[=,])/[A-Za-z0-9_.~+@-][^\s"'()\[\],:]*`)

// ErrLinkedFolder refuses a suite module reached through a symbolic link.
// Prepare and Check read and write the module only through real folders from
// the working copy's root, so a link the copy's author places on the way
// cannot lead them outside the copy, for example into the project.
var ErrLinkedFolder = errors.New("the suite module must be reached through real folders, not a symbolic link")

// NewChecker returns a Checker that generates with evaluator and works in
// workDir, a private folder its owner keeps outside every project and
// removes after the Checker's last call. Nothing is created until a call
// needs it.
func NewChecker(evaluator *designeval.Evaluator, workDir string) *Checker {
	return &Checker{
		evaluator:  evaluator,
		workDir:    workDir,
		build:      candidate.BuildModule,
		list:       candidate.Output,
		download:   downloadDependencies,
		buildLimit: buildProgramLimit,
		listLimit:  listTestsLimit,
	}
}

// NewCheckerWithCache returns a checker with independent scratch and an
// owner-retained Go package cache. The owner supplies an absolute trusted cache
// outside source and scratch folders, shared only on one local filesystem.
// Removing workDir after the last check leaves the cache intact. Construction
// creates no files and rejects an empty or unresolved cache path.
func NewCheckerWithCache(
	evaluator *designeval.Evaluator, workDir, buildCacheDir string,
) (*Checker, error) {
	if !filepath.IsAbs(buildCacheDir) {
		return nil, errors.New("test compiler build cache directory must be absolute")
	}
	cache, err := abspath.EvalMissing(buildCacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolve test compiler build cache directory: %w", err)
	}
	c := NewChecker(evaluator, workDir)
	c.buildCacheDir = cache
	return c, nil
}

// Record commits an accepted verdict's tree, exactly the files Check built
// and described, on branch in the working copy's repository with message and
// the user's own git identity, never signed and with hooks disabled, and
// returns the commit. checkedTip is the full commit ID the caller checked
// with CheckBuildCommit. It must be the commit Check staged the copy's files
// on, and the commit uses exactly that parent; the branch must still point at
// it when Record moves it. The message carries no attribution. When the branch
// already holds that tree, as when the copy did not change since the last
// record, it returns the branch's commit and makes none, after a last read
// confirms that the tip still equals checkedTip. Edits made after Check are
// not recorded. BranchMovedError marks a checkedTip other than Check's, or a
// branch read at another commit: nothing is written. AuthorError marks a copy
// that left its branch, an index entry staged in a version that matches
// neither the checked tip nor the recorded files (recording would replace the
// index and drop it), or a Git operation the author can fix. Other errors,
// such as a failed read of the branch, preserve operational causes;
// if the reference was published but its index could not be updated, both the
// returned commit and error name that publication. Empty branch, checkedTip
// or message, and a verdict not made by Check or with findings are refused.
func Record(
	ctx context.Context, v Verdict, branch, checkedTip, message string,
) (string, error) {
	if !v.Accepted() {
		return "", errors.New("record: the verdict has findings; only an accepted working copy is recorded")
	}
	if v.tree == "" {
		return "", errors.New("record: the verdict did not come from Check")
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("record: the branch is empty")
	}
	if strings.TrimSpace(checkedTip) == "" {
		return "", errors.New("record: the checked tip is empty")
	}
	if strings.TrimSpace(message) == "" {
		return "", errors.New("record: the commit message is empty")
	}
	tip, err := v.copy.requireCommit(ctx, checkedTip)
	if err != nil {
		return "", err
	}
	if tip != checkedTip {
		return "", errors.New("record: the checked tip must be a full commit ID")
	}
	if checkedTip != v.tip {
		return "", &BranchMovedError{Branch: branch, From: v.tip, To: checkedTip}
	}
	rawBranch, facts, err := v.copy.readFacts(ctx)
	if err != nil {
		return "", err
	}
	if facts.Detached || rawBranch != branch || facts.Operation != "none" {
		return "", &AuthorError{Finding: workingCopyFinding(branch, facts)}
	}
	return commitTree(ctx, v.copy, "refs/heads/"+branch, v.tree, checkedTip, message)
}

// WithoutAbsolutePaths replaces every absolute file path in text with
// <absolute path>, leaving URLs, import paths and relative paths such as
// ./gen/cmd/shop-evals as they are. Every finding and every reason a check
// gives passes through it, so no path of Highbay's folders or of the user's
// machine reaches the test writer, the builder or the page.
func WithoutAbsolutePaths(text string) string {
	return absolutePath.ReplaceAllString(text, "${1}<absolute path>")
}

// Prepare writes the required tests for stories into the working copy on
// branch at base: it first verifies that the copy has branch checked out with
// no Git operation in progress, then renders the copy's
// suite module's Story table (designeval.StoryTestsPath) from stories, runs
// the design evaluator's generator on the module with it (comparing any
// dependency failure against base), and writes the table and replaces the
// module's gen/ folder (and its AGENTS_QUICKSTART.md) with the result. The
// table is a source file of the module's design, so the test writer's own
// regeneration of the module keeps the required tests. It returns the required
// scenarios, one per finished flow, named as designeval.StoryScenarios names
// them. The project folder is not touched: the module is opened one real
// folder at a time from the project folder through the copy, and a symbolic
// link on the way is refused, naming it, before anything is read or written.
//
// A failure the copy's author can fix is an *AuthorError carrying the finding
// Check would give, worded relative to the copy (including FindingWorkingCopy
// when the copy is off branch or has a Git operation in progress); a symbolic
// link on the way also wraps ErrLinkedFolder. Any
// other error is a failure the author cannot fix. Two are marked so a caller
// can say what failed: ErrGeneration, when the generator failed (the context
// ended, or it failed while preparing its own files), and ErrWriteGenerated,
// when the generated folder could not be written. A third is ErrDependencies: generation failed while loading the
// module's dependencies, and they cannot be downloaded where Highbay runs for a
// cause outside the author's changes since base (loadFailure). A staging
// folder that an interrupted publication left in the module is removed and
// never a failure (publish).
func (c *Checker) Prepare(
	ctx context.Context, wc WorkingCopy, s Suite, branch, base string, stories []designeval.StorySummary,
) ([]designeval.StoryScenario, error) {
	if err := errors.Join(wc.opened(), s.validate()); err != nil {
		return nil, err
	}
	if strings.TrimSpace(branch) == "" {
		return nil, errors.New("prepare: the build's tests branch is empty")
	}
	baseCommit, err := wc.requireCommit(ctx, base)
	if err != nil {
		return nil, err
	}
	rawBranch, facts, err := wc.readFacts(ctx)
	if err != nil {
		return nil, err
	}
	if facts.Detached || rawBranch != branch || facts.Operation != "none" {
		return nil, &AuthorError{Finding: workingCopyFinding(branch, facts)}
	}
	rel, err := filepath.Rel(wc.dir, wc.project)
	if err != nil {
		return nil, err
	}
	projectRel := filepath.ToSlash(rel)
	modulePath := path.Join(projectRel, s.Module)
	closure, err := readBaseContractClosure(ctx, wc, baseCommit, projectRel, s.DesignDeps)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrGeneration, err)
	}
	return c.generate(ctx, wc, baseCommit, filepath.Dir(wc.dir), filepath.Base(wc.dir), modulePath, s, closure, stories)
}

// Check judges the working copy on branch against stories and base without
// trusting its author. It first verifies that the copy has branch checked out
// with no Git operation in progress, then snapshots the copy's files as a
// commit would hold them into a private folder, compares them with base,
// writes the suite module's Story table there again from the stories (so the
// author cannot change what is required) and generates its folder with it,
// downloads the module's dependencies, compiles the generated suite command with
// candidate.BuildModule, lists the scenarios it declares by running its --describe
// with candidate.Output, reading standard output alone, each in its own
// process group, and compares them with the required ones by the generator's
// own names.
//
// The verdict is accepted, or carries findings for the first step the
// author's files failed: a working copy not on branch or with a Git operation
// in progress (FindingWorkingCopy), each file changed outside the test module,
// the generation (including a module that does not declare exactly one
// evaluation suite), dependencies, the build (quoting the compiler, which
// names a missing hook method), the listing, or each declared scenario
// tagged holdout and each required scenario not declared. A build that does
// not finish within buildProgramLimit, or a listing within listTestsLimit,
// is a finding too. No finding holds an absolute path
// (WithoutAbsolutePaths). The working copy itself is not written. Errors are
// failures that say nothing about the author's work: ctx ended, the module's
// dependencies cannot be downloaded where Highbay runs for a cause outside the
// author's changes (ErrDependencies), or git, the file system or the build's
// process cleanup failed. ctx bounds the whole check.
//
// The author's code runs as an ordinary process of the user, with the user's
// file and network access. In its own folders, only time bounds what it
// writes: what the build writes to its log and to the build cache in the
// Checker's folder within its limit, and what --describe writes to its
// standard error and its state folder within its own. Its standard output is
// kept in memory, at most 1 MiB. The check's own folder, holding that log,
// standard error and state, is removed when Check returns; the build cache
// stays until the owner removes the Checker's folder.
func (c *Checker) Check(
	ctx context.Context, wc WorkingCopy, s Suite, branch, base string, stories []designeval.StorySummary,
) (_ Verdict, err error) {
	if err := errors.Join(wc.opened(), s.validate()); err != nil {
		return Verdict{}, err
	}
	if strings.TrimSpace(branch) == "" {
		return Verdict{}, errors.New("check: the build's tests branch is empty")
	}
	baseCommit, err := wc.requireCommit(ctx, base)
	if err != nil {
		return Verdict{}, err
	}
	rawBranch, facts, err := wc.readFacts(ctx)
	if err != nil {
		return Verdict{}, err
	}
	if facts.Detached || rawBranch != branch || facts.Operation != "none" {
		return Verdict{Findings: []Finding{workingCopyFinding(branch, facts)}, copy: wc}, nil
	}
	// The branch is read once: the copy's files are staged on this commit,
	// and Record records only on it.
	tip, err := wc.requireCommit(ctx, "refs/heads/"+branch)
	if err != nil {
		return Verdict{}, err
	}
	if err := os.MkdirAll(c.workDir, 0o700); err != nil {
		return Verdict{}, fmt.Errorf("create the check folder: %w", err)
	}
	tmp, err := os.MkdirTemp(c.workDir, "check-*")
	if err != nil {
		return Verdict{}, fmt.Errorf("create the check folder: %w", err)
	}
	keep := false
	defer func() {
		if keep {
			err = fmt.Errorf("%w; %s is kept because processes the check started may still use it", err, tmp)
			return
		}
		err = errors.Join(err, candidate.RemoveStore(filepath.Join(tmp, "store")), os.RemoveAll(tmp))
	}()
	index, src := filepath.Join(tmp, "index"), filepath.Join(tmp, "src")
	if err := stageCopy(ctx, wc, tip, index, src); err != nil {
		return Verdict{}, err
	}
	rel, err := filepath.Rel(wc.dir, wc.project)
	if err != nil {
		return Verdict{}, err
	}
	projectRel := filepath.ToSlash(rel)
	modulePath := path.Join(projectRel, s.Module)
	changed, err := changedSince(ctx, wc, index, baseCommit)
	if err != nil {
		return Verdict{}, err
	}
	if findings := outsideModule(changed, modulePath, baseCommit); len(findings) > 0 {
		return Verdict{Findings: findings, copy: wc}, nil
	}
	goWorkPath, err := findGoWorkInTree(src)
	if err != nil {
		return Verdict{}, err
	}
	if goWorkPath != "" {
		return Verdict{Findings: []Finding{{
			Kind: FindingBuild,
			Message: fmt.Sprintf("Go workspace file %s is not allowed in a Studio build; remove it from your working copy and report again.",
				goWorkPath),
		}}, copy: wc}, nil
	}
	closure, err := readBaseContractClosure(ctx, wc, baseCommit, projectRel, s.DesignDeps)
	if err != nil {
		return Verdict{}, fmt.Errorf("%w: %w", ErrGeneration, err)
	}
	source := gitread.NewModuleSource(ctx, wc.gitDir, projectRel, baseCommit)
	defer func() { err = errors.Join(err, source.Close()) }()
	closure.Source = source
	required, err := c.generate(ctx, wc, baseCommit, src, ".", modulePath, s, closure, stories)
	if author := (*AuthorError)(nil); errors.As(err, &author) {
		return Verdict{Findings: []Finding{author.Finding}, copy: wc}, nil
	}
	if err != nil {
		return Verdict{}, err
	}
	tree, err := writeTree(ctx, wc, index, src)
	if err != nil {
		return Verdict{}, err
	}
	compileSrc, err := stageStrippedStudioCompileRoot(ctx, tmp, projectRel, modulePath, closure, src)
	if author := (*AuthorError)(nil); errors.As(err, &author) {
		return Verdict{Findings: []Finding{author.Finding}, copy: wc}, nil
	}
	if err != nil {
		return Verdict{}, err
	}
	declared, findings, err := c.listScenarios(
		ctx, wc, baseCommit, tmp, compileSrc, modulePath, s.Command, closure, &keep,
	)
	if err != nil {
		return Verdict{}, err
	}
	if len(findings) > 0 {
		return Verdict{Findings: findings, copy: wc}, nil
	}
	ids := make([]string, 0, len(declared))
	for _, sc := range declared {
		ids = append(ids, sc.ID)
		if slices.Contains(sc.Tags, holdoutTag) {
			findings = append(findings, Finding{Kind: FindingHiddenTag, Message: fmt.Sprintf(
				"Scenario %q is tagged %s. Tests in files the builder can read are not hidden: "+
					"remove the tag from the test module's design, then report again.", sc.ID, holdoutTag)})
		}
	}
	for _, r := range required {
		if !slices.Contains(ids, r.Scenario) {
			findings = append(findings, Finding{Kind: FindingMissingScenario, Message: fmt.Sprintf(
				"The suite command does not declare scenario %q, which the Story requires for flow %q of story %q: "+
					"its --describe must list every scenario of the generated suite, whose hook %s runs it.",
				r.Scenario, r.Key, r.Story, r.Hook)})
		}
	}
	if len(findings) > 0 {
		return Verdict{Findings: findings, copy: wc}, nil
	}
	return Verdict{copy: wc, tree: tree, tip: tip, DeclaredScenarios: ids}, nil
}

// Error returns the finding's message.
func (e *AuthorError) Error() string {
	return e.Finding.Message
}

// Unwrap returns the underlying failure.
func (e *AuthorError) Unwrap() error {
	return e.cause
}

// Error says which commit the check started from and where the branch is.
func (e *BranchMovedError) Error() string {
	return fmt.Sprintf(
		"The tests branch %s moved from checked commit %s to %s while Highbay checked the report, so the check no longer applies. Highbay recorded nothing.",
		ShownBranch(e.Branch), e.From, e.To)
}

// Accepted reports whether the working copy passed the check.
func (v Verdict) Accepted() bool {
	return len(v.Findings) == 0
}

// publish replaces the gen/ folder of the module open at root with files. An
// error means gen/ was not replaced and wraps ErrWriteGenerated.
//
// It first removes the staging folders that publications cut short by a
// server's death left in the module (genpublish.RemoveLeftoverStages). Highbay
// writes the generated folder of a working copy and of its snapshots one
// publication at a time, in the project's working-copy turn, so none of its
// own publications is using one. A highbay gen the author runs in the copy at
// that moment loses its staging folder and fails; the copy's generated folder
// is Highbay's to write, and this publication writes it. An entry with a
// staging folder's name that is not one Highbay made, such as a link or a file,
// is the author's: it is left as it is, like any other file the author keeps
// in the module.
//
// Nothing else fails the publication. A staging folder that could not be
// removed and the warnings of genpublish.Publish (the agent guide, the change
// listing, this publication's own staging folder) all describe work beside a
// gen/ that already holds the generated files, so they are recorded as events
// on ctx's span and the caller goes on.
func publish(
	ctx context.Context, root *os.Root, files map[string][]byte,
	write func(context.Context, *os.Root, map[string][]byte) (genpublish.Result, error),
) error {
	span := trace.SpanFromContext(ctx)
	if err := genpublish.RemoveLeftoverStages(root); err != nil {
		span.AddEvent("staging folders of earlier publications were left in the test module",
			trace.WithAttributes(attribute.String("highbay.error", err.Error())))
	}
	res, err := write(ctx, root, files)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteGenerated, err)
	}
	if len(res.Warnings) > 0 {
		span.AddEvent("the generated folder was written with warnings",
			trace.WithAttributes(attribute.StringSlice("highbay.warnings", res.Warnings)))
	}
	return nil
}

// runInGroup runs a check's command in its own process group, the command's
// owning boundary: whatever ends it, the processes it started that are still
// in the group are killed and waited for. sig is what a cancellation sends the
// group first: SIGKILL for the build and the listing, which run the author's
// code, and designeval.ModuleCommandStop for a module download. A group that
// does not empty is reported with the command's own error and marked by
// stuck. A process that leaves the group (setsid) is not stopped.
func runInGroup(stuck *bool, sig syscall.Signal) func(*exec.Cmd) error {
	return func(cmd *exec.Cmd) error {
		runErr, stopErr := procgroup.Run(cmd, sig, groupStopGrace, groupStopGrace)
		if stopErr != nil {
			*stuck = true
			return errors.Join(fmt.Errorf("processes did not exit: %w", stopErr), runErr)
		}
		return runErr
	}
}

// forAuthor words message for the test writer: the check's private snapshot
// folder src is removed from the paths it quotes, so they read relative to
// the working copy, and it is cut to at most maxFindingBytes on a character
// boundary, saying how much was left out.
func forAuthor(message, src string) string {
	s := WithoutAbsolutePaths(strings.TrimSpace(strings.ReplaceAll(message, src+string(filepath.Separator), "")))
	if len(s) <= maxFindingBytes {
		return s
	}
	const more = "\n… (%d more bytes)"
	k := maxFindingBytes - len(more) - 8
	for k > 0 && !utf8.RuneStart(s[k]) {
		k--
	}
	return s[:k] + fmt.Sprintf(more, len(s)-k)
}

// logFinding returns one finding of kind whose message is head followed by
// the end of the log file at path: as much as fits in maxFindingBytes after
// head, read with candidate.ExcerptFile so a log of any size is never loaded
// whole, starting on a character boundary and saying when earlier output was
// left out. src is removed from quoted paths, as forAuthor does.
func logFinding(kind FindingKind, head, path, src string) ([]Finding, error) {
	const leftOut = "… (earlier output left out)\n"
	out, cut, err := candidate.ExcerptFile(path, int64(maxFindingBytes-len(head)-len(leftOut)))
	if err != nil {
		return nil, err
	}
	if cut {
		for len(out) > 0 && !utf8.RuneStart(out[0]) {
			out = out[1:]
		}
		out = leftOut + out
	}
	return []Finding{{Kind: kind, Message: forAuthor(head+out, src)}}, nil
}

// withinLimit runs step under ctx with its own deadline limit from now() and
// reports whether the limit was reached: the deadline had passed when step
// returned, by now(), whatever step returned, while ctx itself had not ended.
// A step that returns exactly at the deadline has reached it. Callers pass
// time.Now; a test passes a clock that places the return just below, at or
// just above the deadline. The caller's own deadline ending is never the limit.
func withinLimit(
	ctx context.Context,
	now func() time.Time,
	limit time.Duration,
	step func(context.Context) error,
) (bool, error) {
	deadline := now().Add(limit)
	stepCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	err := step(stepCtx)
	return ctx.Err() == nil && !now().Before(deadline), err
}

// limitText words a limit for a finding: two or more whole minutes as
// minutes, other whole seconds as seconds, anything else as Go prints a
// duration. For example, 10 minutes, 60 seconds, 500ms.
func limitText(d time.Duration) string {
	switch {
	case d >= 2*time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", d/time.Minute)
	case d%time.Second == 0:
		return fmt.Sprintf("%d seconds", d/time.Second)
	default:
		return d.String()
	}
}

// workingCopyFinding words a FindingWorkingCopy for a test writer's working
// copy that is not on branch or has a Git operation in progress.
func workingCopyFinding(branch string, facts CopyFacts) Finding {
	where := fmt.Sprintf("is on branch %s", ShownBranch(facts.Branch))
	if facts.Detached {
		where = "is on a detached HEAD"
	}
	var opClause string
	if facts.Operation != "none" {
		opClause = fmt.Sprintf(" with a git %s in progress", strings.ReplaceAll(facts.Operation, "_", "-"))
	}
	var uncommittedClause string
	if facts.UncommittedCount > 0 {
		listed := strings.Join(facts.Uncommitted, ", ")
		if extra := facts.UncommittedCount - len(facts.Uncommitted); extra > 0 {
			listed = fmt.Sprintf("%s, and %d more", listed, extra)
		}
		uncommittedClause = fmt.Sprintf(" Uncommitted files (%d): %s.", facts.UncommittedCount, listed)
	}
	goal := fmt.Sprintf("Put your test files on %s, uncommitted (Highbay commits what it accepts), and report again.", branch)
	if facts.Operation != "none" {
		goal = fmt.Sprintf(
			"A %s is in progress in your working copy: abort it, then put your test files on %s, uncommitted (Highbay commits what it accepts), and report again.",
			strings.ReplaceAll(facts.Operation, "_", "-"),
			branch,
		)
	}
	if facts.IndexLock != "" {
		goal += " " + IndexLockStep("report_tests_finished", facts.IndexLock)
	}
	msg := fmt.Sprintf("Your working copy (%s) %s%s.%s %s",
		TestsRole.Folder, where, opClause, uncommittedClause, goal)
	return Finding{Kind: FindingWorkingCopy, Message: WithoutAbsolutePaths(msg)}
}

// outsideModule names changed paths outside the test module, bounded by
// maxOutsideFindings plus one remainder count. Recovery states the required
// working-copy contents relative to base, without prescribing Git commands or
// deleting the copy/branch. A file absent from base must be absent from the copy.
func outsideModule(changed []changedPath, modulePath, base string) []Finding {
	var outside []changedPath
	for _, c := range changed {
		if c.path != modulePath && !strings.HasPrefix(c.path, modulePath+"/") {
			outside = append(outside, c)
		}
	}
	var findings []Finding
	for i, c := range outside {
		if i == maxOutsideFindings {
			findings = append(findings, Finding{Kind: FindingOutsideModule, Message: fmt.Sprintf(
				"%d more files outside the test module %s differ from the working copy's base, commit %s.",
				len(outside)-i, modulePath, base)})
			break
		}
		goal := fmt.Sprintf("make it match its version in commit %s, the build's base", base)
		if c.added {
			goal = fmt.Sprintf("commit %s, the build's base, has no such file: make your working copy match that absence", base)
		}
		findings = append(findings, Finding{Kind: FindingOutsideModule, Message: WithoutAbsolutePaths(fmt.Sprintf(
			"%s is changed outside the test module %s. Only files inside the test module may change: %s; "+
				"keep your own tests inside %s uncommitted (Highbay commits what it accepts), then report again.",
			c.path, modulePath, goal, modulePath))})
	}
	return findings
}

// decodeDeclaration decodes exactly one suite.Declaration from out: unknown
// fields and anything after it are errors.
func decodeDeclaration(out []byte) (suite.Declaration, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	var d suite.Declaration
	if err := dec.Decode(&d); err != nil {
		return suite.Declaration{}, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return suite.Declaration{}, errors.New("unexpected data after the declaration")
	}
	return d, nil
}

// resolveToolchain resolves the local Go toolchain's root and module cache,
// from dir, outside any module, so the author's go.mod cannot select another
// toolchain.
func resolveToolchain(ctx context.Context, dir string) (toolchain, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOMODCACHE")
	cmd.Dir, cmd.Env = dir, designeval.GoEnv()
	out, err := cmd.Output()
	if err != nil {
		return toolchain{}, fmt.Errorf("resolve go env GOROOT GOMODCACHE: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || lines[0] == "" || lines[1] == "" {
		return toolchain{}, fmt.Errorf("unexpected go env output %q", out)
	}
	goroot, err := abspath.Eval(lines[0])
	if err != nil {
		return toolchain{}, fmt.Errorf("resolve the Go toolchain: %w", err)
	}
	return toolchain{goroot: goroot, modCache: lines[1]}, nil
}

// openFolder opens the folder name inside dir, which walked names for
// messages, refusing a symbolic link or anything but a folder.
func openFolder(dir *os.Root, name, walked string) (*os.Root, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s is a symbolic link", ErrLinkedFolder, walked)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", walked)
	}
	next, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	held, err := next.Stat(".")
	if err != nil || !os.SameFile(info, held) {
		return nil, errors.Join(fmt.Errorf("%w: %s changed while it was opened", ErrLinkedFolder, walked), err, next.Close())
	}
	return next, nil
}

// generate renders the suite module's Story table (designeval.StoryTestsPath)
// from stories, generates the module with that table in place of whatever
// the author left at its path, so the author's version never counts, then
// publishes the table and the generated folder, and returns the required
// scenarios. The table is included in the same generated-file publication
// as the CLI. A generation that fails writes neither, so a working
// copy whose preparation failed stays as it was and a later build can still
// bring it forward; only a link at the table's path is replaced first,
// because the snapshot rejects links at Go source paths. The module is at the
// slash path modulePath below the copy's root, and the copy's root is the
// slash path copyDir below the real folder top. Prepare runs it on the
// working copy (top is the project folder and copyDir the copy's folder in
// it) and Check on its snapshot (top is the snapshot and copyDir is "."). A
// cause the module's author can fix is an *AuthorError whose finding
// gives paths relative to the copy's root, in Prepare as in Check: the module
// cannot be opened, including through a symbolic link, or read; its design
// package cannot be named; a folder is at the table's path; its generation
// failed while working on the module's own files, which includes a design that
// does not declare exactly one evaluation suite, a rule of the table; or no
// program was generated at s.Command. A failure of the generator that is not
// the author's, or stories whose flows collide, wraps ErrGeneration, and a
// failure to write the table or the generated folder ErrWriteGenerated. A
// generation that fails while loading the module's dependencies is the
// author's unless they cannot be downloaded for a cause outside the changes
// the author made to wc, which is an error wrapping ErrDependencies
// (loadFailure). For a pinned wc whose own folder is away from its path,
// replaced, or could not be opened there while the pin's folder is back,
// the pin's ErrCopyTemporarilyMissing, ErrCopyReplaced or ErrCopyInterrupted
// returns as it is: none is the author's.
func (c *Checker) generate(
	ctx context.Context, wc WorkingCopy, base, top, copyDir, modulePath string, s Suite,
	closure designeval.ContractFilesClosure, stories []designeval.StorySummary,
) (_ []designeval.StoryScenario, err error) {
	copyRoot := filepath.Join(top, filepath.FromSlash(copyDir))
	author := func(cause error, message string) error {
		return &AuthorError{Finding: Finding{Kind: FindingGeneration, Message: forAuthor(message, copyRoot)}, cause: cause}
	}
	root, err := openModule(wc, top, copyDir, modulePath)
	if errors.Is(err, ErrCopyReplaced) || errors.Is(err, ErrCopyTemporarilyMissing) ||
		errors.Is(err, ErrCopyInterrupted) {
		return nil, err
	}
	if err != nil {
		return nil, author(err, fmt.Sprintf("The suite module %s could not be opened: %v", modulePath, err))
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	table, required, err := designeval.StoryTests(root.FS(), stories)
	switch {
	case errors.Is(err, designeval.ErrDesignPackage):
		return nil, author(err, fmt.Sprintf("Highbay could not write the tests the Story requires into %s/%s: %v. "+
			"Keep design/ holding the Go files of one package, then report again.", modulePath, designeval.StoryTestsPath, err))
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrGeneration, err)
	}
	writeTable := func() error {
		err := writeStoryTests(root, table)
		if errors.Is(err, errTableIsFolder) {
			return author(err, fmt.Sprintf("%s/%s is a folder. Highbay writes the tests the Story requires in that file: "+
				"delete the folder, then report again.", modulePath, designeval.StoryTestsPath))
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrWriteGenerated, err)
		}
		return nil
	}
	// The snapshot rejects links at Go source paths. Replace a link at the
	// generated table's path before reading the module. The author must
	// delete a folder at that path.
	if info, err := root.Lstat(designeval.StoryTestsPath); err == nil && (info.IsDir() || info.Mode()&fs.ModeSymlink != 0) {
		if err := writeTable(); err != nil {
			return nil, err
		}
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(
		ctx, filepath.Join(copyRoot, filepath.FromSlash(modulePath)), root,
	)
	if _, ok := files["go.mod"]; err == nil && !ok {
		err = errors.New("it has no go.mod")
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", ErrGeneration, err)
		}
		return nil, author(err, fmt.Sprintf("The suite module could not be read: %v", err))
	}
	files[designeval.StoryTestsPath] = string(table)
	generated, err := c.evaluator.GenerateSuite(ctx, closure, files)
	if err != nil {
		if ctx.Err() != nil || !designeval.FailedOnModule(err) {
			return nil, fmt.Errorf("%w: %w", ErrGeneration, err)
		}
		cause := err
		if designeval.FailedLoadingDependencies(err) {
			// The load may have failed because the dependencies cannot be
			// downloaded where Highbay runs, which is not the author's to fix
			// unless the author's own lists are what cannot be downloaded.
			depErr := c.loadFailure(ctx, wc, base, modulePath, files, closure)
			switch {
			case errors.Is(depErr, ErrDependencies):
				return nil, depErr
			case errors.As(depErr, new(*procgroup.StopError)):
				// The download that decides did not stop: no finding about
				// the author's code. depErr names the folder kept for its
				// processes.
				return nil, errors.Join(err, depErr)
			case ctx.Err() != nil:
				return nil, fmt.Errorf("%w: %w", ErrGeneration, err)
			case depErr != nil:
				// Deciding failed: the finding stands, as when nothing decides.
				cause = errors.Join(err, depErr)
			}
		}
		return nil, author(cause, designeval.GenerationDiagnostic(err))
	}
	program := path.Join(strings.TrimPrefix(s.Command, "./"), "main.go")
	if _, ok := generated[program]; !ok {
		return nil, author(nil, fmt.Sprintf("Highbay generated no evaluator at %s. Keep eval/ next to the agreed system and provide the %s package with Hooks and New, then report again.",
			s.Command, designeval.AcceptancePackage))
	}
	generated[designeval.StoryTestsPath] = table
	source := gitread.NewModuleSource(ctx, wc.gitDir, modulePath, base)
	defer func() { err = errors.Join(err, source.Close()) }()
	outputs, err := genpublish.ReadOutputs(source)
	if err != nil {
		return nil, fmt.Errorf("%w: read generated files at %s: %w", ErrWriteGenerated, base, err)
	}
	if err := publish(ctx, root, generated, outputs.Publish); err != nil {
		if errors.Is(err, genpublish.ErrHandwrittenOutput) {
			return nil, author(err, fmt.Sprintf("%s/%s is not a Highbay-generated table. Move your file to another name, then report again.",
				modulePath, designeval.StoryTestsPath))
		}
		return nil, err
	}
	return required, nil
}

// writeStoryTests replaces the Story table of the module open at root with
// table. It writes a new file beside it and renames that file over the
// table's path, so a symbolic link there is replaced, never followed, and the
// path never lacks a table. A folder at the path is errTableIsFolder, the
// author's to delete; any other failure leaves the old table, removes the new
// file when it can, and is the caller's to report.
func writeStoryTests(root *os.Root, table []byte) (err error) {
	tmp := path.Join(path.Dir(designeval.StoryTestsPath), ".story_tests-"+rand.Text()+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", designeval.StoryTestsPath, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, root.Remove(tmp))
		}
	}()
	if _, err := f.Write(table); err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", designeval.StoryTestsPath, err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", designeval.StoryTestsPath, err)
	}
	if err := root.Rename(tmp, designeval.StoryTestsPath); err != nil {
		if info, statErr := root.Lstat(designeval.StoryTestsPath); statErr == nil && info.IsDir() {
			return fmt.Errorf("%w: %w", errTableIsFolder, err)
		}
		return fmt.Errorf("write %s: %w", designeval.StoryTestsPath, err)
	}
	return nil
}

// listScenarios builds the suite command of the module at the slash path
// modulePath of the snapshot src with workspaces off within c.buildLimit,
// runs its --describe within c.listLimit, each in its own process group, and returns the
// scenarios it declares, or findings when the module's dependencies, its build
// or its listing fail or reach their limit. Dependencies that cannot be
// downloaded for a cause outside the author's changes to wc are an error
// wrapping ErrDependencies instead (dependencyFailure). tmp is the check's
// private folder; keep is set when processes the build or the listing started
// may still use it.
func (c *Checker) listScenarios(
	ctx context.Context, wc WorkingCopy, baseCommit, tmp, src, modulePath, command string,
	parent designeval.ContractFilesClosure, keep *bool,
) ([]suite.DeclaredScenario, []Finding, error) {
	moduleDir := filepath.Join(src, filepath.FromSlash(modulePath))
	finding := func(kind FindingKind, message string) []Finding {
		return []Finding{{Kind: kind, Message: forAuthor(message, src)}}
	}
	tc, err := resolveToolchain(ctx, tmp)
	if err != nil {
		return nil, nil, err
	}
	if err := c.download(ctx, tc.goBin(), moduleDir, runInGroup(keep, designeval.ModuleCommandStop)); err != nil {
		// A download whose processes did not stop is no finding about the
		// suite module: keep marks the scratch for them.
		if ctx.Err() != nil || *keep {
			return nil, nil, fmt.Errorf("download the suite module's dependencies: %w", err)
		}
		lists, err := snapshotDependencyLists(moduleDir)
		if err != nil {
			return nil, nil, err
		}
		base, err := c.dependencyFailure(ctx, wc, baseCommit, tc.goBin(), modulePath, lists, parent)
		if err != nil {
			return nil, nil, err
		}
		if base == "" {
			return nil, finding(FindingDependencies, "The suite module's dependencies could not be downloaded "+
				"(go mod download failed). Check that its go.mod and go.sum list every module it imports, "+
				"for example by running go mod tidy in it."), nil
		}
		return nil, finding(FindingDependencies, fmt.Sprintf("The suite module's dependencies could not be "+
			"downloaded where Highbay runs (go mod download failed), while those that commit %s, the base your "+
			"working copy is measured from, lists can be. The cause is in your changes to the suite module's "+
			"go.mod or go.sum: a module or version that does not exist or cannot be fetched there, a go.sum "+
			"line that does not match, or a go line newer than the Go that Highbay runs. Correct them, for "+
			"example by running go mod tidy in the module, then report again. If go mod download succeeds in "+
			"your working copy, a module you added cannot be reached from where Highbay runs: tell the user.",
			base)), nil
	}
	modCache, err := abspath.Eval(tc.modCache)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve the module cache: %w", err)
	}
	buildHome := filepath.Join(c.workDir, "build-home")
	buildCacheDir := c.buildCacheDir
	if buildCacheDir == "" {
		buildCacheDir = filepath.Join(buildHome, "gocache")
	}
	binDir := filepath.Join(tmp, "bin")
	for _, d := range []string{buildHome, binDir, filepath.Join(tmp, "state")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, nil, fmt.Errorf("create %s: %w", d, err)
		}
	}
	bin, buildLog := filepath.Join(binDir, "suite"), filepath.Join(tmp, "build.log")
	reached, err := withinLimit(ctx, time.Now, c.buildLimit, func(ctx context.Context) error {
		return c.build(ctx, candidate.BuildSpec{
			SourceDir: src, ModuleDir: moduleDir, Package: command, Out: bin,
			GOROOT: tc.goroot, ModCache: modCache, WorkDir: buildHome, BuildCacheDir: buildCacheDir, LogFile: buildLog,
		}, runInGroup(keep, syscall.SIGKILL))
	})
	if reached && !*keep {
		return nil, finding(FindingBuild, fmt.Sprintf("The test program did not finish building within %s. "+
			"Report again: the retained build cache can reuse compilation that completed. "+
			"If it still does not finish, make the test module build faster, for example with fewer or smaller dependencies.",
			limitText(c.buildLimit))), nil
	}
	if err != nil {
		if *keep || ctx.Err() != nil {
			return nil, nil, fmt.Errorf("build the suite command: %w", err)
		}
		found, readErr := logFinding(FindingBuild, "The suite command does not compile:\n", buildLog, src)
		if readErr != nil {
			return nil, nil, errors.Join(fmt.Errorf("build the suite command: %w", err), readErr)
		}
		return nil, found, nil
	}
	art, err := candidate.Pin(filepath.Join(tmp, "store"), bin)
	if err != nil {
		return nil, nil, fmt.Errorf("pin the suite command: %w", err)
	}
	stderrLog := filepath.Join(tmp, "describe.log")
	var out []byte
	reached, err = withinLimit(ctx, time.Now, c.listLimit, func(ctx context.Context) error {
		var err error
		out, err = c.list(ctx, art, candidate.Spec{
			Args: []string{"--describe"}, StateDir: filepath.Join(tmp, "state"), LogFile: stderrLog,
		}, maxDeclarationBytes, runInGroup(keep, syscall.SIGKILL))
		return err
	})
	if reached && !*keep {
		return nil, finding(FindingListing, fmt.Sprintf("Listing the tests (--describe) did not finish within %s. "+
			"Listing must not wait: the test module's package initialization (init functions and package-level "+
			"variables) and a zero Hooks must not need the program under test.", limitText(c.listLimit))), nil
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case *keep || ctx.Err() != nil:
		return nil, nil, fmt.Errorf("list the declared scenarios: %w", err)
	case errors.Is(err, candidate.ErrOutputTooLarge):
		return nil, finding(FindingListing, fmt.Sprintf(
			"The suite command's --describe printed more than %d bytes on standard output.", maxDeclarationBytes)), nil
	case errors.Is(err, exec.ErrWaitDelay):
		// The program exited, but a process it started still held its
		// standard output when the group's grace ran out.
		return nil, finding(FindingListing, "The suite command's --describe exited but left a process holding its "+
			"standard output. Listing must not start background processes: the test module's package "+
			"initialization (init functions and package-level variables) and a zero Hooks must start none."), nil
	case errors.As(err, &exitErr):
		head := fmt.Sprintf("The suite command's --describe exited with status %d. Its standard error:\n", exitErr.ExitCode())
		found, readErr := logFinding(FindingListing, head, stderrLog, src)
		if readErr != nil {
			return nil, nil, errors.Join(fmt.Errorf("list the declared scenarios: %w", err), readErr)
		}
		return nil, found, nil
	default:
		return nil, nil, fmt.Errorf("list the declared scenarios: %w", err)
	}
	d, err := decodeDeclaration(out)
	if err != nil {
		return nil, finding(FindingListing, "The suite command's --describe did not print one suite declaration "+
			"on standard output: "+err.Error()), nil
	}
	return d.Scenarios, nil, nil
}

// goBin returns the toolchain's go command.
func (tc toolchain) goBin() string {
	return filepath.Join(tc.goroot, "bin", "go")
}

// validate requires a local module path and a single-package command path.
func (s Suite) validate() error {
	if s.Module == "" || !filepath.IsLocal(filepath.FromSlash(s.Module)) || path.Clean(s.Module) != s.Module {
		return fmt.Errorf("suite module %q is not a clean path inside the project", s.Module)
	}
	if c := s.Command; (c != "." && !strings.HasPrefix(c, "./")) || !filepath.IsLocal(filepath.FromSlash(c)) ||
		strings.Contains(c, "...") {
		return fmt.Errorf("suite command %q is not one package path inside the suite module", s.Command)
	}
	return nil
}
