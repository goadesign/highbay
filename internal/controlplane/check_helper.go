// This file runs each check_project and update_dependencies operation in a
// check helper process, so the operation's containers are removed and its
// record and output finished even when highbay serve dies.
//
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
// The helper is the only writer of the operation's owner.json, output and
// scratch while it runs. Recovery skips a directory whose lock is held, so
// it acts only once the helper has exited.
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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// CheckHelper returns a new, unstarted command that runs this program's
	// check helper role, which calls RunCheckHelper with the program's own
	// standard streams. The control plane sets the command's standard
	// streams, extra descriptors and session before starting it, so the
	// returned command must not set them; it inherits the server's
	// environment unless it sets one. The composition root binds it: highbay
	// serve binds `highbay check-run`. New requires one with a Checker.
	CheckHelper func() *exec.Cmd

	// checkHelperSpec is what highbay serve sends a check helper on stdin: the
	// operation to run and the facts serve verified when it bound the
	// workspace. The helper checks its inherited descriptors against it.
	checkHelperSpec struct {
		// Tool is checkToolProject or checkToolDependencies.
		Tool string `json:"tool"`
		// OpID is the operation ID, the name of Dir.
		OpID string `json:"op_id"`
		// Dir is the absolute operation directory, descriptor 3.
		Dir string `json:"dir"`
		// GrantRoot is the kernel's path of the live grant, descriptor 4.
		GrantRoot string `json:"grant_root"`
		// WorkspaceRel is the workspace's slash path inside the grant.
		WorkspaceRel string `json:"workspace_rel"`
		// WorkspaceDev and WorkspaceIno identify the workspace, descriptor 5.
		WorkspaceDev uint64 `json:"workspace_dev"`
		WorkspaceIno uint64 `json:"workspace_ino"`
		// GoProxyEnv is the operator's module proxy settings.
		GoProxyEnv []string `json:"go_proxy_env"`
		// ProxyExclusions lists project and external storage directories
		// that the helper cannot infer from a detached snapshot.
		ProxyExclusions []string `json:"proxy_exclusions"`
		// ModuleCacheDir is the optional server-owned retained dependency cache.
		// It is transient helper input, never part of the operation record.
		ModuleCacheDir string `json:"module_cache_dir,omitempty"`
		// BuildCacheDir is the optional server-owned retained Linux GOCACHE.
		// It is transient helper input, never part of the operation record.
		BuildCacheDir string `json:"build_cache_dir,omitempty"`
		// CheckTimeout is the configured check timeout, named in messages.
		CheckTimeout time.Duration `json:"check_timeout"`
		// OriginalTestModule names the export containing original tests against
		// the fix. An empty name means no paired repair.
		OriginalTestModule string `json:"original_test_module,omitempty"`
		// ToolsImage is the exact image received from the candidate check for
		// the same repair. An empty identity means it used the pinned base.
		ToolsImage string `json:"tools_image,omitempty"`
		// ToolSetup holds package declarations read from the same committed
		// repository outside a nested exported module.
		ToolSetup map[string]checkToolSource `json:"tool_setup,omitempty"`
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
		// ToolsImage accompanies a successful candidate repair check so the
		// original-tests check uses the identical prepared image.
		ToolsImage string `json:"tools_image,omitempty"`
		// Update is update_dependencies' result.
		Update *genhighbay.UpdateDependenciesResult `json:"update,omitempty"`
		// StudioManifests holds a changed root manifest pair from private scratch.
		StudioManifests map[string]string `json:"studio_manifests,omitempty"`
		// Error is the operation's caller-facing error.
		Error *checkHelperError `json:"error,omitempty"`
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
		// EngineUnavailable carries that the error is the container engine's
		// absence, which the name unavailable alone does not say.
		EngineUnavailable bool `json:"engine_unavailable,omitempty"`
	}

	// engineUnavailableError is the unavailable refusal of a check whose
	// container engine could not be used. Callers get the same service
	// error and status as before; the operation's spans record it as a
	// failure, since nothing in the project or the call caused it.
	engineUnavailableError struct {
		*goa.ServiceError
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
	// checkToolProject and checkToolDependencies name the operations a
	// check helper runs.
	checkToolProject       = "check_project"
	checkToolDependencies  = "update_dependencies"
	checkToolBaseline      = "run_baseline_check"
	checkToolRepair        = "check_test_repair"
	checkToolOriginalTests = "check_original_repair_tests"
	// checkHelperDirFD, checkHelperGrantFD and checkHelperWorkspaceFD are
	// the descriptors a check helper inherits: the locked operation
	// directory, the live grant and the workspace.
	checkHelperDirFD       = 3
	checkHelperGrantFD     = 4
	checkHelperWorkspaceFD = 5
)

// errServeReleased is the cancellation cause a check helper records when
// its stdin ends: highbay serve canceled the operation or exited.
var errServeReleased = errors.New("highbay serve canceled the operation or exited")

// errCheckTimeLimit is the cancellation cause of a check operation that
// reached the server's configured check timeout, which tells that limit from
// a deadline the caller set.
var errCheckTimeLimit = errors.New("the check reached its configured time limit")

// RunCheckHelper runs as `highbay check-run`, the check helper process of one
// check_project or update_dependencies operation. runner resolves the
// engine; tp receives the helper's spans. The caller resolves operatorRoot
// independently of stdin to protect private state. It reads the spec from stdin,
// verifies the descriptors it inherited, and runs the operation; when stdin
// ends before the operation does, the operation is canceled: no container
// is started and no manifest file begun afterwards, every container is
// removed or kept recorded, and the output and record are finished. It
// writes one result to stdout and returns, which releases the operation
// directory's lock. It returns an error, and the process should exit
// non-zero, only when the spec or descriptors are unusable, before any
// docker command, or when the result could not be written.
func RunCheckHelper(
	runner *candidate.ContainerRunner, tp trace.TracerProvider, operatorRoot string,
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
	op, dir, err := openCheckHelperOperation(spec, runner)
	if err != nil {
		return err
	}
	// Closing the directory, last, releases the operation's lock.
	defer dir.Close()
	// The helper protects its own private state, grant, operation storage
	// and caches even when invoked directly without the server's exclusions.
	op.proxyExclusions = append(spec.ProxyExclusions, operatorRoot, op.grantRoot,
		filepath.Dir(filepath.Dir(op.dir)), op.moduleCacheDir, op.buildCacheDir)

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
	switch spec.Tool {
	case checkToolProject:
		result.Check, err = op.checkProject(ctx)
	case checkToolDependencies:
		result, err = op.updateDependencies(ctx)
	case checkToolBaseline:
		result.Baseline, err = op.checkBaseline(ctx)
	case checkToolRepair, checkToolOriginalTests:
		result, err = op.checkRepair(ctx, spec.Tool == checkToolOriginalTests, spec.OriginalTestModule, spec.ToolsImage)
	}
	// A stopped test provides partial evidence as well as a private error.
	// The helper traces the error while the result carries the observed failures.
	if err != nil && (result.Repair == nil || result.Repair.State != "interrupted") {
		result = checkHelperResult{Error: newCheckHelperError(err)}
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
// to spec: it marks them close-on-exec, so no docker command inherits the
// lock or the live directories, and checks that descriptor 3 is spec.Dir,
// 4 is spec.GrantRoot and 5 is the workspace spec identifies. It returns
// the operation and the directory whose closing releases its lock.
func openCheckHelperOperation(spec checkHelperSpec, runner *candidate.ContainerRunner) (*checkOperation, *os.File, error) {
	for _, fd := range []int{checkHelperDirFD, checkHelperGrantFD, checkHelperWorkspaceFD} {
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
		grantRoot:                 spec.GrantRoot,
		grantFD:                   checkHelperGrantFD,
		workspaceFD:               checkHelperWorkspaceFD,
		workspaceID:               fileID{dev: spec.WorkspaceDev, ino: spec.WorkspaceIno},
		workspaceRel:              spec.WorkspaceRel,
		checker:                   runner,
		checkTimeout:              spec.CheckTimeout,
		goProxyEnv:                spec.GoProxyEnv,
		moduleCacheDir:            spec.ModuleCacheDir,
		buildCacheDir:             spec.BuildCacheDir,
		toolSetup:                 spec.ToolSetup,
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
	if r.Baseline != nil {
		switch r.Baseline.State {
		case "passed", "setup_failed", "tests_failed":
			if tool == checkToolBaseline && r.Repair == nil && r.Check == nil && r.Update == nil &&
				r.StudioManifests == nil && r.Error == nil && r.Baseline.Message != "" {
				return r, nil
			}
		}
		return checkHelperResult{}, errors.New("the check helper did not return a valid baseline result")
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
	var engine *engineUnavailableError
	e.EngineUnavailable = errors.As(err, &engine)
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

// Unwrap gives transports the service error they encode.
func (e *engineUnavailableError) Unwrap() error { return e.ServiceError }

// runCheckHelper runs tool for the open build's builder copy. The workspace
// lifetime gate and builder turn cover readiness, binding, the helper's whole
// execution and cleanup, so assignment reads cannot move a copy still in use.
// The helper receives held grant/workspace descriptors and returns its named
// service error unchanged. Source copying and manifest publication stay in the
// builder's copy rather than the user's project.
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
		if sliceSnap != nil && sliceSnap.stageDir != "" {
			defer func() {
				if rmErr := os.RemoveAll(sliceSnap.stageDir); rmErr != nil {
					otel.Handle(rmErr)
				}
			}()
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
	_, project, err := openModuleRootWithIdentity(wsDir, c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return checkHelperResult{}, err
	}
	op := &checkOperation{id: opID, grantFD: -1, workspaceFD: -1}
	var openErr error
	if sliceSnap != nil && sliceSnap.clean && sliceSnap.treeDir != "" {
		openErr = errors.Join(op.openExportedSliceTree(sliceSnap.treeDir, sliceSnap.prefix), project.Close())
	} else {
		openErr = errors.Join(op.openBuilderLive(project, ready), project.Close())
	}
	if openErr != nil {
		return checkHelperResult{}, errors.Join(openErr, op.closeLive())
	}
	// The helper receives its own copies of the held directories.
	defer func() { retErr = errors.Join(retErr, op.closeLive()) }()
	op.dir = filepath.Join(c.checkWorkDir, op.id)
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("highbay.check.op_id", op.id))
	lock, err := lockNewOperationDir(op.dir)
	if err != nil {
		return checkHelperResult{}, err
	}
	spec := checkHelperSpec{
		Tool:                  tool,
		OpID:                  op.id,
		Dir:                   op.dir,
		GrantRoot:             op.grantRoot,
		WorkspaceRel:          op.workspaceRel,
		WorkspaceDev:          op.workspaceID.dev,
		WorkspaceIno:          op.workspaceID.ino,
		GoProxyEnv:            c.goProxyEnv,
		ModuleCacheDir:        c.checkModuleCacheDir,
		BuildCacheDir:         c.checkBuildCacheDir,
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
	result, err := c.startCheckHelper(ctx, spec, lock, op)
	if err == nil && result.Check != nil {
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
	if err == nil && result.StudioManifests != nil {
		if baseErr := c.finishStudioDependencyUpdate(ctx, ready, result.Update, result.StudioManifests); baseErr != nil {
			return checkHelperResult{}, baseErr
		}
	}
	return result, err
}

// openExportedSliceTree binds op to Highbay's private immutable export of a
// clean slice commit so concurrent Builder edits or commits cannot alter the
// sources tested inside the check container.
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
// own cleanup, so the wait ends once it has finished. A helper that ends
// without a valid result is an error naming the operation's output.
func (c *ControlPlane) startCheckHelper(
	ctx context.Context, spec checkHelperSpec, lock *os.File, op *checkOperation,
) (checkHelperResult, error) {
	spec.ProxyExclusions = checkProtectedDirs(c.protectedDirs, c.runsDir, c.initStageDir, c.buildCacheDir, c.verifier)
	raw, err := json.Marshal(spec)
	if err != nil {
		return checkHelperResult{}, errors.Join(err, os.Remove(spec.Dir), lock.Close())
	}
	grant, err := dupDirectory(op.grantFD, "grant")
	if err != nil {
		return checkHelperResult{}, errors.Join(err, os.Remove(spec.Dir), lock.Close())
	}
	workspace, err := dupDirectory(op.workspaceFD, "workspace")
	if err != nil {
		return checkHelperResult{}, errors.Join(err, grant.Close(), os.Remove(spec.Dir), lock.Close())
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return checkHelperResult{}, errors.Join(err, grant.Close(), workspace.Close(), os.Remove(spec.Dir), lock.Close())
	}
	var stdout bytes.Buffer
	stderr := &boundedBuffer{n: maxCheckMessageBytes}
	cmd := c.checkHelper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinR, &stdout, stderr
	cmd.ExtraFiles = []*os.File{lock, grant, workspace}
	if err := cmd.Start(); err != nil {
		return checkHelperResult{}, errors.Join(fmt.Errorf("start the check helper: %w", err), os.Remove(spec.Dir),
			lock.Close(), grant.Close(), workspace.Close(), stdinR.Close(), stdinW.Close())
	}
	// From here the helper alone holds the operation's lock.
	closeErr := errors.Join(lock.Close(), grant.Close(), workspace.Close(), stdinR.Close())
	closeStdin := sync.OnceValue(stdinW.Close)
	_, writeErr := stdinW.Write(append(raw, '\n'))
	stop := context.AfterFunc(ctx, func() {
		if err := closeStdin(); err != nil {
			trace.SpanFromContext(ctx).RecordError(err)
		}
	})
	waitErr := cmd.Wait()
	stop()
	result, err := decodeCheckHelperResult(stdout.Bytes(), spec.Tool)
	if err != nil {
		return checkHelperResult{}, fmt.Errorf("the check helper of operation %s ended without a result: %w: %s\nRead saved output with read_check_output(op_id: %q); output may be incomplete.",
			spec.OpID, errors.Join(err, waitErr, writeErr, closeErr, closeStdin()), stderr.buf.String(), spec.OpID)
	}
	if err := errors.Join(waitErr, writeErr, closeErr, closeStdin()); err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
	}
	if result.Error != nil {
		return checkHelperResult{}, result.Error.err()
	}
	return result, nil
}

// validate checks the spec's structure before the helper acts on it.
func (s checkHelperSpec) validate() error {
	switch {
	case s.Tool != checkToolProject && s.Tool != checkToolDependencies && s.Tool != checkToolBaseline &&
		s.Tool != checkToolRepair && s.Tool != checkToolOriginalTests:
		return fmt.Errorf("unknown check helper tool %q", s.Tool)
	case !opIDPattern.MatchString(s.OpID) || !filepath.IsAbs(s.Dir) || filepath.Base(s.Dir) != s.OpID:
		return fmt.Errorf("check helper operation %q does not name its directory %q", s.OpID, s.Dir)
	case !filepath.IsAbs(s.GrantRoot):
		return fmt.Errorf("check helper grant %q is not absolute", s.GrantRoot)
	case s.WorkspaceRel != "." && !filepath.IsLocal(s.WorkspaceRel):
		return fmt.Errorf("check helper workspace %q is not inside the grant", s.WorkspaceRel)
	case s.CheckTimeout <= 0:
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
	case s.ToolsImage != "" && s.Tool != checkToolOriginalTests:
		return errors.New("the candidate's prepared tools are only valid for its original-tests check")
	}
	if s.ModuleCacheDir != "" {
		if err := validateCheckModuleCacheDir(s.ModuleCacheDir, s.GrantRoot, filepath.Dir(s.Dir), s.BuildCacheDir); err != nil {
			return err
		}
	}
	if s.BuildCacheDir != "" {
		return validateCheckBuildCacheDir(s.BuildCacheDir, s.GrantRoot, filepath.Dir(s.Dir), s.ModuleCacheDir)
	}
	return nil
}

// err returns the caller-facing error e carries: a goa service error when
// it has a name, so transports map it as the helper's operation did.
func (e *checkHelperError) err() error {
	if e.Name == "" {
		return errors.New(e.Message)
	}
	service := goa.NewServiceError(errors.New(e.Message), e.Name, e.Timeout, e.Temporary, e.Fault)
	if e.EngineUnavailable {
		return &engineUnavailableError{service}
	}
	return service
}

// prepareContainerWork reserves the next container name and creates its
// writable work and temporary directories.
func (op *checkOperation) prepareContainerWork() (string, string, error) {
	work := op.path(fmt.Sprintf("work-%d", op.containers))
	name := op.nextContainerName()
	if err := os.MkdirAll(filepath.Join(work, "tmp"), 0o700); err != nil {
		return "", "", fmt.Errorf("create container work directory: %w", err)
	}
	return name, work, nil
}

// nextContainerName reserves an operation-scoped name for durable recovery.
func (op *checkOperation) nextContainerName() string {
	name := fmt.Sprintf("highbay-check-%s-%d", op.id, op.containers)
	op.containers++
	return name
}

// downloadModuleManifest populates the shared module cache by running
// `go mod download` (without `all`) against disposable root and replacement
// manifests inside the container's writable work directory. That
// leaves the exported source snapshot unmounted and untouched, avoids EROFS
// when Go loads pruned Go 1.17+ module graphs, and does not parse Go source or
// test files (so broken tests still reach `go test` as tests_failed or
// build_failed instead of setup_failed).
func (op *checkOperation) downloadModuleManifest(
	ctx context.Context, mod string,
) (moduleOutcome, bool, error) {
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled before download of %s: %w", op.checkTimeout, mod, err)
	}
	name, work, err := op.prepareContainerWork()
	if err != nil {
		return moduleOutcome{}, false, err
	}
	srcModDir := filepath.Join(op.path("src"), filepath.FromSlash(op.moduleGrantRel(mod)))
	if err := stageModuleManifest(ctx, srcModDir, filepath.Join(work, "mod")); err != nil {
		return moduleOutcome{}, false, err
	}
	mounts := []candidate.Mount{
		{Source: op.moduleCacheDir, Target: containerModCache, ReadOnly: false},
		{Source: work, Target: containerWork},
	}
	return op.runGoContainer(
		ctx, name, mod, "download", "bridge",
		filepath.Join(containerWork, "mod"), mounts, op.goProxyEnv, "mod", "download",
	)
}

// runGoContainer executes one containerized `go` invocation, recording
// container ownership before create, tracing its lifecycle, and settling the
// container on every exit path.
func (op *checkOperation) runGoContainer(
	ctx context.Context, name, mod, step, network, workDir string,
	mounts []candidate.Mount, extraEnv []string, args ...string,
) (moduleOutcome, bool, error) {
	ctx, span := checkTracer(ctx).Start(ctx, "highbay.check.container", trace.WithAttributes(
		attribute.String("highbay.check.container", name),
		attribute.String("highbay.check.module", mod),
		attribute.String("highbay.check.step", step),
	))
	// Only dependency commands use the network and the operator's proxies.
	// Check physical paths immediately before Docker uses them, even if
	// preparation or an earlier command in this operation took a long time.
	if network == "bridge" {
		env, proxies, err := dockerGoProxy(extraEnv, op.proxyExclusions...)
		if err != nil {
			err = fmt.Errorf("%w. Correct the directory or restart the project server with a different GOPROXY, then retry", err)
			fmt.Fprintln(op.out, err)
			endCheckSpan(span, err)
			return moduleOutcome{}, false, genhighbay.MakeUnavailable(err)
		}
		mounts = append(mounts, proxies...)
		extraEnv = env
	}
	op.owner.Containers = append(op.owner.Containers, ownedContainer{Name: name, State: stateCreationPending})
	if err := op.writeOwner(); err != nil {
		endCheckSpan(span, err)
		return moduleOutcome{}, false, err
	}
	goCache := containerWork + "/gocache"
	if slices.ContainsFunc(mounts, func(m candidate.Mount) bool { return m.Target == containerBuildCache }) {
		goCache = containerBuildCache
	}
	env := append([]string{
		"HOME=" + containerWork,
		"TMPDIR=" + containerWork + "/tmp",
		"GOCACHE=" + goCache,
		"GOPATH=" + containerWork + "/gopath",
		"GOMODCACHE=" + containerModCache,
		"GOTOOLCHAIN=auto",
		"GOWORK=off",
		"GOTELEMETRY=off",
		"PATH=/usr/local/go/bin:/usr/bin:/bin",
	}, extraEnv...)
	spec := candidate.ContainerSpec{
		Name:      name,
		Operation: op.id,
		Network:   network,
		User:      fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		WorkDir:   workDir,
		Mounts:    mounts,
		Env:       env,
		Args:      args,
	}
	if step == "test" {
		spec.ToolsImage = op.toolsImage
	}
	fmt.Fprintf(op.out, "==> %s %s: go %s\n", step, mod, strings.Join(args, " "))
	start := op.out.size()
	code, err := op.runContainer(ctx, spec)
	end := op.out.size()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("check exceeded check timeout (%s) or was canceled during %s of %s: %w", op.checkTimeout, step, mod, err)
	}
	if kept := op.settle(ctx, name); kept != nil {
		// The container may still exist or still appear; owner.json keeps
		// its entry for Close and the next startup, and finish keeps the
		// scratch while an entry may have run.
		err = errors.Join(err, kept)
		endCheckSpan(span, err)
		return moduleOutcome{}, false, err
	}
	if err != nil {
		endCheckSpan(span, err)
		return moduleOutcome{}, false, err
	}
	fmt.Fprintf(op.out, "<== %s %s: exit %d\n", step, mod, code)
	span.AddEvent("go_command_exited", trace.WithAttributes(
		attribute.String("highbay.check.module", mod),
		attribute.String("highbay.check.step", step),
		attribute.Int("highbay.check.exit_code", code),
	))
	span.End()
	if code != 0 {
		return moduleOutcome{dir: mod, step: step, exitCode: code, start: start, end: end}, false, nil
	}
	return moduleOutcome{}, true, nil
}
