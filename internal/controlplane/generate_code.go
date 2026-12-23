// This file refreshes external-client mocks in the builder's assigned slice.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"goa.design/goa-ai/runtime/mcp"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
)

// GenerateCode refreshes the caller's assigned service's external-client
// mocks using the build base's import inventory and module manifests. It
// holds the workspace lock, the builder's turn and the opened module through
// publication so another assignment cannot move the working copy mid-call.
func (c *ControlPlane) GenerateCode(
	ctx context.Context, _ *genhighbay.GenerateCodePayload,
) (res *genhighbay.GenerateCodeResult, _ error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.generate_code")
	defer span.End()

	c.workspaceMu.Lock()
	defer c.workspaceMu.Unlock()
	genCtx, cancel := context.WithCancel(ctx)
	stopOnServerClose := context.AfterFunc(c.serverCtx, cancel)
	defer func() {
		stopOnServerClose()
		cancel()
	}()
	// A server that already closed must be refused synchronously, even when
	// AfterFunc has not yet delivered its cancellation callback.
	if err := errors.Join(genCtx.Err(), c.serverCtx.Err()); err != nil {
		return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
	}
	slot, releaseTurn, turnErr := c.acquireBuilderCallerTurn(
		principal,
		"The builder's working copy is in use; call generate_code again when the current operation finishes.",
	)
	if turnErr != nil {
		return nil, recordBuildError(span, turnErr, "acquire builder slot turn")
	}
	defer releaseTurn()
	c.clearUnconsumedCheck(slot)
	_, project, err := openModuleRootWithIdentity(
		c.activeWorkspaceDir, c.boundWorkspaceDev, c.boundWorkspaceIno,
	)
	if err != nil {
		span.AddEvent("generation_refused", trace.WithAttributes(attribute.String("reason", "workspace_changed")))
		return nil, err
	}
	roots := []*os.Root{project}
	defer func() {
		var closeErr error
		for i := len(roots) - 1; i >= 0; i-- {
			closeErr = errors.Join(closeErr, roots[i].Close())
		}
		if closeErr != nil {
			recordCloseFailure(span, res, closeErr,
				"generated files were updated; closing a module directory failed; inspect the server trace for details")
		}
	}()
	ready, err := c.builderCopyReadyForSlot(genCtx, c.activeWorkspaceDir, "generate_code", slot)
	if err != nil {
		return nil, recordBuildError(span, err, "read builder working copy")
	}
	if !ready.build.inForce {
		return nil, genhighbay.MakeConflict(errors.New("The open build is for an earlier agreed revision; ask the user to build the current agreed revision on the views page."))
	}
	if ready.sliceServiceKey == "" {
		return nil, genhighbay.MakeConflict(errors.New(
			"generate_code requires an active service slice assignment. Call get_builder_assignment first.",
		))
	}
	moduleDir, workspace, err := openBuildGenerationRoot(project, ready.folder)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("open the builder's module: %w", err))
	}
	roots = append(roots, workspace)
	return c.generateStudioSliceExternalMocks(
		genCtx, span, workspace, moduleDir, ready.sliceServiceKey, ready.build.file.CurrentBaseCommit(),
	)
}

// openBuildGenerationRoot walks from the held project without following any
// directory link, then binds the module root to that exact opened directory.
// The returned root is retained through generation; a nested copy path cannot
// redirect writes into the user's project or another directory.
func openBuildGenerationRoot(
	project *os.Root, folder string,
) (dir string, root *os.Root, retErr error) {
	rel, err := filepath.Rel(project.Name(), folder)
	if err != nil || !fs.ValidPath(filepath.ToSlash(rel)) {
		return "", nil, fmt.Errorf("the builder's module is outside the bound project: %s", folder)
	}
	parent, err := project.Open(".")
	if err != nil {
		return "", nil, err
	}
	fd, openErr := openDirAt(int(parent.Fd()), filepath.ToSlash(rel))
	if err := errors.Join(openErr, parent.Close()); err != nil {
		return "", nil, errors.Join(err, closeFD(fd))
	}
	checked := os.NewFile(uintptr(fd), folder)
	defer func() {
		retErr = errors.Join(retErr, checked.Close())
		if retErr != nil && root != nil {
			retErr = errors.Join(retErr, root.Close())
			root = nil
		}
	}()
	before, err := checked.Stat()
	if err != nil {
		return "", nil, err
	}
	dir, root, err = designeval.OpenModuleRoot(folder)
	if err != nil {
		return "", nil, err
	}
	after, err := root.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return "", root, errors.Join(errors.New("the builder's module changed while opening it; call generate_code again"), err)
	}
	return dir, root, nil
}

// failGenerateFault records an operation's raw failure on its span and returns
// the owner-selected recovery message as a server fault. The caller chooses
// which diagnostic details to include.
func failGenerateFault(span trace.Span, message string, err error) error {
	span.RecordError(err)
	span.SetStatus(codes.Error, message)
	return goa.Fault("%s", message)
}

// generateStudioSliceExternalMocks refreshes only the assigned service's
// generated external client mocks under the recorded implementation directory
// using the immutable gen/highbay_imports.json inventory and go.mod/go.sum
// recorded on the Studio build's current base generation commit. It reads the
// slice through the held *os.Root, compiles inside designeval's isolated
// snapshot environment (CGO_ENABLED=0, GOENV=off, GOWORK=off), and never
// touches design/, gen/, or sibling service files.
func (c *ControlPlane) generateStudioSliceExternalMocks(
	ctx context.Context,
	span trace.Span,
	module *os.Root,
	moduleDir, serviceKey, baseCommit string,
) (res *genhighbay.GenerateCodeResult, _ error) {
	if baseCommit == "" {
		return nil, genhighbay.MakeConflict(errors.New(
			"The open Studio build has no base generation commit; start the build again from the views page.",
		))
	}
	if err := reportProgress(ctx, 0, 3, "Reading the Studio base import inventory"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	repo, prefix, err := resolveStarterRepo(ctx, c.activeWorkspaceDir)
	if err != nil {
		return nil, failGenerateFault(span, "could not inspect the project repository for Studio mock generation", err)
	}
	invPath := prefix + importguard.InventoryPath
	rawInv, found, err := readGitBlob(ctx, repo, baseCommit, invPath)
	if err != nil {
		return nil, failGenerateFault(span, "could not read the Studio base import inventory", err)
	}
	if !found {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"Studio build base %s has no %s; start the build again from the views page",
			baseCommit, invPath,
		))
	}
	inv, err := importguard.ParseInventory(rawInv)
	if err != nil {
		return nil, failGenerateFault(span, "the Studio base import inventory is invalid", err)
	}
	svcInv, ok := inv[serviceKey]
	if !ok {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"Studio build base %s does not list service %q in %s",
			baseCommit, serviceKey, invPath,
		))
	}
	if len(svcInv.ExternalClients) == 0 {
		res = &genhighbay.GenerateCodeResult{
			FilesWritten: []string{}, Warnings: []string{},
		}
		if err := reportProgress(ctx, 3, 3, "Service "+serviceKey+" declares no external clients; no mocks to update"); err != nil {
			span.RecordError(err)
			res.Warnings = append(res.Warnings, "the final progress notification could not be delivered")
		}
		return res, nil
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, moduleDir, module)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
		}
		span.AddEvent("generation_refused", trace.WithAttributes(attribute.String("reason", "invalid_slice_snapshot")))
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("could not read the local %s slice: %w", serviceKey, err))
	}
	// Pin root go.mod and go.sum to the immutable base generation so an
	// unapproved local edit (such as a local replace directive) cannot escape
	// the slice or alter dependencies during mock generation.
	baseGoMod, hasMod, err := readGitBlob(ctx, repo, baseCommit, prefix+"go.mod")
	if err != nil {
		return nil, failGenerateFault(span, "could not read the Studio base go.mod", err)
	}
	if !hasMod {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"Studio build base %s has no %sgo.mod; start the build again from the views page",
			baseCommit, prefix,
		))
	}
	files["go.mod"] = string(baseGoMod)
	baseGoSum, hasSum, err := readGitBlob(ctx, repo, baseCommit, prefix+"go.sum")
	if err != nil {
		return nil, failGenerateFault(span, "could not read the Studio base go.sum", err)
	}
	if hasSum {
		files["go.sum"] = string(baseGoSum)
	} else {
		delete(files, "go.sum")
	}

	if err := reportProgress(ctx, 1, 3, "Generating external client mocks for "+serviceKey); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	singleInv := importguard.Inventory{serviceKey: svcInv}
	source := gitread.NewModuleSource(ctx, repo, prefix, baseCommit)
	defer func() {
		if closeErr := source.Close(); closeErr != nil {
			recordCloseFailure(span, res, closeErr,
				"external mocks were updated; closing the Studio base source failed; inspect the server trace for details")
		}
	}()
	mocks, err := c.evaluator.GenerateExternalMocks(ctx, designeval.ModuleSnapshot{Files: files, Source: source}, singleInv)
	if err != nil {
		return nil, c.mockGenerationFailure(ctx, span, err)
	}
	if err := reportProgress(ctx, 2, 3, "Publishing external client mocks"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	if err := c.serverCtx.Err(); err != nil {
		return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
	}
	published, err := genpublish.PublishExternalMocks(ctx, module, svcInv, mocks)
	if err != nil {
		if errors.Is(err, genpublish.ErrHandwrittenOutput) || errors.Is(err, genpublish.ErrInvalidOutputTarget) {
			return nil, genhighbay.MakeUnprocessable(err)
		}
		return nil, failGenerateFault(span, "external mock publication did not finish; inspect the server trace, then call generate_code again", err)
	}
	res = &genhighbay.GenerateCodeResult{
		FilesWritten: published.WrittenFiles, Warnings: published.Warnings,
	}
	if len(res.FilesWritten) == 0 {
		res.FilesWritten = []string{}
	}
	if len(res.Warnings) == 0 {
		res.Warnings = []string{}
	}
	span.AddEvent("external_mocks_published", trace.WithAttributes(
		attribute.String("highbay.service_key", serviceKey),
		attribute.Int("files_written", len(res.FilesWritten)),
	))
	if err := reportProgress(ctx, 3, 3, "External client mocks updated; run check_project to verify your service slice"); err != nil {
		span.RecordError(err)
		res.Warnings = append(res.Warnings, "external mocks were updated; the final progress notification could not be delivered")
	}
	return res, nil
}

// mockGenerationFailure is what the caller of generate_code gets when the
// external mock generation run under ctx failed with err. Go commands that
// may still run outrank every other reading, a cancellation included: a new
// call would start another load beside them. A canceled call may be made
// again on a running server. A failure in the slice's own files is the
// caller's to fix; any other failure names both owners.
func (c *ControlPlane) mockGenerationFailure(ctx context.Context, span trace.Span, err error) error {
	if fault, stuck := unconfirmedStopFault(span, err, "mock generation"); stuck {
		return fault
	}
	if c.serverCtx.Err() != nil || ctx.Err() != nil {
		return failGenerateFault(span, "code generation was canceled; call again on a running server", err)
	}
	diag := designeval.GenerationDiagnostic(err)
	if designeval.FailedOnModule(err) {
		return genhighbay.MakeUnprocessable(errors.New(diag))
	}
	return failGenerateFault(span, diag+"\nCorrect any reported local design or dependency problem, or ask the server operator to address compiler setup, storage, or dependency access. Then call generate_code again on the same server.", err)
}

// recordCloseFailure applies a failure to close a directory or source that
// generation used. Its raw error goes only to span. After publication the
// call still succeeds and res carries warning; after an earlier failure,
// that failure stays what the caller acts on.
func recordCloseFailure(span trace.Span, res *genhighbay.GenerateCodeResult, closeErr error, warning string) {
	span.RecordError(closeErr)
	if res != nil {
		res.Warnings = append(res.Warnings, warning)
	}
}

// reportProgress sends one MCP progress update for the current request:
// value of total units done, with message. It does nothing when the caller did
// not ask for progress, and fails when an update cannot be delivered.
func reportProgress(ctx context.Context, value, total float64, message string) error {
	if err := mcp.ReportProgress(ctx, value, &total, &message); err != nil {
		return fmt.Errorf("report progress: %w", err)
	}
	return nil
}
