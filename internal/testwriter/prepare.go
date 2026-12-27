// This file generates the tests the Story requires in the suite module of a
// test writer's working copy. Prepare reads the module from the copy and
// Check from its private snapshot of the copy, each under the copy's index
// lock (holdOnBranch). Each read is generated once, with no lock held, and the
// generated files go into the copy only under the lock again, while the copy
// still holds the branch's commit and the staged entries that were read
// (publishOnBranch).
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/procgroup"
)

type (
	// suiteRead is a suite module as one generation reads it, from the
	// working copy or from a check's snapshot of the copy.
	suiteRead struct {
		// table is the Story table rendered from the build's stories.
		table []byte
		// required are the scenarios the stories require, one per finished
		// flow, named as designeval.StoryScenarios names them.
		required []designeval.StoryScenario
		// files are the module files the generator reads, keyed by slash
		// path relative to the module, with table at its path in place of
		// whatever the author left there.
		files map[string]string
	}

	// stagedEntries is what a copy's index stages against one commit, in
	// Git's order, as git diff-index --cached --raw -z prints it: for each
	// changed path, the modes, objects and status of its entry, then the
	// path. Two listings against one commit are equal exactly when the index
	// stages the same entries, whatever the file data a refresh rewrites.
	stagedEntries []string

	// suiteOutput is one generation of a suite module, which a check writes
	// into its snapshot and which goes into the working copy.
	suiteOutput struct {
		// modulePath is the module's slash path below the copy's root.
		modulePath string
		// generated are the generated files, keyed by slash path relative
		// to the module, the Story table among them.
		generated map[string][]byte
		// outputs are the files generation at the build's base recorded,
		// which say which files at the generated paths Highbay may replace.
		outputs genpublish.Outputs
	}
)

// Prepare writes the required tests for stories into the working copy on
// branch at base: it renders the copy's suite module's Story table
// (designeval.StoryTestsPath) from stories, runs the design evaluator's
// generator on the module with it (comparing any dependency failure against
// base), and writes the table and replaces the module's gen/ folder (and its
// AGENTS_QUICKSTART.md) with the result. The table is a source file of the
// module's design, so the test writer's own regeneration of the module keeps
// the required tests. It returns the required scenarios, one per finished
// flow, named as designeval.StoryScenarios names them. The project folder is
// not touched: the module is opened one real folder at a time from the
// project folder through the copy, and a symbolic link on the way is
// refused, naming it, before anything is read or written.
//
// It reads the module in one holdOnBranch, which first verifies that the copy
// has branch checked out with no Git operation in progress. A link at the
// table's path is replaced there, because the read rejects links at Go source
// paths. It generates from that read with no lock held, since the generator
// runs the module's design code, and writes the result with publishOnBranch,
// only while the copy holds the branch's commit and the staged entries it
// read. A generation that fails, or a write that publishOnBranch refuses,
// writes nothing else into the copy.
//
// A failure the copy's author can fix is an *AuthorError carrying the finding
// Check would give, worded relative to the copy. It is FindingWorkingCopy when
// the copy is off branch or has a Git operation in progress, when its branch
// or staged entries changed between the read and the write, and when another
// Git command holds its index lock: the test writer's next report writes the
// tests. A symbolic link on the way also wraps ErrLinkedFolder. Any other
// error is a failure the author cannot fix. Two are marked so a caller can say
// what failed: ErrGeneration, when the generator failed (the context ended, or
// it failed while preparing its own files), and ErrWriteGenerated, when the
// generated folder could not be written. A third is ErrDependencies:
// generation failed while loading the module's dependencies, and they cannot
// be downloaded where Highbay runs for a cause outside the author's changes
// since base (loadFailure). A staging folder that an interrupted publication
// left in the module is removed and never a failure (publish).
func (c *Checker) Prepare(
	ctx context.Context, wc WorkingCopy, s Suite, branch, base string, stories []designeval.StorySummary,
) (_ []designeval.StoryScenario, err error) {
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
	source := gitread.NewModuleSource(ctx, wc.gitDir, projectRel, baseCommit)
	defer func() { err = errors.Join(err, source.Close()) }()
	closure.Source = source
	recorded := gitread.NewModuleSource(ctx, wc.gitDir, modulePath, baseCommit)
	defer func() { err = errors.Join(err, recorded.Close()) }()

	// Read the module with the branch's commit and staged entries, under
	// the index lock; generate without it; write while both still hold.
	var (
		in     suiteRead
		tip    string
		staged stagedEntries
	)
	err = holdOnBranch(ctx, wc, branch, func(heldTip string, heldStaged stagedEntries) (err error) {
		tip, staged = heldTip, heldStaged
		in, err = readSuite(ctx, wc, filepath.Dir(wc.dir), filepath.Base(wc.dir), modulePath, stories)
		return err
	})
	var out suiteOutput
	if err == nil {
		out, err = c.generateSuite(ctx, wc, baseCommit, wc.dir, modulePath, s, closure, recorded, in)
	}
	if err == nil {
		err = publishOnBranch(ctx, wc, branch, tip, staged, out)
	}

	// Preparing only stops for a lock or a moved branch: the test writer's
	// report generates and writes the tests again.
	var (
		busy  *IndexLockError
		moved *BranchMovedError
	)
	switch {
	case errors.As(err, &busy):
		return nil, &AuthorError{Finding: Finding{Kind: FindingWorkingCopy, Message: WithoutAbsolutePaths(
			"Highbay did not write the generated code in " + modulePath + "/gen into your working copy. " +
				IndexLockStep("report_tests_finished", busy.Path))}, cause: err}
	case errors.As(err, &moved):
		return nil, &AuthorError{Finding: Finding{Kind: FindingWorkingCopy, Message: fmt.Sprintf(
			"Your tests branch %s moved from commit %s to %s while Highbay generated the tests the Story requires, "+
				"so Highbay did not write the generated code in %s/gen into your working copy. "+
				"Report your tests on %s.",
			ShownBranch(branch), moved.From, moved.To, modulePath, ShownBranch(branch))}, cause: err}
	case err != nil:
		return nil, err
	}
	return in.required, nil
}

// readSuite reads the suite module at the slash path modulePath below the
// copy's root for one generation, and renders its Story table from stories.
// The copy's root is the slash path copyDir below the real folder top:
// Prepare reads the working copy (top is the project folder and copyDir the
// copy's folder in it) and Check its snapshot (top is the snapshot and
// copyDir is "."). It reads the module's files as
// designeval.ReadModuleSnapshotFromRoot does and puts the table at its path,
// so the author's version never counts. That read rejects links at Go source
// paths, so a link at the table's path is replaced first (replaceLinkedTable).
// It runs no code of the project.
//
// A cause the module's author can fix is an *AuthorError whose finding gives
// paths relative to the copy's root: the module cannot be opened, including
// through a symbolic link, or read; its design package cannot be named; or a
// folder is at the table's path. Stories whose flows collide wrap
// ErrGeneration, and a failure to replace a link at the table's path
// ErrWriteGenerated. The pin's errors return as openSuiteModule gives them.
func readSuite(
	ctx context.Context, wc WorkingCopy, top, copyDir, modulePath string, stories []designeval.StorySummary,
) (_ suiteRead, err error) {
	copyRoot := filepath.Join(top, filepath.FromSlash(copyDir))
	root, err := openSuiteModule(wc, top, copyDir, modulePath)
	if err != nil {
		return suiteRead{}, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	table, required, err := designeval.StoryTests(root.FS(), stories)
	switch {
	case errors.Is(err, designeval.ErrDesignPackage):
		return suiteRead{}, generationFinding(copyRoot, err, fmt.Sprintf(
			"Highbay could not write the tests the Story requires into %s/%s: %v. "+
				"Keep design/ holding the Go files of one package, then report again.",
			modulePath, designeval.StoryTestsPath, err))
	case err != nil:
		return suiteRead{}, fmt.Errorf("%w: %w", ErrGeneration, err)
	}
	if err := replaceLinkedTable(root, copyRoot, modulePath, table); err != nil {
		return suiteRead{}, err
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(
		ctx, filepath.Join(copyRoot, filepath.FromSlash(modulePath)), root,
	)
	if _, ok := files["go.mod"]; err == nil && !ok {
		err = errors.New("it has no go.mod")
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return suiteRead{}, fmt.Errorf("%w: %w", ErrGeneration, err)
		}
		return suiteRead{}, generationFinding(copyRoot, err, fmt.Sprintf("The suite module could not be read: %v", err))
	}
	files[designeval.StoryTestsPath] = string(table)
	return suiteRead{table: table, required: required, files: files}, nil
}

// publishOnBranch writes out into the working copy's suite module
// (publishGenerated) in one holdOnBranch, only while the copy still has
// branch checked out at tip with the entries staged that were staged when the
// module was read. It writes working files only, never the index, so staged
// work stays as it is. A refresh of the index's file data changes no entry.
//
// A branch read at another commit is a *BranchMovedError, and a staged entry
// that changed since the read, as after a branch switch or a git add, an
// *AuthorError holding a FindingWorkingCopy; neither writes anything. A
// switch that had already written its index and files when the module was
// read, and has still not moved HEAD, is read as the copy's staged work (see
// holdOnBranch). The other errors are holdOnBranch's and publishGenerated's.
func publishOnBranch(
	ctx context.Context, wc WorkingCopy, branch, tip string, staged stagedEntries, out suiteOutput,
) error {
	return holdOnBranch(ctx, wc, branch, func(heldTip string, heldStaged stagedEntries) error {
		if heldTip != tip {
			return &BranchMovedError{Branch: branch, From: tip, To: heldTip}
		}
		if !slices.Equal(heldStaged, staged) {
			return &AuthorError{Finding: Finding{Kind: FindingWorkingCopy, Message: fmt.Sprintf(
				"Git's index in your working copy (%s) stages other entries than when Highbay read your files, "+
					"as after a branch switch or a git add. Highbay did not write the generated code in %s/gen "+
					"into it and recorded nothing. Finish any branch switch, then report again on %s.",
				TestsRole.Folder, out.modulePath, ShownBranch(branch))}}
		}
		return publishGenerated(ctx, wc, filepath.Dir(wc.dir), filepath.Base(wc.dir), out)
	})
}

// holdOnBranch runs read while the copy has branch checked out with no Git
// operation in progress, passing it the commit branch points at and the
// entries the copy's index stages against that commit. It holds the copy's
// index lock (reserveIndex) from its read of the copy's branch until read
// returns, so read must run no code of the project: it reads or writes the
// copy's files while no Git command that writes the index can run.
//
// A switch that has written the other branch's index and files and released
// the lock, but has not yet moved HEAD, is indistinguishable here from that
// branch's files staged on purpose: the branch, its tip and the copy's
// registration read as before, and the staged entries are the switch's.
// Such a switch can also move HEAD while read runs, since moving HEAD takes
// no index lock, so the copy can leave branch with what read wrote.
//
// A copy that is not on branch, is detached or has a Git operation in
// progress is an *AuthorError holding the working-copy finding, which names
// an index lock another command holds. On its branch, such a lock is an
// *IndexLockError. read runs in neither case.
func holdOnBranch(
	ctx context.Context, wc WorkingCopy, branch string, read func(tip string, staged stagedEntries) error,
) error {
	err := reserveIndex(wc, func() error {
		rawBranch, facts, err := wc.readFacts(ctx)
		if err != nil {
			return err
		}
		if facts.Detached || rawBranch != branch || facts.Operation != "none" {
			// The lock the finding would name is this call's own.
			facts.IndexLock = ""
			return &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		tip, err := wc.requireCommit(ctx, "refs/heads/"+branch)
		if err != nil {
			return err
		}
		staged, err := heldIndexEntries(ctx, wc, tip)
		if err != nil {
			return err
		}
		return read(tip, staged)
	})
	if busy := (*IndexLockError)(nil); errors.As(err, &busy) {
		// A copy that also left its branch gets the author's finding, which
		// names the lock another command holds.
		rawBranch, facts, factsErr := wc.readFacts(ctx)
		if factsErr == nil && (facts.Detached || rawBranch != branch || facts.Operation != "none") {
			return &AuthorError{Finding: workingCopyFinding(branch, facts)}
		}
		return errors.Join(err, factsErr)
	}
	return err
}

// heldIndexEntries lists the entries the copy's index stages against
// treeish: each path whose content, mode, addition or deletion differs, with
// its entry. It reads the index as heldStagedPaths does, after confirming the
// copy's pin, and its caller holds the index lock.
func heldIndexEntries(ctx context.Context, wc WorkingCopy, treeish string) (_ stagedEntries, err error) {
	held, err := openHeldIndex(wc)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, held.close()) }()
	if err := wc.checkPin(wc.dir); err != nil {
		return nil, err
	}
	var entries stagedEntries
	args := []string{"diff-index", "--cached", "--no-renames", "--ignore-submodules=none", "-z", treeish, "--"}
	err = gitEntriesWithFiles(ctx, wc.dir, held.env, held.files, func(field string) error {
		entries = append(entries, field)
		return nil
	}, append(wc.repo(wc.dir), args...)...)
	if err == nil && len(entries)%2 != 0 {
		err = errors.New("git diff-index --cached -z listed an entry without its path")
	}
	return entries, err
}

// openSuiteModule opens the suite module at the slash path modulePath below
// copyDir of top (openModule). For a pinned wc whose own folder is away from
// its path, replaced, or could not be opened there while the pin's folder is
// back, the pin's ErrCopyTemporarilyMissing, ErrCopyReplaced or
// ErrCopyInterrupted returns as it is: none is the author's. Any other
// failure, a symbolic link on the way included, is the author's
// *AuthorError.
func openSuiteModule(wc WorkingCopy, top, copyDir, modulePath string) (*os.Root, error) {
	root, err := openModule(wc, top, copyDir, modulePath)
	if errors.Is(err, ErrCopyReplaced) || errors.Is(err, ErrCopyTemporarilyMissing) ||
		errors.Is(err, ErrCopyInterrupted) {
		return nil, err
	}
	if err != nil {
		return nil, generationFinding(filepath.Join(top, filepath.FromSlash(copyDir)), err,
			fmt.Sprintf("The suite module %s could not be opened: %v", modulePath, err))
	}
	return root, nil
}

// publishGenerated writes out into the suite module at out.modulePath below
// copyDir of top: the generated folder, AGENTS_QUICKSTART.md and the Story
// table (publish), after replacing a link at the table's path
// (replaceLinkedTable). A table there that Highbay did not generate at the
// build's base (genpublish.ErrHandwrittenOutput) is the author's to move, an
// *AuthorError, as are openSuiteModule's errors that are the author's.
func publishGenerated(ctx context.Context, wc WorkingCopy, top, copyDir string, out suiteOutput) (err error) {
	copyRoot := filepath.Join(top, filepath.FromSlash(copyDir))
	root, err := openSuiteModule(wc, top, copyDir, out.modulePath)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := replaceLinkedTable(root, copyRoot, out.modulePath, out.generated[designeval.StoryTestsPath]); err != nil {
		return err
	}
	if err := publish(ctx, root, out.generated, out.outputs.Publish); err != nil {
		if errors.Is(err, genpublish.ErrHandwrittenOutput) {
			return generationFinding(copyRoot, err, fmt.Sprintf(
				"%s/%s is not a Highbay-generated table. Move your file to another name, then report again.",
				out.modulePath, designeval.StoryTestsPath))
		}
		return err
	}
	return nil
}

// replaceLinkedTable replaces a symbolic link at the Story table's path in
// the module open at root with table (writeStoryTests), so the link is
// replaced, never followed. A folder at that path is the author's to delete,
// an *AuthorError, and a failure to write the table wraps ErrWriteGenerated.
// A regular file or nothing at the path is left as it is.
func replaceLinkedTable(root *os.Root, copyRoot, modulePath string, table []byte) error {
	info, err := root.Lstat(designeval.StoryTestsPath)
	if err != nil || (!info.IsDir() && info.Mode()&fs.ModeSymlink == 0) {
		return nil
	}
	err = writeStoryTests(root, table)
	if errors.Is(err, errTableIsFolder) {
		return generationFinding(copyRoot, err, fmt.Sprintf(
			"%s/%s is a folder. Highbay writes the tests the Story requires in that file: "+
				"delete the folder, then report again.", modulePath, designeval.StoryTestsPath))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWriteGenerated, err)
	}
	return nil
}

// generationFinding is the author's FindingGeneration for message, with the
// copy's root copyRoot left out of the paths it quotes (forAuthor), wrapping
// cause.
func generationFinding(copyRoot string, cause error, message string) error {
	return &AuthorError{Finding: Finding{Kind: FindingGeneration, Message: forAuthor(message, copyRoot)}, cause: cause}
}

// generateSuite generates the suite module from in with the design
// evaluator's generator, against closure, the contract files of base, and
// returns the generated files, with in's Story table among them, and the
// files base's generation recorded in recorded, the module's tree at base.
// It runs the module's design code, so its caller holds no lock. copyRoot is
// the copy's root the module at the slash path modulePath was read below,
// which findings leave out.
//
// A cause the module's author can fix is an *AuthorError: the generation
// failed while working on the module's own files, which includes a design
// that does not declare exactly one evaluation suite, a rule of the table, or
// no program was generated at s.Command. A failure of the generator that is
// not the author's wraps ErrGeneration, and a failure to read what base
// recorded ErrWriteGenerated. A generation that fails while loading the
// module's dependencies is the author's unless they cannot be downloaded for
// a cause outside the changes the author made to wc, which is an error
// wrapping ErrDependencies (loadFailure).
func (c *Checker) generateSuite(
	ctx context.Context, wc WorkingCopy, base, copyRoot, modulePath string, s Suite,
	closure designeval.ContractFilesClosure, recorded *gitread.ModuleSource, in suiteRead,
) (suiteOutput, error) {
	generated, err := c.evaluator.GenerateSuite(ctx, closure, in.files)
	if err != nil {
		if ctx.Err() != nil || !designeval.FailedOnModule(err) {
			return suiteOutput{}, fmt.Errorf("%w: %w", ErrGeneration, err)
		}
		cause := err
		if designeval.FailedLoadingDependencies(err) {
			// The load may have failed because the dependencies cannot be
			// downloaded where Highbay runs, which is not the author's to fix
			// unless the author's own lists are what cannot be downloaded.
			depErr := c.loadFailure(ctx, wc, base, modulePath, in.files, closure)
			switch {
			case errors.Is(depErr, ErrDependencies):
				return suiteOutput{}, depErr
			case errors.As(depErr, new(*procgroup.StopError)):
				// The download that decides did not stop: no finding about
				// the author's code. depErr names the folder kept for its
				// processes.
				return suiteOutput{}, errors.Join(err, depErr)
			case ctx.Err() != nil:
				return suiteOutput{}, fmt.Errorf("%w: %w", ErrGeneration, err)
			case depErr != nil:
				// Deciding failed: the finding stands, as when nothing decides.
				cause = errors.Join(err, depErr)
			}
		}
		return suiteOutput{}, generationFinding(copyRoot, cause, designeval.GenerationDiagnostic(err))
	}
	program := path.Join(strings.TrimPrefix(s.Command, "./"), "main.go")
	if _, ok := generated[program]; !ok {
		return suiteOutput{}, generationFinding(copyRoot, nil, fmt.Sprintf(
			"Highbay generated no evaluator at %s. Keep eval/ next to the agreed system and provide the %s package "+
				"with Hooks and New, then report again.",
			s.Command, designeval.AcceptancePackage))
	}
	generated[designeval.StoryTestsPath] = in.table
	outputs, err := genpublish.ReadOutputs(recorded)
	if err != nil {
		return suiteOutput{}, fmt.Errorf("%w: read generated files at %s: %w", ErrWriteGenerated, base, err)
	}
	return suiteOutput{modulePath: modulePath, generated: generated, outputs: outputs}, nil
}

// paths lists the staged paths of e, in Git's order.
func (e stagedEntries) paths() []string {
	paths := make([]string, 0, len(e)/2)
	for i := 1; i < len(e); i += 2 {
		paths = append(paths, e[i])
	}
	return paths
}
