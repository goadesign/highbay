// This file runs the Builder's selected Go modules in private check files.
// The check helper owns the operation's processes and retained output.
package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/traceview"

	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// checkOperation owns the source, native commands, and output of one
	// project check. The server binds its source and the helper owns execution.
	checkOperation struct {
		// id is the random operation ID, also the directory name.
		id string
		// dir is <cards dir>/check-work/<id>.
		dir string
		// evidenceLock holds the original directory and its operation lock.
		evidenceLock *os.File
		// evidenceFiles keeps output and accounting rooted in that directory.
		evidenceFiles *os.Root
		// scratchDir contains disposable source, home and Go temporary files.
		scratchDir string
		// grantRoot names the source directory held open by grantFD.
		grantRoot string
		// grantFD holds the live grant directory open for the whole
		// operation, reached from the identity-verified workspace root. The
		// copy reads through it, so a path component replaced mid-operation
		// cannot redirect it.
		grantFD int
		// workspaceFD holds the identity-verified workspace open for the
		// whole operation; update_dependencies writes workspace manifests
		// through it.
		workspaceFD int
		// workspaceID is the verified workspace's identity; the copy refuses
		// a workspace path that resolves to anything else.
		workspaceID fileID
		// workspaceRel is the workspace's slash path inside the grant, "."
		// when they are the same directory.
		workspaceRel string
		// copy describes the staged source and its Go modules.
		copy grantCopy
		// goTool describes the local Go toolchain and cache selected by the host.
		goTool CheckGo
		// goHomeReady records that telemetry is off in this operation's private home.
		goHomeReady bool
		// checkTimeout is the configured limit for the entire operation.
		checkTimeout time.Duration
		// storedEvaluator is true when the project verifies with stored
		// verification settings, so check_project and update_dependencies
		// include eval/.
		storedEvaluator bool
		// sliceServiceKey scopes root-module check_project targets to the owned
		// service slice and shared non-service packages on a Studio slice build.
		sliceServiceKey string
		// studioImportInventory holds the decoded gen/highbay_imports.json
		// from the active Studio base generation for read-only importguard checks.
		studioImportInventory importguard.Inventory
		// studioBaseGoMod holds immutable go.mod bytes from the active Studio
		// base generation for verifying working-tree go.mod before package load.
		studioBaseGoMod []byte
		// studioBaseModules names nested modules present in the immutable base.
		studioBaseModules []string
		// studioReplacementPackages names the changed packages tested from root.
		studioReplacementPackages []importguard.ReplacementPackage
		// studioKnownImports are the approved service-source issues serve read
		// for the build's starting project commit; nil reports every finding.
		studioKnownImports []importguard.SourceIssue
		// studioPathRefusal names an edit the slice cannot make.
		studioPathRefusal string
		// out captures each command's output.
		out *capWriter
		// commandOutput also observes the current command's output for its verdict.
		commandOutput io.Writer
		// report writes the helper's progress records and its result to
		// stdout. Set in the helper only.
		report *checkProgressReporter
		// progress receives the helper's progress records in serve; nil drops
		// them. It must not block.
		progress func(checkHelperProgress)
		// keepScratch is set if a native process group could still use this directory.
		keepScratch bool
		// cleanupErr is why complete could not remove the operation's files
		// after its result was ready. The result stands: RunCheckHelper
		// reports the failure beside it for serve to recover.
		cleanupErr error
		// tempLink gives Go a short TMPDIR only if operation-local execution
		// requires it. finish removes it when all Go commands have stopped.
		tempLink *tempLink
	}

	// moduleOutcome is one module's result within an operation.
	moduleOutcome struct {
		// dir is the workspace-relative module directory.
		dir string
		// step names the command or check that failed.
		step string
		// exitCode is the failing command's exit code.
		exitCode int
		// start and end delimit the failing command's output in output.log.
		start, end int64
	}

	// checkOperationState is what an operation folder says about the Go
	// commands its check started.
	checkOperationState int
)

const (
	// maxCheckMessageBytes bounds one MCP result's message.
	maxCheckMessageBytes = 16 << 10
	// checkWorkFolder holds logs, evidence and records for recovering scratch.
	checkWorkFolder = "check-work"
	// activeCheckFile records that a Go command may still use operation files.
	activeCheckFile = "active"
	// outputFile is the operation's captured output.
	outputFile = "output.log"
	// outputMetaFile records captured and dropped byte counts.
	outputMetaFile = "output.json"
)

const (
	// checkOperationIdle: no helper holds the folder and no marker remains,
	// so none of the check's Go commands can still be running.
	checkOperationIdle checkOperationState = iota
	// checkOperationHeld: a helper still holds the folder's lock.
	checkOperationHeld
	// checkOperationUnconfirmed: the folder's active marker remains, or the
	// folder or its marker could not be read, so the check's Go commands
	// were never confirmed stopped.
	checkOperationUnconfirmed
)

// removeCheckScratch removes the files of an operation whose Go commands
// stopped, for the helper that ran it. Tests replace it inside a helper
// process to fail that helper's removal; the server's recovery calls
// removeOperationScratch itself.
var removeCheckScratch = removeOperationScratch

// CheckOperationsInUse recovers registered idle scratch and protects project
// state while a helper holds its lock or did not confirm process cleanup.
// Its caller keeps operation admission closed while acting on this result.
func CheckOperationsInUse(cardsDir string) (bool, error) {
	work := filepath.Join(cardsDir, checkWorkFolder)
	entries, err := os.ReadDir(work)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var inUse bool
	var recoveryErr error
	for _, entry := range entries {
		if !entry.IsDir() || !opIDPattern.MatchString(entry.Name()) {
			continue
		}
		busy, err := recoverIdleCheck(filepath.Join(work, entry.Name()))
		inUse = inUse || busy
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover check %s: %w", entry.Name(), err))
		}
	}
	return inUse, recoveryErr
}

// recoverIdleCheck uses the operation lock to clean a registered directory
// that a server or helper left before starting a Go command.
func recoverIdleCheck(dir string) (bool, error) {
	state, err := readCheckOperation(dir)
	return state != checkOperationIdle, err
}

// readCheckOperation reads the operation folder dir without waiting for its
// lock, and while it holds the lock removes scratch a stopped check left. A
// missing folder is idle: no helper ever started there. A folder that cannot
// be opened or locked is unconfirmed, with the error that kept Highbay from
// reading it. An unconfirmed folder that still records its scratch comes with
// the error naming the marker the person clears once they verified the
// commands exited. An idle folder's error says only that its scratch remains.
func readCheckOperation(dir string) (checkOperationState, error) {
	lock, held, err := lockCheckOperation(dir)
	switch {
	case held:
		return checkOperationHeld, err
	case lock == nil && err == nil:
		return checkOperationIdle, nil
	case lock == nil:
		return checkOperationUnconfirmed, err
	}
	inUse, _, err := recoverHeldCheck(lock)
	err = errors.Join(err, releaseCheckLock(lock))
	if inUse {
		return checkOperationUnconfirmed, err
	}
	return checkOperationIdle, err
}

// clearConfirmedCheck removes the active marker and the recorded scratch of
// the operation folder dir once its owner confirmed that the check's commands
// ended. removeOperationScratch removes the marker first, so a crash leaves
// only scratch that recovery removes. A folder a check helper still holds is
// refused before anything is removed, and a missing folder has nothing left.
func clearConfirmedCheck(dir string) error {
	lock, held, err := lockCheckOperation(dir)
	switch {
	case held:
		return errors.Join(genhighbay.MakeConflict(errors.New(
			"a check helper still holds this check's files; confirm again once it exits")), err)
	case lock == nil:
		return err
	}
	if err := verifyCheckEvidenceName(lock); err != nil {
		return errors.Join(err, releaseCheckLock(lock))
	}
	_, err = removeOperationScratch(lock)
	return errors.Join(err, releaseCheckLock(lock))
}

// lockCheckOperation opens the operation folder dir and takes its lock without
// waiting. It returns no lock for a missing folder, and held when a check
// helper holds the lock.
func lockCheckOperation(dir string) (lock *os.File, held bool, err error) {
	return openCheckOperation(dir, unix.LOCK_EX)
}

// openCheckOperation takes a shared lock for evidence readers or an
// exclusive one for the runner and callers that remove evidence.
func openCheckOperation(dir string, mode int) (lock *os.File, held bool, err error) {
	fd, err := unix.Open(dir, openDirFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	lock = os.NewFile(uintptr(fd), dir)
	if err := unix.Flock(fd, mode|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, true, lock.Close()
		}
		return nil, false, errors.Join(err, lock.Close())
	}
	return lock, false, nil
}

// recoverHeldCheck uses the original operation directory held by the server
// or acquired by recovery, and reports whether the check's Go commands may
// still be running. An active marker keeps its cleanup out of scope, and so
// does a folder whose name or marker cannot be read. Otherwise recovered
// reports that it verified and removed the temporary folder the check's
// receipt records, along with the operation's other scratch. A recorded
// folder that is no longer at its name was not removed by this recovery, so
// recovered stays false.
func recoverHeldCheck(lock *os.File) (inUse, recovered bool, err error) {
	active, err := activeCheckEvidence(lock)
	if active || err != nil {
		return active, false, err
	}
	var entryStat unix.Stat_t
	receiptErr := unix.Fstatat(int(lock.Fd()), checkScratchFile, &entryStat, unix.AT_SYMLINK_NOFOLLOW)
	if receiptErr == nil {
		removed, err := removeOperationScratch(lock)
		return false, removed && err == nil, err
	}
	if errors.Is(receiptErr, os.ErrNotExist) {
		return false, false, nil
	}
	return false, false, receiptErr
}

// activeCheckEvidence reads the locked operation's command evidence before
// its files can be reused or removed. An unreadable or replaced operation
// remains in use.
func activeCheckEvidence(lock *os.File) (bool, error) {
	if err := verifyCheckEvidenceName(lock); err != nil {
		return true, err
	}
	fd := int(lock.Fd())
	var entryStat unix.Stat_t
	activeErr := unix.Fstatat(fd, activeCheckFile, &entryStat, unix.AT_SYMLINK_NOFOLLOW)
	if !errors.Is(activeErr, os.ErrNotExist) {
		if activeErr == nil && unix.Fstatat(fd, checkScratchFile, &entryStat, unix.AT_SYMLINK_NOFOLLOW) == nil {
			return true, fmt.Errorf(
				"check %s did not confirm its Go commands stopped; verify they have exited before clearing %s and retrying cleanup",
				filepath.Base(lock.Name()), filepath.Join(lock.Name(), activeCheckFile))
		}
		return true, activeErr
	}
	scan, err := readServiceImportsAt(fd)
	return scan.Generation != nil || err != nil, err
}

// CheckProject implementation lives in check_project_async.go.

// admitCheckOperation registers a new operation as check work, or refuses it
// once Close has started. The check and the registration happen under a
// read lock of workspaceMu, which Close takes exclusively after canceling
// serverCtx: an operation admitted before that point is registered before
// Close waits for check work, and every later one sees serverCtx ended. Admitted
// operations reserve the builder copy separately and refuse a busy copy.
func (c *ControlPlane) admitCheckOperation() error {
	if c.checkHelper == nil || c.checkWorkDir == "" {
		return genhighbay.MakeNotImplemented(errors.New("check_project is not configured on this server"))
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the server is shutting down; call again on a running server"))
	}
	c.work.begin(checkWork)
	return nil
}

// checkDeadline bounds the entire check, including copying and Go commands,
// and cancels it when the server closes. A caller may set a shorter limit.
func (c *ControlPlane) checkDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.checkTimeout, errCheckTimeLimit)
	stop := context.AfterFunc(c.serverCtx, cancel)
	return ctx, func() { stop(); cancel() }
}

// checkProject runs check_project's operation inside the check helper: it
// prepares the operation, enforces Studio slice root preflight (base go.mod,
// no new nested modules, no go.work, validated in-root non-Go symlinks) and read-only
// importguard checks on Studio builds, leaves out the starter test module eval when the project's
// tests belong to the test writer, runs go list -deps -test then go test for
// every remaining module with GOWORK=off, and finishes the
// operation directory. The caller attaches the operation ID when presenting
// an error.
func (op *checkOperation) checkProject(ctx context.Context) (*genhighbay.ProjectCheckCompleted, error) {
	if err := op.start(ctx); err != nil {
		if errors.Is(err, errCheckSourceRefused) {
			trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("highbay.check.passed", false))
			return &genhighbay.ProjectCheckCompleted{
				Passed:      false,
				Message:     clipText(withCheckOutputReference(err, op.id).Error(), maxCheckMessageBytes),
				NextActions: []genhighbay.BuilderNextAction{},
			}, nil
		}
		return nil, err
	}
	var failures []moduleOutcome
	var leftOutTestModule bool
	if op.sliceServiceKey != "" {
		hadSuite := slices.Contains(op.copy.modules, scaffold.SuiteDir)
		if f, ok, err := op.preflightStudioSliceRoot(ctx); err != nil {
			return nil, op.finish(err)
		} else if !ok {
			op.copy.modules = []string{"."}
			failures = append(failures, f)
		} else {
			// Studio slice checks operate strictly on the pinned root module "."
			// and never execute eval/ (even if eval/go.mod was tampered with).
			leftOutTestModule = !op.storedEvaluator && hadSuite
			op.copy.modules = []string{"."}
			if leftOutTestModule {
				fmt.Fprintf(op.out, "note: %s\n", skippedTestModuleNote)
			}
		}
	} else {
		leftOutTestModule = op.leaveOutStarterTestModule()
		if leftOutTestModule {
			fmt.Fprintf(op.out, "note: %s\n", skippedTestModuleNote)
		}
	}
	if len(failures) == 0 {
		for _, mod := range op.copy.modules {
			modRoot := filepath.Join(op.workPath("src"), filepath.FromSlash(op.moduleGrantRel(mod)))
			targets := []string{"./..."}
			if op.sliceServiceKey != "" && mod == "." {
				targets = sliceTestTargets(modRoot, op.sliceServiceKey, op.studioImportInventory)
				packages, err := presentReplacementPackages(modRoot, op.studioReplacementPackages)
				if err != nil {
					return nil, op.finish(err)
				}
				op.studioReplacementPackages = packages
				for _, pkg := range op.studioReplacementPackages {
					targets = append(targets, pkg.ImportPath)
				}
			}
			// Reuse dependency preparation's Go selection to confirm any tool
			// declarations. Without declarations, keep package output quiet.
			listArgs := []string{"list", "-deps", "-test"}
			needs, f, ok, err := op.selectCheckToolRequirements(ctx, mod, "download", listArgs, targets)
			if err != nil {
				return nil, op.finish(err)
			} else if !ok {
				failures = append(failures, f)
				continue
			}
			// Run read-only Studio import boundary and external mock checks on the
			// untouched copied snapshot after download and before go test runs.
			if op.sliceServiceKey != "" && mod == "." {
				if f, ok, err := op.checkStudioImportGuard(ctx, modRoot); err != nil {
					return nil, op.finish(err)
				} else if !ok {
					failures = append(failures, f)
					continue
				}
			}
			if err := op.requireCheckTools(needs); err != nil {
				return nil, op.finish(err)
			}
			testArgs := append([]string{"test"}, targets...)
			if f, ok, err := op.runGo(ctx, mod, "test", testArgs...); err != nil {
				return nil, op.finish(err)
			} else if !ok {
				failures = append(failures, f)
			}
		}
	}
	if err := op.complete(); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("highbay.check.passed", len(failures) == 0))
	return &genhighbay.ProjectCheckCompleted{
		Passed:      len(failures) == 0,
		Message:     op.message(failures, leftOutTestModule),
		NextActions: []genhighbay.BuilderNextAction{},
	}, nil
}

// start prepares the exact private source and output for this operation.
func (op *checkOperation) start(ctx context.Context) error {
	for _, d := range []string{op.workPath("home"), op.workPath("tmp")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return errors.Join(fmt.Errorf("create check directory %s: %w", d, err), op.finish(nil))
		}
	}
	var err error
	if op.out, err = newCapWriter(op.evidenceFiles); err != nil {
		return errors.Join(err, op.finish(nil))
	}
	if len(op.workPath("tmp")) > checkTempPathBudget {
		if err := op.createTempLink(); err != nil {
			return op.finish(err)
		}
	}
	source := op.workPath("src")
	if op.grantRoot == source {
		op.copy, err = readCheckSource(ctx, source, op.workspaceRel, nil)
	} else {
		if err := os.Mkdir(source, 0o700); err != nil {
			return op.finish(err)
		}
		op.copy, err = copyGrant(ctx, op.grantFD, op.workspaceRel, op.workspaceID, source)
	}
	if err != nil {
		var changed *errSourceChanged
		switch {
		case ctx.Err() != nil:
			return op.finish(fmt.Errorf("check exceeded check timeout (%s) or was canceled while reading the source: %w", op.checkTimeout, err))
		case errors.Is(err, errCheckSourceRefused):
			fmt.Fprintln(op.out, err)
			if finishErr := op.finish(nil); finishErr != nil {
				return finishErr
			}
			return err
		case errors.As(err, &changed):
			return op.finish(err)
		}
		return op.finish(fmt.Errorf("prepare check source: %w", err))
	}
	for _, p := range op.copy.skipped {
		fmt.Fprintf(op.out, "note: %s is not a regular file, directory or symlink and was not copied\n", p)
	}
	fmt.Fprintf(op.out, "==> modules: %s\n", strings.Join(op.copy.modules, ", "))
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("highbay.check.modules", len(op.copy.modules)))
	if len(op.copy.modules) == 0 {
		return op.finish(genhighbay.MakeUnprocessable(errors.New("the workspace contains no Go module (no go.mod)")))
	}
	if err := op.evidenceFiles.WriteFile(activeCheckFile, nil, 0o600); err != nil {
		return op.finish(err)
	}
	if err := op.evidenceLock.Sync(); err != nil {
		return op.finish(err)
	}
	return nil
}

// finish retains output and discards the operation's scratch after all of its
// process groups have stopped. The caller owns any recovery instructions.
func (op *checkOperation) finish(cause error) error {
	closeErr, tempErr, scratchErr := op.release()
	return checkFailure(errors.Join(cause, closeErr, tempErr, scratchErr))
}

// complete finishes an operation whose result is ready. Output that failed to
// close is incomplete, so that failure still fails the operation, as do kept
// files and a short temporary folder left behind. A failure to remove the
// operation's own files does not change the result: complete keeps it in
// cleanupErr, and serve decides once the helper has exited and its recovery
// has run.
func (op *checkOperation) complete() error {
	closeErr, tempErr, scratchErr := op.release()
	if closeErr != nil || tempErr != nil || op.keepScratch {
		return checkFailure(errors.Join(closeErr, tempErr, scratchErr))
	}
	op.cleanupErr = scratchErr
	return nil
}

// release closes the operation's live handles and output, then removes its
// short temporary folder and its scratch unless a Go command group may still
// use them.
func (op *checkOperation) release() (closeErr, tempErr, scratchErr error) {
	closeErr = op.closeLive()
	if op.out != nil {
		closeErr = errors.Join(closeErr, op.out.close())
	}
	if op.keepScratch {
		return closeErr, nil, errors.New("the check files were kept because a Go command group may still be running")
	}
	tempErr = op.removeTempLink()
	_, scratchErr = removeCheckScratch(op.evidenceLock)
	return closeErr, tempErr, scratchErr
}

// checkFailure keeps the name and flags of a service error among err's
// causes, so the caller reports it as that service error.
func checkFailure(err error) error {
	if err == nil {
		return nil
	}
	var serviceErr *goa.ServiceError
	if errors.As(err, &serviceErr) {
		return goa.NewServiceError(err, serviceErr.Name, serviceErr.Timeout, serviceErr.Temporary, serviceErr.Fault)
	}
	return err
}

// message is the result message: the modules tested, whether the starter test
// module was left out, then the first failure and the end of its output,
// bounded as a whole.
func (op *checkOperation) message(failures []moduleOutcome, leftOutTestModule bool) string {
	head := fmt.Sprintf("tested %d module(s): ", len(op.copy.modules))
	list := strings.Join(op.copy.modules, ", ")
	note := ""
	if leftOutTestModule {
		note = ". " + skippedTestModuleNote
	}
	if len(failures) == 0 {
		return op.boundedMessage(head, list, note+". All passed.", nil)
	}
	f := failures[0]
	var b strings.Builder
	b.WriteString(note)
	switch f.step {
	case "download":
		fmt.Fprintf(&b, ". Dependencies for %s could not be prepared (go list exited %d). If Go reports a missing go.sum entry, or a go.mod update, call update_dependencies and check again.", f.dir, f.exitCode)
	case "importguard":
		fmt.Fprintf(&b, ". %s failed Studio package boundary and external client mock checks.", f.dir)
	default:
		fmt.Fprintf(&b, ". %s failed: go %s exited %d.", f.dir, f.step, f.exitCode)
	}
	if len(failures) > 1 {
		fmt.Fprintf(&b, " %d other module step(s) also failed.", len(failures)-1)
	}
	b.WriteString(" Read the full output with read_check_output(op_id). Last output:\n")
	return op.boundedMessage(head, list, b.String(), &f)
}

// boundedMessage assembles a result message of at most
// maxCheckMessageBytes from, in order: head, list, body, the end of the
// failed step's output when failed is non-nil, and the capture-gap note.
// head and body are short fixed sentences; list (module names, written
// files, refusal notes) and the output tail vary. list is cut to the room
// left, or to a quarter of it when output follows, with a pointer to
// read_check_output, which holds the full list; the tail gets the rest.
func (op *checkOperation) boundedMessage(head, list, body string, failed *moduleOutcome) string {
	gap := op.gapNote()
	room := maxCheckMessageBytes - len(head) - len(body) - len(gap)
	if failed == nil {
		return head + clipText(list, room) + body + gap
	}
	list = clipText(list, room/4)
	return head + list + body + op.out.tail(failed.start, failed.end, room-len(list)) + gap
}

// gapNote states the output that was not captured, or is empty when the
// capture is complete.
func (op *checkOperation) gapNote() string {
	if op.out.dropped == 0 {
		return ""
	}
	return fmt.Sprintf("\nOutput after byte %d was not captured: %d bytes dropped.", op.out.captured, op.out.dropped)
}

// moduleGrantRel returns the workspace module mod as a grant-relative slash
// path.
func (op *checkOperation) moduleGrantRel(mod string) string {
	return path.Join(op.workspaceRel, mod)
}

// workPath returns a disposable path for this check's native commands.
func (op *checkOperation) workPath(name string) string {
	if op.scratchDir == "" {
		return filepath.Join(op.dir, name)
	}
	return filepath.Join(op.scratchDir, name)
}

// openCheckEvidence binds file operations to the directory the caller
// already locked. A changed pathname never supplies the root.
func openCheckEvidence(lock *os.File) (*os.Root, error) {
	if err := verifyCheckEvidenceName(lock); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(lock.Name())
	if err != nil {
		return nil, err
	}
	named, err := root.Stat(".")
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	held, err := lock.Stat()
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	if !os.SameFile(held, named) {
		return nil, errors.Join(fmt.Errorf("check evidence directory %q changed", lock.Name()), root.Close())
	}
	return root, nil
}

// verifyCheckEvidenceName reports a moved, replaced or missing evidence path
// without following a link or touching the directory found there.
func verifyCheckEvidenceName(lock *os.File) error {
	held, err := lock.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(lock.Name())
	if err != nil {
		return fmt.Errorf("check evidence directory %q no longer identifies the held directory: %w", lock.Name(), err)
	}
	if !named.IsDir() || !os.SameFile(held, named) {
		return fmt.Errorf("check evidence directory %q changed", lock.Name())
	}
	return nil
}

// writeCheckEvidence publishes a complete artifact in the directory the
// operation owner opened. The writer streams into a private staging file so
// a partial result never replaces evidence a reader can open.
func writeCheckEvidence(evidence *os.Root, name string, write func(*os.File) error) error {
	staging := "." + name + "-" + newOperationID()
	file, err := evidence.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("stage %s: %w", name, err)
	}
	if err := errors.Join(write(file), file.Sync(), file.Close()); err != nil {
		return errors.Join(fmt.Errorf("save %s: %w", name, err), evidence.Remove(staging))
	}
	if err := evidence.Rename(staging, name); err != nil {
		return errors.Join(err, evidence.Remove(staging))
	}
	dir, err := evidence.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// removeOperationScratch removes only scratch belonging to the held
// operation. It leaves the evidence directory itself to the project state
// owner because removing it by name could unlink a replacement.
// scratchRemoved reports that this call verified and removed the temporary
// folder the operation's receipt records. Callers that need only the
// operation's files gone ignore it: a recorded folder already absent is no
// error.
func removeOperationScratch(lock *os.File) (scratchRemoved bool, retErr error) {
	root, err := openCheckEvidence(lock)
	if err != nil {
		return false, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	fd := int(lock.Fd())
	// All callers have either stopped their command groups or established
	// that none can be running. A crash during removal can now be recovered.
	if err := unix.Unlinkat(fd, activeCheckFile, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	scratchRemoved, err = removeRecordedCheckScratch(lock.Name(), fd)
	if err != nil {
		return false, err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return false, err
	}
	var errs []error
	for _, e := range entries {
		if slices.Contains([]string{
			outputFile, outputMetaFile, repositoryDiffFile, serviceImportsFile, importReportFile,
			baselineTestFailuresFile, baselineSourceFile,
		}, e.Name()) {
			continue
		}
		// Go can leave read-only temporary directories.
		walkErr := fs.WalkDir(root.FS(), e.Name(), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return root.Chmod(path, 0o700)
			}
			return nil
		})
		errs = append(errs, errors.Join(walkErr, root.RemoveAll(e.Name())))
	}
	return scratchRemoved, errors.Join(errors.Join(errs...), verifyCheckEvidenceName(lock))
}

// openLive binds the operation to the live source. The grant is the
// outermost source root this server accepted at startup (the initial
// workspace or its enclosing Git working tree), never re-derived from Git
// metadata that may have changed since; openLive opens it directly. It also
// holds the identity-verified workspace wsRoot. The kernel's stored paths of
// both held directories give one spelling for each, whatever spelling the
// operator or Git used, so the workspace must lie inside the grant by those
// names; a workspace moved elsewhere is refused. The workspace's identity is
// recorded so the copy and every publication either act on the verified
// directories or refuse.
func (op *checkOperation) openLive(wsRoot *os.Root, accepted []string) error {
	ws, err := wsRoot.Open(".")
	if err != nil {
		return fmt.Errorf("open the workspace: %w", err)
	}
	op.workspaceFD, err = unix.Openat(int(ws.Fd()), ".", openDirFlags, 0)
	if err := errors.Join(err, ws.Close()); err != nil {
		return fmt.Errorf("hold the workspace: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(op.workspaceFD, &st); err != nil {
		return fmt.Errorf("hold the workspace: %w", err)
	}
	op.workspaceID = fileID{dev: uint64(st.Dev), ino: st.Ino}
	accepted0 := outermost(accepted)
	if op.grantFD, err = unix.Open(accepted0, openDirFlags, 0); err != nil {
		return fmt.Errorf("open the source directory %s: %w", accepted0, err)
	}
	if op.grantRoot, err = abspath.FDPath(op.grantFD); err != nil {
		return fmt.Errorf("resolve the source directory %s: %w", accepted0, err)
	}
	wsPath, err := abspath.FDPath(op.workspaceFD)
	if err != nil {
		return fmt.Errorf("resolve the workspace: %w", err)
	}
	rel, err := filepath.Rel(op.grantRoot, wsPath)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return genhighbay.MakeUnprocessable(fmt.Errorf("workspace %s is outside %s, the source directory this server accepted at startup; if the workspace moved, move it back or stop and start Highbay from it", wsPath, op.grantRoot))
	}
	op.workspaceRel = filepath.ToSlash(rel)
	return nil
}

// liveDirAt opens the grant-relative directory rel of the live source
// without following a link. A directory inside the workspace is reached from
// the held workspace, so a replaced workspace path is never written; one
// outside it (a go.work above the workspace) from the held grant.
func (op *checkOperation) liveDirAt(rel string) (int, error) {
	if op.workspaceRel == "." {
		return openDirAt(op.workspaceFD, rel)
	}
	if rel == op.workspaceRel {
		return openDirAt(op.workspaceFD, ".")
	}
	if inner, ok := strings.CutPrefix(rel, op.workspaceRel+"/"); ok {
		return openDirAt(op.workspaceFD, inner)
	}
	return openDirAt(op.grantFD, rel)
}

// closeLive releases the held workspace and grant.
func (op *checkOperation) closeLive() error {
	err := errors.Join(closeFD(op.workspaceFD), closeFD(op.grantFD))
	op.workspaceFD, op.grantFD = -1, -1
	return err
}

// closeFD closes fd when it is open (non-negative).
func closeFD(fd int) error {
	if fd < 0 {
		return nil
	}
	return unix.Close(fd)
}

// clipText returns s cut to at most n bytes on a UTF-8 boundary, ending with
// a pointer to the full text in read_check_output when anything was cut.
func clipText(s string, n int) string {
	const more = " … (cut; read_check_output(op_id) has the full list)"
	if len(s) <= n {
		return s
	}
	if n < len(more) {
		return ""
	}
	k := n - len(more)
	for k > 0 && !utf8.RuneStart(s[k]) {
		k--
	}
	return s[:k] + more
}

// endCheckRequestSpan keeps expected worker refusals on the request's normal
// outcome path. Internal helper and cleanup spans still record actual errors.
func endCheckRequestSpan(span trace.Span, err error) {
	if expectedRequestRefusal(err) {
		span.End()
		return
	}
	endCheckSpan(span, err)
}

// summarizeCheckFailure gives a failed check_project or update_dependencies
// a code-authored sentence without paths or raw error text, on its span and
// on the request span that carries it, so the diagnostics history says why it
// failed. A failure the sentence cannot name keeps the history's own wording.
// operation is the context the helper ran under, which holds why it ended.
func summarizeCheckFailure(request, span trace.Span, name string, operation context.Context, err error, timeout time.Duration) {
	summary := checkFailureSummary(operation, err, timeout)
	if summary == "" {
		return
	}
	public := attribute.String(traceview.SummaryAttribute, summary)
	span.SetAttributes(public)
	if named, ok := request.(interface{ Name() string }); ok && named.Name() == "highbay.request."+name {
		request.SetAttributes(public)
	}
}

// checkFailureSummary names why a check operation that ran its helper failed.
// An unconfirmed stop takes precedence over the deadline: a caller must
// verify the commands ended before retrying.
// A refusal whose tool error is the caller's instruction, such as a busy
// working copy or a machine without Go, is the outcome the caller received,
// even when the operation's context ended after it: it returns "" for such a
// refusal, as for no failure, so the history keeps the refusal's own wording.
// The time limit and a cancellation are read from the operation's own
// context: the helper runs in another process and its error reaches this one
// as text. Only the limit checkDeadline set names the configured duration; a
// deadline the caller brought is reported as the caller's.
func checkFailureSummary(operation context.Context, err error, timeout time.Duration) string {
	if reason, stopped := stopUnconfirmed(err, "check"); stopped {
		return reason
	}
	if err == nil || expectedRequestRefusal(err) {
		return ""
	}
	switch {
	case errors.Is(context.Cause(operation), errCheckTimeLimit):
		return fmt.Sprintf("Stopped at its time limit of %s. Call it again; a first run may download modules.", timeout)
	case errors.Is(operation.Err(), context.DeadlineExceeded):
		// A deadline the caller set, shorter than the check's own limit.
		return "Stopped at the caller's deadline before it finished. Call it again with more time."
	case operation.Err() != nil:
		return "Canceled before it finished: the caller went away or the server was stopping."
	default:
		return "The check helper failed before it produced a result. Call it again."
	}
}

// endCheckSpan records a failed operation's error with error status and
// ends span. A failing go test is an outcome, not an error.
func endCheckSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "check operation failed")
	}
	span.End()
}

// checkTracer returns a tracer from the provider of the span in ctx, so a
// check helper's spans join the trace highbay serve passed it, and code run
// without a span records nothing.
func checkTracer(ctx context.Context) trace.Tracer {
	return trace.SpanFromContext(ctx).TracerProvider().Tracer("highbay/controlplane")
}

// newOperationID returns a random 32-hex operation ID.
func newOperationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// outermost returns the root among roots that contains every other root:
// the enclosing Git working tree when there is one.
func outermost(roots []string) string {
	best := ""
	for _, r := range roots {
		if best == "" || len(r) < len(best) {
			best = r
		}
	}
	return best
}

// capWriter writes captured output to a file up to a fixed limit, counting
// every byte past it as dropped so the gap is stated, never hidden.
type capWriter struct {
	// mu serializes writes from the command's stdout and stderr streams.
	mu sync.Mutex
	// f is the output file.
	f *os.File
	// limit is maxCheckLogBytes.
	limit int64
	// captured counts bytes written to f.
	captured int64
	// dropped counts bytes that were not captured: past limit, or after a
	// write failure.
	dropped int64
	// err is the first write failure; nothing is written after it and
	// close reports it.
	err error
	// evidence is borrowed from the operation until its result is returned.
	evidence *os.Root
}

// maxCheckLogBytes bounds one operation's retained output on operator disk.
const maxCheckLogBytes = 64 << 20

// newCapWriter creates the output file within the held evidence directory.
func newCapWriter(evidence *os.Root) (*capWriter, error) {
	f, err := evidence.OpenFile(outputFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create check output: %w", err)
	}
	return &capWriter{f: f, limit: maxCheckLogBytes, evidence: evidence}, nil
}

// Write implements io.Writer, never failing the stream, so the command's
// output is drained to the end: bytes past the limit, and every byte after a
// write failure, are counted as dropped, and close reports the failure.
func (w *capWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := int64(0)
	if keep := min(int64(len(p)), max(w.limit-w.captured, 0)); keep > 0 && w.err == nil {
		n, err := w.f.Write(p[:keep])
		written = int64(n)
		w.err = err
	}
	w.captured += written
	w.dropped += int64(len(p)) - written
	return len(p), nil
}

// size returns the bytes captured so far.
func (w *capWriter) size() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.captured
}

// tail returns the end of the output between start and end as at most n
// bytes of valid UTF-8 text, read back from the output file.
func (w *capWriter) tail(start, end int64, n int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	from := max(start, end-int64(max(n, 0)))
	buf := make([]byte, end-from)
	r, err := w.evidence.Open(outputFile)
	if err != nil {
		return ""
	}
	defer r.Close()
	k, _ := r.ReadAt(buf, from)
	buf = buf[:k]
	if from > start {
		// Start at a character boundary rather than inside the character
		// the cut would split.
		for skipped := 0; skipped < utf8.UTFMax-1 && len(buf) > 0 && !utf8.RuneStart(buf[0]); skipped++ {
			buf = buf[1:]
		}
	}
	// Invalid bytes grow to U+FFFD in the text the caller receives; keep the
	// last n bytes of that text, starting on a character.
	text := validText(buf)
	if cut := len(text) - max(n, 0); cut > 0 {
		text = text[cut:]
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
	}
	return text
}

// close closes the file, records the byte counts for read_check_output,
// and returns the first write failure, if any.
func (w *capWriter) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var captureErr error
	if w.err != nil {
		captureErr = fmt.Errorf("capture check output after byte %d (%d bytes not captured): %w", w.captured, w.dropped, w.err)
	}
	raw, err := json.Marshal(outputMeta{Captured: w.captured, Dropped: w.dropped})
	if err != nil {
		return errors.Join(captureErr, w.f.Close(), err)
	}
	return errors.Join(captureErr, w.f.Close(), w.evidence.WriteFile(outputMetaFile, raw, 0o600))
}

// outputMeta is the saved byte accounting of one operation's output.
type outputMeta struct {
	// Captured is the number of bytes in output.log.
	Captured int64 `json:"captured"`
	// Dropped is the number of bytes past the capture limit.
	Dropped int64 `json:"dropped"`
}

var _ io.Writer = (*capWriter)(nil)
