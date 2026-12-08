// This file implements check_project: copy the builder's working-copy grant
// into a per-operation directory and run go test ./... for every builder-owned
// workspace module in Linux containers (leaving out the starter test module
// eval when the project's tests belong to the test writer), after downloading
// dependencies against a read-only copy. highbay serve binds the workspace and
// creates and locks the operation's directory; the check helper process
// (check_helper.go) then owns that directory, its containers and its output
// until it exits.
package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// checkOperation is one check_project or update_dependencies operation:
	// its private directory, the live source it reads and writes, its engine
	// and the containers it starts. highbay serve fills the live-source fields
	// when it binds the workspace; the check helper owns the rest. Only one
	// goroutine uses it.
	checkOperation struct {
		// id is the random operation ID, also the directory name.
		id string
		// dir is <cards dir>/check-work/<id>.
		dir string
		// moduleCacheDir is retained project input when supplied by the server;
		// otherwise start creates it inside dir for operation-local cleanup.
		moduleCacheDir string
		// grantRoot is the live grant's path when the operation started. It
		// names the source mount point inside containers and nothing else.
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
		// copy is the result of copying the grant into dir/src.
		copy grantCopy
		// checker resolves the operation's engine.
		checker *candidate.ContainerRunner
		// checkTimeout is the configured check timeout, named in messages
		// about operations that ran out of time.
		checkTimeout time.Duration
		// goProxyEnv is the operator's module proxy settings for download
		// containers.
		goProxyEnv []string
		// storedEvaluator is true when the project verifies with stored
		// verification settings, so check_project and update_dependencies
		// include eval/.
		storedEvaluator bool
		// sliceServiceKey scopes root-module check_project targets to the owned
		// service slice and shared non-service packages on a Studio slice build.
		sliceServiceKey string
		// studioImportInventory holds immutable gen/highbay_imports.json bytes
		// from the active Studio base generation for read-only importguard checks.
		studioImportInventory []byte
		// studioBaseGoMod holds immutable go.mod bytes from the active Studio
		// base generation for verifying working-tree go.mod before package load.
		studioBaseGoMod []byte
		// engine is the operation's resolved local Docker engine.
		engine *candidate.Engine
		// out captures every container's output.
		out *capWriter
		// inspectOutput observes the active test command before the raw log cap.
		inspectOutput io.Writer
		// owner is the recovery record kept in dir/owner.json.
		owner checkOwner
		// containers counts containers created so far, for unique names.
		containers int
	}

	// moduleOutcome is one module's result within an operation.
	moduleOutcome struct {
		// dir is the workspace-relative module directory.
		dir string
		// step names what failed: "download", "importguard", "test", "tidy", or "resolve".
		step string
		// exitCode is the failing container's exit code.
		exitCode int
		// start and end delimit the failing container's output in output.log.
		start, end int64
	}
)

const (
	// maxCheckMessageBytes bounds one MCP result's message.
	maxCheckMessageBytes = 16 << 10
	// checkWorkFolder holds per-operation scratch and recovery records.
	checkWorkFolder = "check-work"
	// ownerFile is the operation's recovery record.
	ownerFile = "owner.json"
	// outputFile is the operation's captured output.
	outputFile = "output.log"
	// outputMetaFile records captured and dropped byte counts.
	outputMetaFile = "output.json"
	// containerModCache is the module cache path inside containers.
	containerModCache = "/gomodcache"
	// containerWork is the scratch directory inside containers.
	containerWork = "/work"
)

// CheckOperationsInUse reports a held check helper lock or a container whose
// removal is unconfirmed. The caller keeps project admission closed while
// acting on an idle result. An unreadable owner record prevents removal.
func CheckOperationsInUse(cardsDir string) (bool, error) {
	work := filepath.Join(cardsDir, checkWorkFolder)
	entries, err := os.ReadDir(work)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		id := entry.Name()
		if !opIDPattern.MatchString(id) {
			continue
		}
		dir := filepath.Join(work, id)
		fd, busy, err := tryCheckOperationLock(dir)
		if err != nil || busy {
			return busy, err
		}
		owner, _, readErr := readCheckOperationOwner(dir, id)
		if err := errors.Join(readErr, unix.Flock(fd, unix.LOCK_UN), unix.Close(fd)); err != nil {
			return false, err
		}
		if len(owner.Containers) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// CheckProject copies the open build's builder working files into a protected
// per-operation copy and runs go test ./... for every Go module in it in
// Linux containers (except the starter test module eval when the project has no
// stored verification settings, because those tests belong to the test writer),
// never changing the workspace. The work runs in a check helper process that
// finishes and cleans up the operation even if this server dies. It requires an
// authenticated principal and a read assignment for the open build. The builder
// turn remains reserved until the helper finishes its operation and cleanup.
func (c *ControlPlane) CheckProject(ctx context.Context) (res *genhighbay.CheckProjectResult, retErr error) {
	if _, ok := PrincipalFromContext(ctx); !ok {
		return nil, errors.New("authenticated principal is required")
	}
	request := trace.SpanFromContext(ctx)
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_project")
	if err := c.admitCheckOperation(); err != nil {
		endCheckRequestSpan(span, err)
		return nil, err
	}
	ctx, cancel := c.checkDeadline(ctx)
	defer cancel()
	defer func() {
		summarizeCheckFailure(request, span, "check_project", ctx, retErr, c.checkTimeout)
		endCheckRequestSpan(span, retErr)
		c.checkOps.Done()
	}()
	result, err := c.runCheckHelper(ctx, checkToolProject)
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Bool("highbay.check.passed", result.Check.Passed))
	return result.Check, nil
}

// recordBuilderCheck saves a completed check's verdict and time on the open
// build started at build, the build whose builder copy the check ran in, for
// the user's view of the build. Its caller still holds that copy's turn, so
// verdicts of one copy are saved in the order their checks completed. It
// saves nothing when another build has replaced that one. A failed save does
// not fail the builder's check: its own span records the failure, and the
// build keeps the facts of the check before.
func (c *ControlPlane) recordBuilderCheck(ctx context.Context, build time.Time, passed bool) {
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.record_builder_check")
	defer span.End()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err == nil && found && saved.StartedAt.Equal(build) {
		at := time.Now().UTC()
		saved.Builder.LastCheckPassed, saved.Builder.LastCheckAt = &passed, &at
		err = c.cards.saveOpenBuild(saved)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save the check's verdict on the open build")
	}
}

// admitCheckOperation registers a new operation with checkOps, or refuses it
// once Close has started. The check and the registration happen under a
// read lock of workspaceMu, which Close takes exclusively after canceling
// serverCtx: an operation admitted before that point is registered before
// Close waits on checkOps, and every later one sees serverCtx ended. Admitted
// operations reserve the builder copy separately and refuse a busy copy.
func (c *ControlPlane) admitCheckOperation() error {
	if c.checker == nil || c.checkWorkDir == "" {
		return genhighbay.MakeNotImplemented(errors.New("check_project is not configured on this server"))
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return genhighbay.MakeUnavailable(errors.New("the server is shutting down; call again on a running server"))
	}
	c.checkOps.Add(1)
	return nil
}

// checkDeadline bounds a whole check or dependency operation (copy, image
// pull, every container) by the configured check timeout, and cancels it
// when the server closes. The request context can only shorten it.
func (c *ControlPlane) checkDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeoutCause(ctx, c.checkTimeout, errCheckTimeLimit)
	stop := context.AfterFunc(c.serverCtx, cancel)
	return ctx, func() { stop(); cancel() }
}

// recoverCheckOperations runs when no operation of this server is active
// (in New and in Close after every operation returned); the card store's
// exclusive lock guarantees no other server shares checkWorkDir. It skips
// every operation directory whose lock is held, because a check helper,
// possibly started by an earlier server, still owns it. For each other
// directory it settles every recorded container with that operation's
// recorded endpoint through confirmRemoved: an entry whose create was
// answered is dropped once a listing no longer shows it after its removal;
// any other entry only once a listing has shown it, it was removed, and a
// later listing no longer does. An operation with no owner.json never
// created a container (the record is saved before each create), so its
// scratch is removed directly; so is the scratch of an operation whose
// entries left were all never started (stateCreationPending), while those
// entries stay recorded. The captured output always stays; a directory with
// an entry that may have run stays whole. Every kept entry is an event on
// the recovery span; failures to remove or list are also returned, while an
// entry kept only because no listing has shown it is not a failure.
func (c *ControlPlane) recoverCheckOperations() (retErr error) {
	if c.checker == nil || c.checkWorkDir == "" {
		return nil
	}
	_, span := c.tracer("highbay/controlplane").Start(context.Background(), "highbay.controlplane.recover_check_operations")
	defer func() { endCheckSpan(span, retErr) }()
	entries, err := os.ReadDir(c.checkWorkDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || !opIDPattern.MatchString(e.Name()) {
			continue
		}
		errs = append(errs, c.recoverCheckOperation(span, e.Name()))
	}
	return errors.Join(errs...)
}

// recoverCheckOperation recovers the operation directory id under the
// directory's own lock, or skips it while a check helper holds that lock.
func (c *ControlPlane) recoverCheckOperation(span trace.Span, id string) (err error) {
	dir := filepath.Join(c.checkWorkDir, id)
	fd, busy, err := tryCheckOperationLock(dir)
	if err != nil {
		return err
	}
	if busy {
		span.AddEvent("operation_in_progress_skipped", trace.WithAttributes(attribute.String("highbay.check.op_id", id)))
		return nil
	}
	defer func() { err = errors.Join(err, unix.Flock(fd, unix.LOCK_UN), unix.Close(fd)) }()
	owner, exists, err := readCheckOperationOwner(dir, id)
	if err != nil {
		return err
	}
	if !exists {
		span.AddEvent("ownerless_scratch_removed", trace.WithAttributes(attribute.String("highbay.check.op_id", id)))
		return removeOperationScratch(dir)
	}
	engine := c.checker.Reopen(owner.Docker, owner.Host, filepath.Join(dir, "docker-config"))
	span.AddEvent("retained_containers_retried", trace.WithAttributes(
		attribute.String("highbay.check.op_id", id),
		attribute.Int("highbay.check.containers", len(owner.Containers)),
	))
	var errs []error
	kept := []ownedContainer{}
	for _, c := range owner.Containers {
		err := confirmRemoved(engine, id, c)
		if err == nil {
			continue
		}
		kept = append(kept, c)
		span.AddEvent("record_kept", trace.WithAttributes(
			attribute.String("highbay.check.container", c.Name),
			attribute.String("highbay.check.state", string(c.State)),
			attribute.String("highbay.check.reason", err.Error()),
		))
		// An entry no listing has shown is the expected state of a create
		// that was never confirmed, not a failed recovery.
		if !errors.Is(err, errCreateUnconfirmed) {
			errs = append(errs, err)
		}
	}
	owner.Containers = kept
	if owner.scratchUnused() {
		errs = append(errs, removeOperationScratch(dir))
	}
	errs = append(errs, writeOwnerRecord(dir, owner))
	return errors.Join(errs...)
}

// tryCheckOperationLock holds a directory only when the helper does not own it.
func tryCheckOperationLock(dir string) (int, bool, error) {
	fd, err := unix.Open(dir, openDirFlags, 0)
	if err != nil {
		return -1, false, fmt.Errorf("open operation directory %s: %w", dir, err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		closeErr := unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, true, closeErr
		}
		return -1, false, errors.Join(fmt.Errorf("lock operation directory %s: %w", dir, err), closeErr)
	}
	return fd, false, nil
}

// readCheckOperationOwner returns the verified ownership record when one was published.
func readCheckOperationOwner(dir, id string) (checkOwner, bool, error) {
	path := filepath.Join(dir, ownerFile)
	raw, err := readCardRegularFileNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return checkOwner{}, false, nil
	}
	if err != nil {
		return checkOwner{}, false, err
	}
	owner, err := decodeCheckOwner(raw, id)
	if err != nil {
		return checkOwner{}, false, fmt.Errorf("decode %s; kept the operation directory: %w", path, err)
	}
	return owner, true, nil
}

// checkProject runs check_project's operation inside the check helper: it
// prepares the operation, enforces Studio slice root preflight (base go.mod,
// no nested modules, no go.work, validated in-root non-Go symlinks) and read-only
// importguard checks on Studio builds, leaves out the starter test module eval when the project's
// tests belong to the test writer, runs go list -deps -test then go test for
// every remaining module with GOWORK=off, and finishes the
// operation directory. Errors are the caller-facing errors, already joined
// with the output ID by finish.
func (op *checkOperation) checkProject(ctx context.Context) (*genhighbay.CheckProjectResult, error) {
	if err := op.start(ctx); err != nil {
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
			modRoot := filepath.Join(op.path("src"), filepath.FromSlash(op.moduleGrantRel(mod)))
			targets := []string{"./..."}
			downloadEnv := op.goProxyEnv
			testEnv := []string{"GOPROXY=off"}
			if op.sliceServiceKey != "" && mod == "." {
				targets = sliceTestTargets(modRoot, op.sliceServiceKey)
			}
			// Preparation needs no package listing: it can bury Go's earlier
			// diagnostics outside the bounded failure message.
			listArgs := append([]string{"list", "-deps", "-test", `-f={{""}}`}, targets...)
			if f, ok, err := op.runGo(ctx, mod, "download", "bridge", true, downloadEnv, listArgs...); err != nil {
				return nil, op.finish(err)
			} else if !ok {
				failures = append(failures, f)
				continue
			}
			// Run read-only Studio import boundary and external mock checks on the
			// untouched copied snapshot after download and before go test runs.
			if op.sliceServiceKey != "" && mod == "." {
				if f, ok, err := op.checkStudioSliceInputs(ctx, modRoot, targets); err != nil {
					return nil, op.finish(err)
				} else if !ok {
					failures = append(failures, f)
					continue
				}
			}
			testArgs := append([]string{"test"}, targets...)
			if f, ok, err := op.runGo(ctx, mod, "test", "none", false, testEnv, testArgs...); err != nil {
				return nil, op.finish(err)
			} else if !ok {
				failures = append(failures, f)
			}
		}
	}
	if err := op.finish(nil); err != nil {
		return nil, err
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("highbay.check.passed", len(failures) == 0))
	return &genhighbay.CheckProjectResult{
		OpID:    op.id,
		Passed:  len(failures) == 0,
		Message: op.message(failures, leftOutTestModule),
	}, nil
}

// start prepares the operation directory highbay serve created and locked:
// the copy, module cache and Docker configuration directories, the output
// capture, the copy of the live grant, and the engine with its image. Errors
// are the caller-facing errors; once the output exists they come from
// finish.
func (op *checkOperation) start(ctx context.Context) error {
	dirs := []string{op.path("src"), op.path("docker-config")}
	if op.moduleCacheDir == "" {
		op.moduleCacheDir = op.path("modcache")
		dirs = append(dirs, op.moduleCacheDir)
	}
	for _, d := range dirs {
		if err := os.Mkdir(d, 0o700); err != nil {
			return errors.Join(fmt.Errorf("create check directory %s: %w", d, err), op.closeLive())
		}
	}
	var err error
	if op.out, err = newCapWriter(op.path(outputFile)); err != nil {
		return errors.Join(err, op.closeLive())
	}
	op.copy, err = copyGrant(ctx, op.grantFD, op.workspaceRel, op.workspaceID, op.path("src"))
	if err != nil {
		var changed *errSourceChanged
		switch {
		case ctx.Err() != nil:
			return op.finish(fmt.Errorf("check exceeded check timeout (%s) or was canceled while copying the workspace: %w", op.checkTimeout, err))
		case errors.As(err, &changed):
			return op.finish(err)
		}
		return op.finish(fmt.Errorf("copy the workspace: %w", err))
	}
	for _, p := range op.copy.skipped {
		fmt.Fprintf(op.out, "note: %s is not a regular file, directory or symlink and was not copied\n", p)
	}
	fmt.Fprintf(op.out, "==> modules: %s\n", strings.Join(op.copy.modules, ", "))
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("highbay.check.modules", len(op.copy.modules)))
	if len(op.copy.modules) == 0 {
		return op.finish(genhighbay.MakeUnprocessable(errors.New("the workspace contains no Go module (no go.mod)")))
	}
	engine, err := op.checker.Open(ctx, op.path("docker-config"))
	if err == nil {
		op.engine = engine
		op.owner = checkOwner{Version: ownerVersion, Docker: engine.Docker(), Host: engine.Host(), Containers: []ownedContainer{}}
		err = engine.EnsureImage(ctx)
	}
	if err != nil {
		if errors.Is(err, candidate.ErrEngineUnavailable) {
			return op.finish(&engineUnavailableError{genhighbay.MakeUnavailable(err)})
		}
		return op.finish(err)
	}
	return nil
}

// runGo runs one go command for the workspace module mod in a new container
// and reports whether it exited 0. A non-zero exit is an outcome, not an
// error; err reports engine failures, the deadline and unconfirmed cleanup.
// It sends nothing once ctx has ended. Otherwise it records the container
// as stateCreationPending before create is sent, and settle removes it on
// every path afterwards.
func (op *checkOperation) runGo(ctx context.Context, mod, step, network string, srcReadOnly bool, extraEnv []string, args ...string) (moduleOutcome, bool, error) {
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check exceeded check timeout (%s) or was canceled before %s of %s: %w", op.checkTimeout, step, mod, err)
	}
	name := fmt.Sprintf("highbay-check-%s-%d", op.id, op.containers)
	work := op.path(fmt.Sprintf("work-%d", op.containers))
	op.containers++
	if err := os.MkdirAll(filepath.Join(work, "tmp"), 0o700); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("create container work directory: %w", err)
	}
	ctx, span := checkTracer(ctx).Start(ctx, "highbay.check.container", trace.WithAttributes(
		attribute.String("highbay.check.container", name),
		attribute.String("highbay.check.module", mod),
		attribute.String("highbay.check.step", step),
	))
	op.owner.Containers = append(op.owner.Containers, ownedContainer{Name: name, State: stateCreationPending})
	if err := op.writeOwner(); err != nil {
		endCheckSpan(span, err)
		return moduleOutcome{}, false, err
	}
	env := append([]string{
		"HOME=" + containerWork,
		"TMPDIR=" + containerWork + "/tmp",
		"GOCACHE=" + containerWork + "/gocache",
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
		WorkDir:   filepath.Join(op.grantRoot, filepath.FromSlash(op.moduleGrantRel(mod))),
		Mounts: []candidate.Mount{
			{Source: op.path("src"), Target: op.grantRoot, ReadOnly: srcReadOnly},
			{Source: op.moduleCacheDir, Target: containerModCache, ReadOnly: step == "test" || step == "inventory"},
			{Source: work, Target: containerWork},
		},
		Env:  env,
		Args: args,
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

// runContainer creates container spec.Name, records the engine's answer,
// and only then starts it, returning its exit code. The entry is
// stateCreationPending on entry; it becomes stateCreationAnswered, and
// owner.json is rewritten, once the engine confirms the create, so start is
// never sent for a container whose record could still say it never ran. An
// error leaves the entry as last recorded.
func (op *checkOperation) runContainer(ctx context.Context, spec candidate.ContainerSpec) (int, error) {
	createCtx, span := checkTracer(ctx).Start(ctx, "highbay.check.container.create")
	err := op.engine.Create(createCtx, spec)
	endCheckSpan(span, err)
	if err != nil {
		return -1, err
	}
	op.owner.Containers[op.entry(spec.Name)].State = stateCreationAnswered
	if err := op.writeOwner(); err != nil {
		return -1, err
	}
	runCtx, span := checkTracer(ctx).Start(ctx, "highbay.check.container.run")
	var output io.Writer = op.out
	if op.inspectOutput != nil {
		output = io.MultiWriter(output, op.inspectOutput)
	}
	code, err := op.engine.Start(runCtx, spec.Name, output)
	span.SetAttributes(attribute.Int("highbay.check.exit_code", code))
	endCheckSpan(span, err)
	return code, err
}

// settle removes container name after its run and updates the operation's
// record through confirmRemoved: an entry it confirms gone is dropped and
// owner.json rewritten; any other entry is kept in its state and its
// *candidate.CleanupError returned.
func (op *checkOperation) settle(ctx context.Context, name string) error {
	c := op.owner.Containers[op.entry(name)]
	_, span := checkTracer(ctx).Start(ctx, "highbay.check.container.remove", trace.WithAttributes(
		attribute.String("highbay.check.container", name),
		attribute.String("highbay.check.state", string(c.State)),
	))
	if err := confirmRemoved(op.engine, op.id, c); err != nil {
		span.AddEvent("record_kept", trace.WithAttributes(attribute.String("highbay.check.reason", err.Error())))
		endCheckSpan(span, err)
		return err
	}
	op.owner.Containers = slices.Delete(op.owner.Containers, op.entry(name), op.entry(name)+1)
	err := op.writeOwner()
	span.AddEvent("container_removed")
	endCheckSpan(span, err)
	return err
}

// finish releases the grant, closes the output, then removes the
// operation's copy, module cache and work directories unless a recorded
// container may still use them: one whose create was answered or whose
// record cannot say, and whose removal is not confirmed. Entries whose
// create was never confirmed never ran, so their scratch goes while their
// names stay recorded with the output for read_check_output. It returns
// cause joined with any capture or cleanup failure and with any kept entry,
// with the operation ID needed to read saved output. Named service errors
// retain their name and flags.
func (op *checkOperation) finish(cause error) error {
	closeErr := errors.Join(op.out.close(), op.closeLive())
	var cleanupErr error
	if op.owner.scratchUnused() {
		cleanupErr = removeOperationScratch(op.dir)
	}
	for _, c := range op.owner.Containers {
		if c.State != stateCreationPending {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("kept %s because container %s may still exist; remove it with docker rm -f %s", op.dir, c.Name, c.Name))
			break
		}
	}
	if len(op.owner.Containers) > 0 && op.owner.scratchUnused() {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("kept the record of container %s in %s: its creation was never confirmed, so it may still appear; the project server looks for it at every start and shutdown", op.owner.Containers[0].Name, op.dir))
	}
	err := errors.Join(cause, closeErr, cleanupErr)
	if err == nil {
		return nil
	}
	withOutput := fmt.Errorf("%w\nRead saved output with read_check_output(op_id: %q); output may be incomplete.", err, op.id)
	var serviceErr *goa.ServiceError
	if errors.As(err, &serviceErr) {
		// HTTP encoders select the named service error through errors.As, so
		// its message must include the output ID and every joined failure.
		result := goa.NewServiceError(err, serviceErr.Name, serviceErr.Timeout, serviceErr.Temporary, serviceErr.Fault)
		result.Message = withOutput.Error()
		return result
	}
	return withOutput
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

// path returns a path inside the operation directory.
func (op *checkOperation) path(name string) string {
	return filepath.Join(op.dir, name)
}

// writeOwner saves the operation's recovery record: before each create,
// once the engine confirms it, and after a confirmed removal.
func (op *checkOperation) writeOwner() error {
	return writeOwnerRecord(op.dir, op.owner)
}

// entry returns the index of the recorded container name, which runGo
// recorded before any later step refers to it.
func (op *checkOperation) entry(name string) int {
	i := slices.IndexFunc(op.owner.Containers, func(c ownedContainer) bool { return c.Name == name })
	if i < 0 {
		panic(fmt.Sprintf("container %s of operation %s is not recorded", name, op.id))
	}
	return i
}

// removeOperationScratch removes everything in an operation directory except
// its captured output, restoring write permission first because Go makes
// module cache directories read-only.
func removeOperationScratch(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if slices.Contains([]string{outputFile, outputMetaFile, ownerFile, testRepairDiffFile}, e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		_ = filepath.WalkDir(p, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
		errs = append(errs, os.RemoveAll(p))
	}
	return errors.Join(errs...)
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
// The time limit and a cancellation are read from the operation's own
// context: the helper runs in another process and its error reaches this one
// as text. Only the limit checkDeadline set names the configured duration; a
// deadline the caller brought is reported as the caller's. The container engine's absence is carried from the helper as a
// fact of its own. Any other failure that is not a refusal, whose tool error
// is the caller's instruction, such as a busy working copy, is the helper's.
// It returns "" for no failure and for such a refusal.
func checkFailureSummary(operation context.Context, err error, timeout time.Duration) string {
	if err == nil {
		return ""
	}
	var engine *engineUnavailableError
	switch {
	case errors.Is(context.Cause(operation), errCheckTimeLimit):
		return fmt.Sprintf("Stopped at its time limit of %s. Call it again; a first run downloads modules and images.", timeout)
	case errors.Is(operation.Err(), context.DeadlineExceeded):
		// A deadline the caller set, shorter than the check's own limit.
		return "Stopped at the caller's deadline before it finished. Call it again with more time."
	case operation.Err() != nil:
		return "Canceled before it finished: the caller went away or the server was stopping."
	case errors.As(err, &engine):
		return "The local container engine could not be used. The tool error says what to do; then call again."
	case expectedRequestRefusal(err):
		return ""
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
	// mu serializes writes from docker's stdout and stderr streams.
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
	// metaPath is where close records the counts.
	metaPath string
}

// maxCheckLogBytes bounds one operation's retained output on operator disk.
const maxCheckLogBytes = 64 << 20

// newCapWriter creates the output file at path.
func newCapWriter(path string) (*capWriter, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create check output: %w", err)
	}
	return &capWriter{f: f, limit: maxCheckLogBytes, metaPath: filepath.Join(filepath.Dir(path), outputMetaFile)}, nil
}

// Write implements io.Writer, never failing the stream, so the container's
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
	r, err := os.Open(w.f.Name())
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
	return errors.Join(captureErr, w.f.Close(), os.WriteFile(w.metaPath, raw, 0o600))
}

// outputMeta is the saved byte accounting of one operation's output.
type outputMeta struct {
	// Captured is the number of bytes in output.log.
	Captured int64 `json:"captured"`
	// Dropped is the number of bytes past the capture limit.
	Dropped int64 `json:"dropped"`
}

var _ io.Writer = (*capWriter)(nil)
