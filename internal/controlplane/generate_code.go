// This file regenerates the application or public local eval/ module through
// the server's held workspace and the same publisher used by highbay gen.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/shquote"
)

// GenerateCode writes the open build's agreed design in the builder's copy,
// compiles an isolated design snapshot, and publishes the generated files. On a
// Studio slice copy, contracts and gen/ are immutable on the build base, so
// GenerateCode reads the base commit's gen/highbay_imports.json and refreshes
// only the assigned service's external client mocks
// (services/<svc>/clients/<ext>/mocks/mock_gen.go) without touching design/,
// gen/, or sibling services. It holds the workspace lock, builder turn and root
// handles through publication and cleanup, so a new assignment cannot move the
// copy while it still writes. This operation leaves application build and tests
// to check_project.
func (c *ControlPlane) GenerateCode(
	ctx context.Context, p *genhighbay.GenerateCodePayload,
) (res *genhighbay.GenerateCodeResult, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.generate_code")
	defer span.End()
	target := "candidate"
	if p.Target != nil {
		target = *p.Target
	}
	span.SetAttributes(attribute.String("highbay.generation.target", target))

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
			if res == nil {
				retErr = failGenerateFault(span, "closing the module directory failed", errors.Join(retErr, closeErr))
			} else {
				span.RecordError(closeErr)
				res.Warnings = append(res.Warnings, "generated files were updated; closing a module directory failed; inspect the server trace for details")
			}
		}
	}()
	ready, err := c.builderCopyReadyForSlot(genCtx, c.activeWorkspaceDir, "generate_code", slot)
	if err != nil {
		return nil, recordBuildError(span, err, "read builder working copy")
	}
	if !ready.build.inForce {
		return nil, genhighbay.MakeConflict(errors.New("The open build is for an earlier agreed revision; ask the user to build the current agreed revision on the views page."))
	}
	if ready.build.file.StudioBuild && target == "eval" {
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"generate_code(target: \"eval\") is not permitted from a Studio Builder slice copy; the Test Writer owns eval/.",
		))
	}
	moduleDir, workspace, err := openBuildGenerationRoot(project, ready.folder)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("open the builder's module: %w", err))
	}
	roots = append(roots, workspace)
	if ready.build.file.StudioBuild {
		if ready.sliceServiceKey == "" {
			return nil, genhighbay.MakeConflict(errors.New(
				"generate_code on a Studio build requires an active service slice assignment; call get_builder_assignment first.",
			))
		}
		baseCommit := ready.build.file.BaseCommits[ready.build.file.BaseGeneration]
		return c.generateStudioSliceExternalMocks(genCtx, span, workspace, moduleDir, ready.sliceServiceKey, baseCommit, target)
	}
	module := workspace
	var agreed map[string]string
	if target == "eval" {
		module, err = openGenerationEvalModule(workspace)
		if err != nil {
			span.AddEvent("generation_refused", trace.WithAttributes(attribute.String("reason", "invalid_eval_module")))
			return nil, genhighbay.MakeUnprocessable(err)
		}
		roots = append(roots, module)
		moduleDir = filepath.Join(moduleDir, "eval")
	} else {
		agreed, err = decodeDesignSource(ready.build.file.DesignSource)
		if err != nil {
			return nil, failGenerateFault(span, "the build's saved design could not be read", err)
		}
		if err := writeBuildDesign(genCtx, module, agreed); err != nil {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("write the agreed design in your working folder: %w", err))
		}
	}
	if err := reportProgress(genCtx, 0, 3, "Reading the local "+target+" module"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(moduleDir, module)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read local generation module")
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("could not read the local %s module: %w", target, err))
	}
	if _, ok := files["go.mod"]; !ok {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the local %s module has no go.mod; create or restore it before generating code", target))
	}
	if target != "eval" {
		if err := buildGenerationModules(agreed, ready.build.file.GoMod, files["go.mod"], ready.folder, ready.goWork); err != nil {
			return nil, recordBuildError(span, err, "compare generation modules")
		}
	}
	if err := reportProgress(genCtx, 1, 3, "Compiling the design snapshot and generating code"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	generated, err := c.evaluator.Generate(genCtx, files)
	if err != nil {
		message := designeval.GenerationDiagnostic(err) + "\nCorrect any reported local design or dependency problem, or ask the server operator to address compiler setup, storage, or dependency access. Then call generate_code again on the same server."
		return nil, failGenerateFault(span, message, err)
	}
	if err := reportProgress(genCtx, 2, 3, "Publishing generated files"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	if err := c.serverCtx.Err(); err != nil {
		return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
	}
	published, err := genpublish.Publish(genCtx, module, generated)
	if err != nil {
		return nil, failGenerateFault(span, "generated publication did not finish; inspect the server trace, then call generate_code again", err)
	}
	res = &genhighbay.GenerateCodeResult{
		Target: target, FilesWritten: published.WrittenFiles, Warnings: published.Warnings,
	}
	// The service requires both lists even when publication returned no entries.
	if len(res.FilesWritten) == 0 {
		res.FilesWritten = []string{}
	}
	if len(res.Warnings) == 0 {
		res.Warnings = []string{}
	}
	span.AddEvent("generated_files_published", trace.WithAttributes(attribute.Int("files_written", len(res.FilesWritten))))
	if err := reportProgress(genCtx, 3, 3, "Generated files updated; application build and tests still need to run"); err != nil {
		span.RecordError(err)
		res.Warnings = append(res.Warnings, "gen/ was updated; the final progress notification could not be delivered")
	}
	return res, nil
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

// openGenerationEvalModule opens only the public eval/ child of the held
// workspace. The opened handle must identify the same non-symlink directory
// inspected through that parent, so replacement cannot redirect generation.
func openGenerationEvalModule(workspace *os.Root) (*os.Root, error) {
	info, err := workspace.Lstat("eval")
	if err != nil {
		return nil, fmt.Errorf("the local eval/ module is unavailable; create or restore its directory: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("the local eval/ module must be a real directory, not a symbolic link or file")
	}
	root, err := workspace.OpenRoot("eval")
	if err != nil {
		return nil, fmt.Errorf("open the local eval/ module: %w", err)
	}
	held, err := root.Stat(".")
	if err != nil || !os.SameFile(info, held) {
		return nil, errors.Join(errors.New("the local eval/ module changed while opening it; restore it and call again"), err, root.Close())
	}
	return root, nil
}

// buildGenerationModules returns builder-owned dependency corrections without
// changing either manifest. The saved module is a constructed build invariant;
// malformed builder files remain actionable user input.
func buildGenerationModules(
	design map[string]string, savedText, builderText, folder, goWork string,
) error {
	saved, err := designversion.Requirements(savedText)
	if err != nil {
		return fmt.Errorf("read the build's saved module: %w", err)
	}
	builder, err := designversion.Requirements(builderText)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf("correct go.mod in your working folder: %w", err))
	}
	missing, replacements, err := designversion.MissingModules(design, saved, builder)
	if err != nil {
		return fmt.Errorf("read the build's design imports: %w", err)
	}
	if len(missing) == 0 && len(replacements) == 0 {
		return nil
	}
	prefix := "GOWORK=off "
	if goWork != "off" {
		prefix = "GOWORK=" + shquote.Quote(goWork) + " "
	}
	steps := replacements
	for _, required := range missing {
		steps = append(steps, prefix+"go get "+shquote.Quote(required.String()))
	}
	steps = append(steps, prefix+"go mod tidy")
	return genhighbay.MakeMissingModules(fmt.Errorf("The agreed design was written in %s; gen/ was not changed. Correct the dependencies in that working folder, then call generate_code again:\n%s",
		shquote.Quote(folder), strings.Join(steps, "\n")))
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
// generated external client mocks (services/<svc>/clients/<ext>/mocks/mock_gen.go)
// using the immutable gen/highbay_imports.json inventory and go.mod/go.sum
// recorded on the Studio build's current base generation commit. It reads the
// slice through the held *os.Root, compiles inside designeval's isolated
// snapshot environment (CGO_ENABLED=0, GOENV=off, GOWORK=off), and never
// touches design/, gen/, or sibling service files.
func (c *ControlPlane) generateStudioSliceExternalMocks(
	ctx context.Context,
	span trace.Span,
	module *os.Root,
	moduleDir, serviceKey, baseCommit, target string,
) (*genhighbay.GenerateCodeResult, error) {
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
		res := &genhighbay.GenerateCodeResult{
			Target: target, FilesWritten: []string{}, Warnings: []string{},
		}
		if err := reportProgress(ctx, 3, 3, "Service "+serviceKey+" declares no external clients; no mocks to update"); err != nil {
			span.RecordError(err)
			res.Warnings = append(res.Warnings, "the final progress notification could not be delivered")
		}
		return res, nil
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(moduleDir, module)
	if err != nil {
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
	mocks, err := c.evaluator.GenerateExternalMocks(ctx, files, singleInv)
	if err != nil {
		if c.serverCtx.Err() != nil || ctx.Err() != nil {
			return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
		}
		diag := designeval.GenerationDiagnostic(err)
		if designeval.FailedOnModule(err) {
			return nil, genhighbay.MakeUnprocessable(errors.New(diag))
		}
		return nil, failGenerateFault(span, diag+"\nCorrect any reported local design or dependency problem, or ask the server operator to address compiler setup, storage, or dependency access. Then call generate_code again on the same server.", err)
	}
	allowed := make(map[string]bool, len(svcInv.ExternalClients))
	for _, ext := range svcInv.ExternalClients {
		allowed[path.Join("services", serviceKey, "clients", ext, "mocks/mock_gen.go")] = true
	}
	for p := range mocks {
		if !allowed[p] {
			return nil, failGenerateFault(span, "generated mock path fell outside the assigned service's external clients", fmt.Errorf("unexpected mock path %q for service %q", p, serviceKey))
		}
	}
	if err := reportProgress(ctx, 2, 3, "Publishing external client mocks"); err != nil {
		return nil, failGenerateFault(span, "could not report code-generation progress; call again", err)
	}
	if err := c.serverCtx.Err(); err != nil {
		return nil, failGenerateFault(span, "code generation was canceled; call again on a running server", err)
	}
	published, err := genpublish.PublishExternalMocks(ctx, module, mocks)
	if err != nil {
		if errors.Is(err, genpublish.ErrHandwrittenOutput) || errors.Is(err, genpublish.ErrInvalidOutputTarget) {
			return nil, genhighbay.MakeUnprocessable(err)
		}
		return nil, failGenerateFault(span, "external mock publication did not finish; inspect the server trace, then call generate_code again", err)
	}
	res := &genhighbay.GenerateCodeResult{
		Target: target, FilesWritten: published.WrittenFiles, Warnings: published.Warnings,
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
