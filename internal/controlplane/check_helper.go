// This file supervises native Go commands for each project check operation.
// When highbay serve exits, the helper stops its commands and finishes output.

// highbay serve binds the workspace, creates the operation directory and takes
// an exclusive flock on it, then starts the helper the composition root
// bound (CheckHelper, `highbay check-run`) in its own session:
//
//	stdin   one JSON checkHelperSpec; stdin then stays open, and its end
//	        (serve canceled the operation or exited) cancels the operation
//	stdout  one JSON checkHelperResult, written once the directory is final
//	stderr  diagnostics; serve keeps the first maxCheckMessageBytes
//	fd 3    the locked operation directory, held until the helper exits
//	fd 4    the live grant directory serve verified
//	fd 5    the identity-verified workspace directory
//
// The helper is the only writer of the operation's output and
// scratch while it runs. A later server opens a new operation directory and
// cannot discard files that a previous command might still be using.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// CheckHelper returns a new, unstarted command that runs this program's
	// check helper role, which calls RunCheckHelper with the program's own
	// standard streams. The control plane sets the command's standard
	// streams, extra descriptors and session before starting it, so the
	// returned command must not set them; it inherits the server's
	// environment unless it sets one. The composition root binds it: highbay
	// serve binds `highbay check-run`.
	CheckHelper func() *exec.Cmd

	// checkHelperSpec is what highbay serve sends a check helper on stdin: the
	// operation to run and the facts serve verified when it bound the
	// workspace. The helper checks its inherited descriptors against it.
	checkHelperSpec struct {
		// Tool names the operation, one of the checkTool constants.
		Tool string `json:"tool"`
		// OpID is the operation ID, the name of Dir.
		OpID string `json:"op_id"`
		// Dir is the absolute operation directory, descriptor 3.
		Dir string `json:"dir"`
		// ScratchDir is the physical directory staged for this check.
		ScratchDir string `json:"scratch_dir"`
		// GrantRoot is the kernel's path of the live grant, descriptor 4.
		GrantRoot string `json:"grant_root"`
		// WorkspaceRel is the workspace's slash path inside the grant.
		WorkspaceRel string `json:"workspace_rel"`
		// WorkspaceDev and WorkspaceIno identify the workspace, descriptor 5.
		WorkspaceDev uint64 `json:"workspace_dev"`
		WorkspaceIno uint64 `json:"workspace_ino"`
		// CheckTimeout is the configured timeout for check diagnostics. For a
		// baseline it is the remaining local-work budget after source export.
		// The dependency check names none and leaves it zero.
		CheckTimeout time.Duration `json:"check_timeout"`
		// OriginalTestModule names the export containing original tests against
		// the fix. An empty name means no paired repair.
		OriginalTestModule string `json:"original_test_module,omitempty"`
		// StoredEvaluator is true when the project verifies with stored
		// verification settings, so check_project and update_dependencies
		// include eval/.
		StoredEvaluator bool `json:"stored_evaluator,omitempty"`
		// SliceServiceKey selects the Build inventory entry for package checks
		// and shared non-service packages when checking a Studio service slice.
		SliceServiceKey string `json:"slice_service_key,omitempty"`
		// StudioImportInventory carries the immutable gen/highbay_imports.json
		// bytes read from the Studio build's active base generation commit.
		StudioImportInventory []byte `json:"studio_import_inventory,omitempty"`
		// StudioBaseGoMod carries the immutable go.mod bytes from the Studio
		// build's active base generation commit.
		StudioBaseGoMod []byte `json:"studio_base_go_mod,omitempty"`
		// StudioBaseModules names nested modules already present at the base.
		StudioBaseModules []string `json:"studio_base_modules,omitempty"`
		// StudioReplacementPackages names changed packages tested from the root.
		StudioReplacementPackages []importguard.ReplacementPackage `json:"studio_replacement_packages,omitempty"`
		// StudioKnownImports lists the service-source issues the owner approved
		// for the build's starting project commit. serve reads them; the
		// checked tree never supplies them. Empty keeps every finding.
		StudioKnownImports []importguard.SourceIssue `json:"studio_known_imports,omitempty"`
		// StudioPathRefusal names an edit the slice cannot make.
		StudioPathRefusal string `json:"studio_path_refusal,omitempty"`
		// Commit is the full ID of the commit whose module the dependency
		// check reads: the module at WorkspaceRel in the Git repository held
		// as the grant. Every other tool leaves it empty.
		Commit string `json:"commit,omitempty"`
		// TraceContext carries the W3C trace context of serve's request span,
		// so the helper's spans are its children.
		TraceContext map[string]string `json:"trace_context"`
	}

	// checkHelperResult carries the tool's result or caller-facing error.
	// Studio dependency updates may also propose manifests for serve to commit.
	checkHelperResult struct {
		// Check is check_project's finished verdict.
		Check *genhighbay.ProjectCheckCompleted `json:"check,omitempty"`
		// Baseline is the terminal result of the owner's module check.
		Baseline *baselineOutcome `json:"baseline,omitempty"`
		// Repair is a complete result or a setup failure for one repair check.
		Repair *genhighbay.RepairCheck `json:"repair,omitempty"`
		// OriginalTestProof records original package coverage of a shared run.
		OriginalTestProof *genhighbay.RepairCheck `json:"original_test_proof,omitempty"`
		// Update is update_dependencies' result.
		Update *genhighbay.UpdateDependenciesResult `json:"update,omitempty"`
		// StudioManifests holds a changed root manifest pair from private scratch.
		StudioManifests map[string]string `json:"studio_manifests,omitempty"`
		// ModuleFloors is the saved dependency check's outcome.
		ModuleFloors *moduleFloorsOutcome `json:"module_floors,omitempty"`
		// Error is the operation's caller-facing error.
		Error *checkHelperError `json:"error,omitempty"`
		// CleanupError says why the helper could not remove the operation's
		// files after its result was ready. It accompanies a result, never
		// an error, and leaves that result as it is: serve keeps it once its
		// own recovery has removed the files.
		CleanupError string `json:"cleanup_error,omitempty"`
	}

	// checkHelperError is a caller-facing error carried from the helper to
	// serve: a named service error keeps its name and flags, so HTTP and
	// MCP report it as before.
	checkHelperError struct {
		// Name is the service error name, or empty for an unnamed error.
		Name string `json:"name"`
		// Message is the complete error text, including the output ID.
		Message string `json:"message"`
		// Timeout, Temporary and Fault are the service error's flags.
		Timeout   bool `json:"timeout"`
		Temporary bool `json:"temporary"`
		Fault     bool `json:"fault"`
	}

	// boundedBuffer keeps the first n bytes written to it and accepts the
	// rest without keeping it, so a helper's diagnostics never block it.
	boundedBuffer struct {
		// buf holds the kept bytes.
		buf bytes.Buffer
		// n is how many bytes buf may hold.
		n int
	}
)

const (
	// The checkTool constants name the operations a check helper runs.
	checkToolProject       = "check_project"
	checkToolDependencies  = "update_dependencies"
	checkToolBaseline      = "run_baseline_check"
	checkToolRepair        = "check_test_repair"
	checkToolOriginalTests = "check_original_repair_tests"
	checkToolModuleFloors  = "check_module_floors"
	// checkHelperDirFD, checkHelperGrantFD and checkHelperWorkspaceFD are
	// the descriptors a check helper inherits: the locked operation
	// directory, the live grant and the workspace.
	checkHelperDirFD       = 3
	checkHelperGrantFD     = 4
	checkHelperWorkspaceFD = 5
	// checkHelperScratchFD holds the operation's disposable execution files.
	checkHelperScratchFD = 6
)

// errServeReleased is the cancellation cause a check helper records when
// its stdin ends: highbay serve canceled the operation or exited.
var errServeReleased = errors.New("highbay serve canceled the operation or exited")

// errCheckTimeLimit is the cancellation cause of a check operation that
// reached the server's configured check timeout, which tells that limit from
// a deadline the caller set.
var errCheckTimeLimit = errors.New("the check reached its configured time limit")

// RunCheckHelper runs checks for the project server. It validates its source
// and operation descriptors, supervises native commands until they finish or
// the server lease ends, and returns the result on the helper's output stream.
// resolveGo reads the developer's Go settings under ctx, as ReadGoEnv does.
// When ctx ends the read, its error wraps context.Cause(ctx); any other error
// means the settings could not be read, and makes the operation unavailable.
// Only the resolver knows whether the operation's end stopped its read, so a
// context that ends after it returned, during cleanup, does not turn a machine
// without Go into a canceled check.
func RunCheckHelper(
	resolveGo func(context.Context) (CheckGo, error), tp trace.TracerProvider,
	stdin io.Reader, stdout io.Writer,
) error {
	// A write to a closed stdout or stderr must not kill the helper before
	// it has cleaned up after a server that died; it fails instead.
	signal.Ignore(syscall.SIGPIPE)
	dec := json.NewDecoder(stdin)
	dec.DisallowUnknownFields()
	var spec checkHelperSpec
	if err := dec.Decode(&spec); err != nil {
		return fmt.Errorf("read the check helper spec: %w", err)
	}
	if err := spec.validate(); err != nil {
		return err
	}
	op, dir, err := openCheckHelperOperation(spec)
	if err != nil {
		return err
	}
	// Drop the helper's copy last. A surviving server still owns the lock
	// through its wait and recovery. If the server exited, this copy protects
	// the operation until the helper finishes.
	defer dir.Close()
	defer unix.Close(checkHelperScratchFD)
	op.evidenceLock = dir
	op.evidenceFiles, err = openCheckEvidence(dir)
	if err != nil {
		return err
	}
	defer op.evidenceFiles.Close()
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier(spec.TraceContext))
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go watchServe(io.MultiReader(dec.Buffered(), stdin), cancel)

	ctx, span := tp.Tracer("highbay/controlplane").Start(ctx, "highbay.check.helper", trace.WithAttributes(
		attribute.String("highbay.check.tool", spec.Tool),
		attribute.String("highbay.check.op_id", spec.OpID),
	))
	var result checkHelperResult
	prepare := ctx
	var cancelPreparation context.CancelFunc
	if spec.Tool == checkToolBaseline {
		prepare, cancelPreparation = context.WithTimeoutCause(ctx, spec.CheckTimeout, errCheckTimeLimit)
		defer cancelPreparation()
	}
	if spec.Tool == checkToolModuleFloors {
		// The dependency check runs Go through a design evaluator, as the
		// server's design checks do, not with the Go settings resolveGo reads
		// for project checks.
		result.ModuleFloors, err = op.checkModuleFloors(ctx, spec.Commit)
	} else if op.goTool, err = resolveGo(prepare); err != nil {
		// The operation's end stopped the read only if the resolver's error
		// carries the cause it ended with; a genuine failure never does.
		canceled := errors.Is(err, context.Cause(prepare))
		cleanupErr := errors.Join(op.closeLive(), removeOperationScratch(dir))
		if canceled {
			err = errors.Join(
				fmt.Errorf("check was canceled while reading the local Go settings: %w", context.Cause(prepare)),
				err, cleanupErr,
			)
		} else {
			err = genhighbay.MakeUnavailable(errors.Join(err, cleanupErr))
		}
	} else {
		switch spec.Tool {
		case checkToolProject:
			result.Check, err = op.checkProject(ctx)
		case checkToolDependencies:
			result, err = op.updateDependencies(ctx)
		case checkToolBaseline:
			result.Baseline, err = op.checkBaseline(ctx, prepare, cancelPreparation)
		case checkToolRepair, checkToolOriginalTests:
			result, err = op.checkRepair(ctx, spec.Tool == checkToolOriginalTests, spec.OriginalTestModule)
		}
	}
	// A baseline that reached its local budget reports that cause. Kept files
	// need no result: the server sees the operation's marker remain and
	// reports that the Go commands may still run, whatever the helper sent.
	if err != nil && spec.Tool == checkToolBaseline && errors.Is(err, errCheckTimeLimit) {
		result.Baseline = interruptedBaseline("time_limit", err.Error())
	}
	// An interrupted check can carry a confirmed cause or partial test
	// evidence while the helper traces the error that ended it.
	if err != nil && result.Baseline == nil && (result.Repair == nil || result.Repair.State != "interrupted") {
		result = checkHelperResult{Error: newCheckHelperError(err)}
	}
	// A ready result whose files remain goes to serve with that failure,
	// which serve's recovery decides.
	if op.cleanupErr != nil {
		span.RecordError(fmt.Errorf("remove the check's files: %w", op.cleanupErr))
		if result.Error == nil {
			result.CleanupError = op.cleanupErr.Error()
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		span.AddEvent("operation_canceled", trace.WithAttributes(attribute.String("highbay.check.reason", cause.Error())))
	}
	endCheckSpan(span, err)
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode the check result: %w", err)
	}
	if _, err := stdout.Write(append(raw, '\n')); err != nil {
		return fmt.Errorf("write the check result: %w", err)
	}
	return nil
}

// Write keeps what fits and reports every byte as written.
func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.n - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// lockNewOperationDir creates the operation directory dir and returns it
// open with an exclusive flock held, which highbay serve hands to the check
// helper. A directory that cannot be locked is removed.
func lockNewOperationDir(dir string) (*os.File, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create check directory %s: %w", dir, err)
	}
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open check directory %s: %w", dir, err), os.Remove(dir))
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("lock check directory %s: %w", dir, err), os.Remove(dir), unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), dir), nil
}

// releaseCheckLock ends ownership before closing its descriptor. An
// unrelated child between fork and exec can still hold a close-on-exec
// copy. Only the owner may release this lock, after the helper exits or
// when no helper started.
func releaseCheckLock(lock *os.File) error {
	return errors.Join(unix.Flock(int(lock.Fd()), unix.LOCK_UN), lock.Close())
}

// discardUnstartedCheck removes staged files before releasing a lock that
// was never handed to a running helper.
func discardUnstartedCheck(lock *os.File) error {
	return errors.Join(removeOperationScratch(lock), releaseCheckLock(lock))
}

// dupDirectory returns a close-on-exec duplicate of the held directory fd,
// which exec gives a child as one of its extra descriptors.
func dupDirectory(fd int, name string) (*os.File, error) {
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("duplicate the held %s directory: %w", name, err)
	}
	return os.NewFile(uintptr(dup), name), nil
}

// openCheckHelperOperation binds the descriptors a check helper inherited
// to spec. Close-on-exec keeps the lock and the verified directories out
// of Go commands. The returned directory holds the operation lock.
func openCheckHelperOperation(spec checkHelperSpec) (*checkOperation, *os.File, error) {
	for _, fd := range []int{checkHelperDirFD, checkHelperGrantFD, checkHelperWorkspaceFD, checkHelperScratchFD} {
		syscall.CloseOnExec(fd)
	}
	var held, named, ws unix.Stat_t
	if err := errors.Join(unix.Fstat(checkHelperDirFD, &held), unix.Lstat(spec.Dir, &named), unix.Fstat(checkHelperWorkspaceFD, &ws)); err != nil {
		return nil, nil, fmt.Errorf("inspect the check helper's descriptors: %w", err)
	}
	grantRoot, err := abspath.FDPath(checkHelperGrantFD)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("resolve the check helper's grant descriptor: %w", err)
	case held.Dev != named.Dev || held.Ino != named.Ino:
		return nil, nil, fmt.Errorf("descriptor %d is not the operation directory %s", checkHelperDirFD, spec.Dir)
	case grantRoot != spec.GrantRoot:
		return nil, nil, fmt.Errorf("descriptor %d is %s, not the grant %s", checkHelperGrantFD, grantRoot, spec.GrantRoot)
	case uint64(ws.Dev) != spec.WorkspaceDev || ws.Ino != spec.WorkspaceIno:
		return nil, nil, fmt.Errorf("descriptor %d is not the verified workspace", checkHelperWorkspaceFD)
	}
	scratchPath, err := abspath.FDPath(checkHelperScratchFD)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve the check execution descriptor: %w", err)
	}
	if scratchPath != spec.ScratchDir {
		return nil, nil, errors.New("the check execution directory changed before launch")
	}
	if err := verifyCheckExecution(checkHelperDirFD, checkHelperScratchFD, spec.OpID); err != nil {
		return nil, nil, err
	}
	var inventory importguard.Inventory
	if spec.SliceServiceKey != "" {
		inventory, err = importguard.ParseInventory(spec.StudioImportInventory)
		if err != nil {
			return nil, nil, fmt.Errorf("parse Studio import inventory in check helper: %w", err)
		}
		if _, found := inventory[spec.SliceServiceKey]; !found {
			return nil, nil, fmt.Errorf("build inventory is missing the assigned service %q", spec.SliceServiceKey)
		}
	}
	op := &checkOperation{
		id:                        spec.OpID,
		dir:                       spec.Dir,
		scratchDir:                spec.ScratchDir,
		grantRoot:                 spec.GrantRoot,
		grantFD:                   checkHelperGrantFD,
		workspaceFD:               checkHelperWorkspaceFD,
		workspaceID:               fileID{dev: spec.WorkspaceDev, ino: spec.WorkspaceIno},
		workspaceRel:              spec.WorkspaceRel,
		checkTimeout:              spec.CheckTimeout,
		storedEvaluator:           spec.StoredEvaluator,
		sliceServiceKey:           spec.SliceServiceKey,
		studioImportInventory:     inventory,
		studioBaseGoMod:           spec.StudioBaseGoMod,
		studioBaseModules:         spec.StudioBaseModules,
		studioReplacementPackages: spec.StudioReplacementPackages,
		studioKnownImports:        spec.StudioKnownImports,
		studioPathRefusal:         spec.StudioPathRefusal,
	}
	return op, os.NewFile(checkHelperDirFD, spec.Dir), nil
}

// watchServe reads the rest of the helper's stdin, which highbay serve never
// writes to after the spec, and cancels the operation when it ends: serve
// closed it to cancel the operation, or exited. A read error ends it the
// same way.
func watchServe(rest io.Reader, cancel context.CancelCauseFunc) {
	_, err := io.Copy(io.Discard, rest)
	cancel(errors.Join(errServeReleased, err))
}

// decodeCheckHelperResult strictly decodes the helper's stdout as one
// result for tool: exactly one field set, the tool's own result valid for
// its generated contract, or an error with a message.
func decodeCheckHelperResult(raw []byte, tool string) (checkHelperResult, error) {
	// The helper's stdout is a live protocol between the server and its own
	// child process, not a saved record, so it stays strict about unknown
	// fields unlike the saved-record decoders.
	var r checkHelperResult
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return checkHelperResult{}, fmt.Errorf("decode the check result: %w", errors.New("the record is not a JSON object"))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return checkHelperResult{}, fmt.Errorf("decode the check result: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return checkHelperResult{}, fmt.Errorf("decode the check result: %w", errors.New("trailing data after the record"))
	}
	if r.OriginalTestProof != nil && r.Repair == nil {
		return checkHelperResult{}, errors.New("a shared original test proof requires a candidate repair result")
	}
	if r.CleanupError != "" && (r.Error != nil || r.Check == nil && r.Baseline == nil && r.Repair == nil && r.Update == nil) {
		return checkHelperResult{}, errors.New("the check helper reported a cleanup failure without a result")
	}
	if r.Baseline != nil {
		validState := false
		switch r.Baseline.State {
		case "passed", "setup_failed", "tests_failed":
			validState = r.Baseline.FailureReason == nil
		case "interrupted":
			reason := r.Baseline.FailureReason
			validState = reason != nil && *reason == "time_limit"
		}
		if validState && tool == checkToolBaseline && r.Repair == nil && r.Check == nil && r.Update == nil &&
			r.StudioManifests == nil && r.Error == nil && r.Baseline.Message != "" {
			return r, nil
		}
		return checkHelperResult{}, errors.New("the check helper did not return a valid baseline result")
	}
	if r.ModuleFloors != nil {
		if tool == checkToolModuleFloors && r.Check == nil && r.Update == nil && r.StudioManifests == nil &&
			r.Error == nil && r.Repair == nil && r.OriginalTestProof == nil {
			return r, r.ModuleFloors.validate()
		}
		return checkHelperResult{}, errors.New("the check helper did not return a valid dependency check result")
	}
	if r.Repair != nil {
		if (tool == checkToolRepair || tool == checkToolOriginalTests) && r.Check == nil && r.Update == nil &&
			r.StudioManifests == nil && r.Error == nil && r.Repair.State != "running" {
			if proof := r.OriginalTestProof; proof != nil {
				if tool != checkToolRepair || r.Repair.State != "passed" || proof.OpID != r.Repair.OpID ||
					(proof.State != "passed" && proof.State != "setup_failed") {
					return checkHelperResult{}, errors.New("the check helper did not return a valid shared original test proof")
				}
				if err := genhighbay.ValidateRepairCheckValue(proof); err != nil {
					return checkHelperResult{}, err
				}
			}
			return r, genhighbay.ValidateRepairCheckValue(r.Repair)
		}
		return checkHelperResult{}, errors.New("the check helper did not return a valid repair result")
	}
	switch {
	case r.Error != nil && r.Check == nil && r.Update == nil && r.StudioManifests == nil && r.Error.Message != "":
		return r, nil
	case r.Check != nil && r.Update == nil && r.Error == nil && r.StudioManifests == nil && tool == checkToolProject:
		return r, genhighbay.ValidateProjectCheckCompletedValue(r.Check)
	case r.Update != nil && r.Check == nil && r.Error == nil && tool == checkToolDependencies:
		for name := range r.StudioManifests {
			if name != "go.mod" && name != "go.sum" {
				return checkHelperResult{}, errors.New("the Studio dependency proposal contains an unexpected file")
			}
		}
		if r.StudioManifests != nil && r.StudioManifests["go.mod"] == "" {
			return checkHelperResult{}, errors.New("the Studio dependency proposal has no go.mod")
		}
		return r, genhighbay.ValidateUpdateDependenciesResultValue(r.Update)
	}
	return checkHelperResult{}, fmt.Errorf("the check helper did not return one %s result or error", tool)
}

// newCheckHelperError carries err to serve, keeping a named service error's
// name and flags.
func newCheckHelperError(err error) *checkHelperError {
	e := &checkHelperError{Message: err.Error()}
	var serviceErr *goa.ServiceError
	if errors.As(err, &serviceErr) {
		e.Name, e.Timeout, e.Temporary, e.Fault = serviceErr.Name, serviceErr.Timeout, serviceErr.Temporary, serviceErr.Fault
	}
	return e
}

// stageModuleManifest copies the root and replacement manifests into dstDir
// so the dependency download uses a writable module without source code.
func stageModuleManifest(ctx context.Context, srcDir, dstDir string) (retErr error) {
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return fmt.Errorf("create manifest staging directory: %w", err)
	}
	var goMod string
	for _, name := range []string{"go.mod", "go.sum"} {
		src := filepath.Join(srcDir, name)
		info, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) && name == "go.sum" {
			continue
		}
		if err != nil {
			return fmt.Errorf("stat %s for dependency download: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", name)
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("read %s for dependency download: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), raw, 0o600); err != nil {
			return fmt.Errorf("stage %s for dependency download: %w", name, err)
		}
		if name == "go.mod" {
			goMod = string(raw)
		}
	}
	return designeval.StageContractPackageInputs(ctx, dstDir, nil, map[string]string{"go.mod": goMod}, designeval.SourceFromRoot(root))
}

// runCheckHelper runs tool for the open build's builder copy. The workspace
// lifetime gate and builder turn cover readiness, binding, the helper's whole
// execution and cleanup, so assignment reads cannot move a copy still in use.
// The Builder receives the operation ID for saved output if the helper fails.
// Source copying and manifest publication stay in the Builder's copy.
func (c *ControlPlane) runCheckHelper(ctx context.Context, tool string) (res checkHelperResult, retErr error) {
	return c.runCheckHelperWithOpID(ctx, tool, newOperationID(), nil)
}

// runCheckHelperWithOpID runs tool for the open build's builder copy using a
// caller-supplied operation ID so server-owned check_project callers can report
// op_id immediately while the check continues in the background.
func (c *ControlPlane) runCheckHelperWithOpID(
	ctx context.Context, tool, opID string, onCopyReady func(folder string),
) (res checkHelperResult, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return checkHelperResult{}, errors.New("authenticated principal is required")
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	wsDir := c.activeWorkspaceDir
	if err := ctx.Err(); err != nil {
		return checkHelperResult{}, err
	}
	slot, releaseTurn, turnErr := c.acquireBuilderCallerTurn(
		principal,
		fmt.Sprintf("The builder's working copy is in use; call %s again when the current operation finishes.", tool),
	)
	if turnErr != nil {
		return checkHelperResult{}, turnErr
	}
	defer releaseTurn()
	if tool != checkToolProject {
		c.clearUnconsumedCheck(slot)
	}
	if tool == checkToolDependencies {
		c.mu.RLock()
		_, openFound, openErr := c.cards.loadOpenBuild()
		c.mu.RUnlock()
		if openErr != nil {
			return checkHelperResult{}, openErr
		}
		if openFound {
			c.baseGenMu.Lock()
			defer c.baseGenMu.Unlock()
			work, cancel := c.checkDeadline(context.WithoutCancel(ctx))
			resumeErr := c.resumePendingBaseGeneration(work, wsDir)
			cancel()
			if resumeErr != nil {
				return checkHelperResult{}, resumeErr
			}
		}
	}
	ready, err := c.builderCopyReadyForSlot(ctx, wsDir, tool, slot)
	if err != nil {
		return checkHelperResult{}, err
	}
	if onCopyReady != nil {
		onCopyReady(ready.folder)
	}
	var sliceSnap *studioSliceCheckSnapshot
	var inventoryBytes []byte
	var knownImports []importguard.SourceIssue
	if tool == checkToolProject && ready.sliceServiceKey != "" {
		sliceSnap, err = c.prepareStudioSliceCheckSnapshot(ctx, ready)
		if err != nil {
			return checkHelperResult{}, err
		}
		inventoryBytes = sliceSnap.importInventory
		// Only the saved target can identify approved imports or another
		// Builder's migration work. The checked copy never supplies either.
		knownImports, err = c.sliceServiceImports(
			ctx, ready.repo, sliceSnap.prefix, ready.build.file.sliceCheckTarget(), ready.sliceServiceKey,
		)
		if err != nil {
			return checkHelperResult{}, err
		}
	} else if ready.sliceServiceKey != "" {
		_, prefix, err := resolveStarterRepo(ctx, wsDir)
		if err != nil {
			return checkHelperResult{}, err
		}
		inventoryBytes, _, err = readStudioImportInventory(
			ctx, ready.repo, prefix, ready.build.file.CurrentBaseCommit(),
		)
		if err != nil {
			return checkHelperResult{}, err
		}
	}
	op := &checkOperation{id: opID, dir: filepath.Join(c.checkWorkDir, opID), grantFD: -1, workspaceFD: -1}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("highbay.check.op_id", op.id))
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return checkHelperResult{}, err
	}
	defer func() {
		retErr = errors.Join(retErr, op.closeLive())
		if lock != nil {
			retErr = errors.Join(retErr, discardUnstartedCheck(lock))
		}
	}()
	if sliceSnap != nil && sliceSnap.clean {
		if err := op.prepareScratch(lock, ""); err != nil {
			return checkHelperResult{}, err
		}
		source := op.workPath("src")
		if err := os.Mkdir(source, 0o700); err != nil {
			return checkHelperResult{}, err
		}
		if err := exportCommitToDir(ctx, ready.repo, sliceSnap.commit, source); err != nil {
			return checkHelperResult{}, err
		}
		if err := op.openExportedSliceTree(source, sliceSnap.prefix); err != nil {
			return checkHelperResult{}, err
		}
	} else {
		_, project, err := openModuleRootWithIdentity(wsDir, c.boundWorkspaceDev, c.boundWorkspaceIno)
		if err != nil {
			return checkHelperResult{}, err
		}
		if err := errors.Join(op.openBuilderLive(project, ready), project.Close()); err != nil {
			return checkHelperResult{}, err
		}
		if err := op.prepareScratch(lock, op.grantRoot); err != nil {
			return checkHelperResult{}, err
		}
	}
	spec := checkHelperSpec{
		Tool:                  tool,
		OpID:                  op.id,
		Dir:                   op.dir,
		GrantRoot:             op.grantRoot,
		WorkspaceRel:          op.workspaceRel,
		WorkspaceDev:          op.workspaceID.dev,
		WorkspaceIno:          op.workspaceID.ino,
		CheckTimeout:          c.checkTimeout,
		StoredEvaluator:       c.storedEvaluator(),
		SliceServiceKey:       ready.sliceServiceKey,
		StudioImportInventory: inventoryBytes,
		StudioKnownImports:    knownImports,
		TraceContext:          map[string]string{},
	}
	if sliceSnap != nil {
		spec.StudioBaseGoMod = sliceSnap.baseGoMod
		spec.StudioBaseModules = sliceSnap.baseModules
		spec.StudioReplacementPackages = sliceSnap.replacementPackages
		spec.StudioPathRefusal = sliceSnap.pathRefusal
	}
	propagation.TraceContext{}.Inject(ctx, propagation.MapCarrier(spec.TraceContext))
	helperLock := lock
	lock = nil
	result, err := c.startCheckHelper(ctx, spec, helperLock, op)
	if err != nil {
		return result, err
	}
	if result.Check != nil {
		// The verdict belongs to the build whose copy was just checked, and
		// is saved before the copy's turn passes to another check.
		result.Check.NextActions = []genhighbay.BuilderNextAction{}
		if recErr := c.recordStudioSliceCheck(ctx, ready, sliceSnap, op.id, result.Check); recErr != nil {
			return checkHelperResult{}, recErr
		}
		if !result.Check.Passed {
			result.Check.NextActions = []genhighbay.BuilderNextAction{"read_check_output", "check_project"}
		}
	}
	if result.StudioManifests != nil {
		if baseErr := c.finishStudioDependencyUpdate(ctx, ready, result.Update, result.StudioManifests); baseErr != nil {
			return checkHelperResult{}, baseErr
		}
	}
	return result, nil
}

// withCheckOutputReference points tool callers to saved output without mixing
// tool guidance into the diagnostics stored for a baseline check.
func withCheckOutputReference(err error, opID string) error {
	message := fmt.Errorf("%w\nRead saved output with read_check_output(op_id: %q); output may be incomplete.", err, opID)
	var serviceErr *goa.ServiceError
	if errors.As(err, &serviceErr) {
		result := goa.NewServiceError(err, serviceErr.Name, serviceErr.Timeout, serviceErr.Temporary, serviceErr.Fault)
		result.Message = message.Error()
		return result
	}
	return message
}

// openExportedSliceTree binds op to Highbay's private immutable export of a
// clean slice commit so concurrent Builder edits or commits cannot alter the
// sources tested by the helper.
func (op *checkOperation) openExportedSliceTree(treeDir, prefix string) error {
	var err error
	op.grantFD, err = unix.Openat(unix.AT_FDCWD, treeDir, openDirFlags, 0)
	if err != nil {
		return fmt.Errorf("open exported slice tree: %w", err)
	}
	rel := strings.Trim(filepath.ToSlash(prefix), "/")
	if rel == "" {
		rel = "."
	}
	op.workspaceRel = rel
	op.workspaceFD, err = openDirAt(op.grantFD, op.workspaceRel)
	if err != nil {
		return fmt.Errorf("open exported slice module: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(op.workspaceFD, &st); err != nil {
		return err
	}
	op.workspaceID = fileID{dev: uint64(st.Dev), ino: st.Ino}
	op.grantRoot, err = abspath.FDPath(op.grantFD)
	return err
}

// openBuilderLive holds the builder copy as grant and its module as workspace.
// Both are reached from the identity-verified project without following links;
// later copying and manifest publication use these descriptors, never a path
// that could have been replaced after readiness.
func (op *checkOperation) openBuilderLive(project *os.Root, ready builderReadyCopy) (retErr error) {
	_, grant, err := openBuildGenerationRoot(project, ready.copyRoot)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("open the builder's working copy: %w", err))
	}
	defer func() { retErr = errors.Join(retErr, grant.Close()) }()
	held, err := grant.Open(".")
	if err != nil {
		return err
	}
	op.grantFD, err = unix.Openat(int(held.Fd()), ".", openDirFlags, 0)
	if err := errors.Join(err, held.Close()); err != nil {
		return err
	}
	rel, err := filepath.Rel(ready.copyRoot, ready.folder)
	if err != nil || !filepath.IsLocal(rel) {
		return genhighbay.MakeUnprocessable(errors.New("the builder's module is outside its working copy"))
	}
	op.workspaceRel = filepath.ToSlash(rel)
	op.workspaceFD, err = openDirAt(op.grantFD, op.workspaceRel)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("open the builder's module: %w", err))
	}
	var st unix.Stat_t
	if err := unix.Fstat(op.workspaceFD, &st); err != nil {
		return err
	}
	op.workspaceID = fileID{dev: uint64(st.Dev), ino: st.Ino}
	op.grantRoot, err = abspath.FDPath(op.grantFD)
	return err
}

// startCheckHelper starts the helper for spec, handing it lock and copies
// of op's held directories, sends the spec, closes the helper's stdin when
// ctx ends, and waits for it to exit. The helper bounds every phase of its
// own cleanup, so the wait ends once it has finished. When the operation's
// active marker remains after the helper exits, the check's Go commands may
// still run: it returns errCheckCommandsMayRun and no result, whatever the
// helper sent. Project and dependency callers get a saved-output reference.
// Baseline and repair callers keep the diagnostic separately from their
// output controls.
func (c *ControlPlane) startCheckHelper(
	ctx context.Context, spec checkHelperSpec, lock *os.File, op *checkOperation,
) (_ checkHelperResult, retErr error) {
	defer func() {
		if retErr != nil && (spec.Tool == checkToolProject || spec.Tool == checkToolDependencies) {
			retErr = withCheckOutputReference(retErr, spec.OpID)
		}
	}()
	spec.ScratchDir = op.workPath(".")
	raw, err := json.Marshal(spec)
	if err != nil {
		return checkHelperResult{}, errors.Join(err, discardUnstartedCheck(lock))
	}
	grant, err := dupDirectory(op.grantFD, "grant")
	if err != nil {
		return checkHelperResult{}, errors.Join(err, discardUnstartedCheck(lock))
	}
	workspace, err := dupDirectory(op.workspaceFD, "workspace")
	if err != nil {
		return checkHelperResult{}, errors.Join(err, grant.Close(), discardUnstartedCheck(lock))
	}
	scratchFD, err := unix.Open(spec.ScratchDir, openDirFlags, 0)
	if err != nil {
		return checkHelperResult{}, errors.Join(err, grant.Close(), workspace.Close(), discardUnstartedCheck(lock))
	}
	scratch := os.NewFile(uintptr(scratchFD), spec.ScratchDir)
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return checkHelperResult{}, errors.Join(err, grant.Close(), workspace.Close(), scratch.Close(), discardUnstartedCheck(lock))
	}
	var stdout bytes.Buffer
	stderr := &boundedBuffer{n: maxCheckMessageBytes}
	cmd := c.checkHelper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinR, &stdout, stderr
	cmd.ExtraFiles = []*os.File{lock, grant, workspace, scratch}
	if err := cmd.Start(); err != nil {
		return checkHelperResult{}, errors.Join(fmt.Errorf("start the check helper: %w", err), discardUnstartedCheck(lock),
			grant.Close(), workspace.Close(), scratch.Close(), stdinR.Close(), stdinW.Close())
	}
	// The helper inherits the operation lock. Keep the original handle
	// through Wait so an early exit can safely recover its staged files.
	closeErr := errors.Join(grant.Close(), workspace.Close(), scratch.Close(), stdinR.Close())
	closeStdin := sync.OnceValue(stdinW.Close)
	_, writeErr := stdinW.Write(append(raw, '\n'))
	stop := context.AfterFunc(ctx, func() {
		if err := closeStdin(); err != nil {
			trace.SpanFromContext(ctx).RecordError(err)
		}
	})
	waitErr := cmd.Wait()
	stop()
	// A helper that exited before accepting the operation may have left
	// the server's staged source. Recover this operation alone when idle.
	// A folder still in use tells the caller the operation's Go commands
	// may be running: the helper kept their files or ended without saying.
	inUse, recovered, recoveryErr := recoverHeldCheck(lock)
	op.keepScratch = inUse
	closeErr = errors.Join(closeErr, releaseCheckLock(lock))
	result, err := decodeCheckHelperResult(stdout.Bytes(), spec.Tool)
	if inUse {
		// The kept marker outranks whatever the helper reported, including a
		// verdict, an interrupted result or no result at all. The caller gets
		// only that fact. The trace names what the helper sent and keeps its
		// errors, which can name the kept folder, but never a verdict or the
		// check's output; stderr is kept only when no result says more. The
		// check's output stays with its files.
		report, details := "result", errors.Join(waitErr, writeErr, closeErr, closeStdin(), recoveryErr)
		switch {
		case err != nil:
			report = "none"
			details = fmt.Errorf("%w: %s", errors.Join(err, details), stderr.buf.String())
		case result.Error != nil:
			report = "error"
			details = errors.Join(result.Error.err(), details)
		}
		trace.SpanFromContext(ctx).RecordError(errors.Join(fmt.Errorf("check %s kept its files", spec.OpID), details),
			trace.WithAttributes(attribute.String("highbay.check.helper_report", report)))
		return checkHelperResult{}, errCheckCommandsMayRun
	}
	if err != nil {
		return checkHelperResult{}, fmt.Errorf("the check helper of operation %s ended without a result: %w: %s",
			spec.OpID, errors.Join(err, waitErr, writeErr, closeErr, closeStdin(), recoveryErr), stderr.buf.String())
	}
	if err := errors.Join(waitErr, writeErr, closeErr, closeStdin(), recoveryErr); err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
	if result.Error != nil {
		return checkHelperResult{}, result.Error.err()
	}
	if recoveryErr != nil {
		return checkHelperResult{}, fmt.Errorf("recover check %s after the helper exited: %w", spec.OpID, recoveryErr)
	}
	// A helper whose result was ready but whose files remained left them to
	// the recovery above. Its result stands only if that recovery removed
	// them; otherwise the files the helper could not remove are still there.
	if result.CleanupError != "" {
		cleanupErr := fmt.Errorf("check %s could not remove its files: %s", spec.OpID, result.CleanupError)
		if !recovered {
			return checkHelperResult{}, cleanupErr
		}
		trace.SpanFromContext(ctx).RecordError(cleanupErr)
	}
	return result, nil
}

// validate checks the spec's structure before the helper acts on it.
func (s checkHelperSpec) validate() error {
	switch {
	case s.Tool != checkToolProject && s.Tool != checkToolDependencies && s.Tool != checkToolBaseline &&
		s.Tool != checkToolRepair && s.Tool != checkToolOriginalTests && s.Tool != checkToolModuleFloors:
		return fmt.Errorf("unknown check helper tool %q", s.Tool)
	case (s.Tool == checkToolModuleFloors) != commitIDPattern.MatchString(s.Commit):
		return errors.New("only the dependency check reads a commit, and it requires a full commit ID")
	case !opIDPattern.MatchString(s.OpID) || !filepath.IsAbs(s.Dir) || filepath.Base(s.Dir) != s.OpID:
		return fmt.Errorf("check helper operation %q does not name its directory %q", s.OpID, s.Dir)
	case !filepath.IsAbs(s.GrantRoot):
		return fmt.Errorf("check helper grant %q is not absolute", s.GrantRoot)
	case s.WorkspaceRel != "." && !filepath.IsLocal(s.WorkspaceRel):
		return fmt.Errorf("check helper workspace %q is not inside the grant", s.WorkspaceRel)
	case !filepath.IsAbs(s.ScratchDir):
		return errors.New("the check helper requires an absolute execution directory")
	case s.CheckTimeout <= 0 && s.Tool != checkToolModuleFloors:
		return fmt.Errorf("check helper timeout %s must be positive", s.CheckTimeout)
	case s.SliceServiceKey != "" && len(s.StudioImportInventory) == 0:
		return errors.New("Studio slice check helper requires the base import inventory")
	case s.SliceServiceKey == "" && len(s.StudioKnownImports) > 0:
		return errors.New("approved service imports apply only to a Studio slice check")
	case s.Tool == checkToolProject && s.SliceServiceKey != "" && len(s.StudioBaseGoMod) == 0:
		return errors.New("Studio slice check helper requires the base go.mod")
	case s.OriginalTestModule != "" && (s.Tool != checkToolRepair ||
		(s.OriginalTestModule != repairCandidateModule && s.OriginalTestModule != repairHybridModule)):
		return errors.New("check helper original test module is only valid for a paired repair check")
	}
	return nil
}

// err returns the caller-facing error e carries: a goa service error when
// it has a name, so transports map it as the helper's operation did.
func (e *checkHelperError) err() error {
	if e.Name == "" {
		return errors.New(e.Message)
	}
	return goa.NewServiceError(errors.New(e.Message), e.Name, e.Timeout, e.Temporary, e.Fault)
}

// downloadModuleManifest prepares dependency inputs without loading Go source,
// so a broken test can still reach the test runner and report a build failure.
func (op *checkOperation) downloadModuleManifest(
	ctx context.Context, mod string,
) (moduleOutcome, bool, error) {
	work, err := op.stageCheckModuleManifest(ctx, mod)
	if err != nil {
		return moduleOutcome{}, false, err
	}
	return op.runGoAt(ctx, mod, "download", work, "mod", "download")
}

// stageCheckModuleManifest writes the manifests a Go download can update
// without changing the sealed source the offline checks use.
func (op *checkOperation) stageCheckModuleManifest(ctx context.Context, mod string) (string, error) {
	work, err := os.MkdirTemp(op.workPath("."), "manifest-")
	if err != nil {
		return "", err
	}
	src := filepath.Join(op.workPath("src"), filepath.FromSlash(op.moduleGrantRel(mod)))
	if err := stageModuleManifest(ctx, src, work); err != nil {
		return "", err
	}
	return work, nil
}
