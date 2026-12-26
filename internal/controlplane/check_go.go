// This file runs check commands with the developer's Go toolchain on private
// operation files. Commands run as the project server's operating-system user.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/procgroup"
)

// CheckGo is the developer's Go executable and environment selected by the
// check helper's composition root. Dependency resolution uses the developer's
// configured module downloads. Test and inventory commands use the same
// caches without receiving those download settings or credentials.
type CheckGo struct {
	// Executable is the absolute path of the selected Go binary.
	Executable string
	// Path is the absolute directory list used to find host tools.
	Path string
	// Env contains the compiler and Go cache settings.
	Env []string
	// ResolveEnv contains only the environment for dependency resolution.
	ResolveEnv []string
}

const (
	// checkGoGrace bounds the time a canceled command gets to flush output.
	checkGoGrace = time.Second
	// checkGoStopTimeout bounds the wait for the command's whole process group.
	checkGoStopTimeout = 5 * time.Second
)

// errCheckCommandsMayRun is the project server's answer when a check
// helper exits and leaves its operation's active marker: the helper kept
// the check's files after a stop it could not confirm, or died while its Go
// commands ran. Whatever the helper reported is traced, never returned.
var errCheckCommandsMayRun = errors.New(
	"the check's Go commands may still be running, so Highbay kept its files")

// goCommandsMayRun reports whether err says Go commands Highbay started may
// still be running: a process group whose stop could not be confirmed, in
// this process, or a check helper that left its operation's active marker.
// It is the one test for that fact; the messages below and every caller that
// keeps such an error from being saved as an ordinary failure use it.
func goCommandsMayRun(err error) bool {
	return errors.As(err, new(*procgroup.StopError)) || errors.Is(err, errCheckCommandsMayRun)
}

// stopUnconfirmed explains to the person a step, such as "service check",
// whose Go commands Highbay could not confirm stopped, as goCommandsMayRun
// reads err. Their files are kept and nothing retries on its own. ok is
// false for any other err.
func stopUnconfirmed(err error, step string) (message string, ok bool) {
	if !goCommandsMayRun(err) {
		return "", false
	}
	return "Highbay could not confirm that the " + step + "'s Go commands stopped, so it kept their files. " +
		"Make sure none of them is still running, then retry the " + step + ".", true
}

// unconfirmedStopFault is the one refusal an API caller gets when err, from
// the Go commands Highbay ran for step (such as "mock generation"), says
// they may still run, as goCommandsMayRun reads it. Highbay could not
// confirm those commands stopped and kept their files. It still admits a
// later run of step, which would work beside them, so the message asks the
// person running Highbay to make sure they ended and does not suggest
// calling again. Callers check it first, before a cancellation or a
// caller-fixable failure, and return the fault unchanged. Its message names
// no folder or process group; err, which does, goes only to span. ok is
// false, and span is left alone, for any other err.
func unconfirmedStopFault(span trace.Span, err error, step string) (fault error, ok bool) {
	if !goCommandsMayRun(err) {
		return nil, false
	}
	message := "Highbay could not confirm that the " + step + "'s Go commands stopped, so it kept their files. " +
		"The person running Highbay must make sure none of them is still running before the " + step +
		" runs again."
	span.RecordError(err)
	span.SetStatus(codes.Error, message)
	return goa.Fault("%s", message), true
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
	return designeval.StageContractPackageInputs(ctx, dstDir, nil,
		map[string]string{"go.mod": goMod}, designeval.SourceFromRoot(root), "")
}

// runGo executes a command from its selected module in the operation's source.
func (op *checkOperation) runGo(
	ctx context.Context, mod, step string, args ...string,
) (moduleOutcome, bool, error) {
	dir := filepath.Join(op.workPath("src"), filepath.FromSlash(op.moduleGrantRel(mod)))
	return op.runGoAt(ctx, mod, step, dir, args...)
}

// runGoAt runs a command in the named directory after preparing its private home.
func (op *checkOperation) runGoAt(
	ctx context.Context, mod, step, dir string, args ...string,
) (moduleOutcome, bool, error) {
	if err := op.prepareCheckGoHome(ctx); err != nil {
		return moduleOutcome{}, false, err
	}
	return op.runGoCommand(ctx, mod, step, dir, args...)
}

// prepareCheckGoHome disables telemetry once before commands can use the
// accepted source. A background telemetry process could write into that home
// while cleanup removes it. The settings command uses the private home even
// when the next command will resolve dependencies with the developer's home.
func (op *checkOperation) prepareCheckGoHome(ctx context.Context) error {
	if op.goHomeReady {
		return nil
	}
	failure, ok, err := op.runGoCommand(ctx, ".", "telemetry", op.workPath("."), "telemetry", "off")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("disable Go telemetry in the check's private home: go telemetry off exited %d", failure.exitCode)
	}
	op.goHomeReady = true
	return nil
}

// runGoCommand supervises one Go invocation, saves its output, and reports
// separately whether Go failed or the command could not run or stop.
func (op *checkOperation) runGoCommand(
	ctx context.Context, mod, step, dir string, args ...string,
) (_ moduleOutcome, _ bool, retErr error) {
	ctx, span := checkTracer(ctx).Start(ctx, "highbay.check.go", trace.WithAttributes(
		attribute.String("highbay.check.module", mod),
		attribute.String("highbay.check.step", step),
	))
	defer func() { endCheckSpan(span, retErr) }()
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check was canceled before %s of %s: %w", step, mod, err)
	}
	cmd := exec.CommandContext(ctx, op.goTool.Executable, args...)
	cmd.Dir = dir
	cmd.Env = op.goEnv(dir, step)
	output := op.commandOutput
	if output == nil {
		output = op.out
	}
	cmd.Stdout, cmd.Stderr = output, output
	if step == downloadModuleMetadata {
		// Go emits the whole graph as JSON, but this check consumes only the
		// cache entries, exit status and diagnostics.
		cmd.Stdout = io.Discard
	}

	fmt.Fprintf(op.out, "==> %s %s: go %s\n", step, mod, strings.Join(args, " "))
	start := op.out.size()
	runErr, stopErr := procgroup.Run(cmd, syscall.SIGTERM, checkGoGrace, checkGoStopTimeout)
	end := op.out.size()
	if stopErr != nil {
		op.keepScratch = true
		return moduleOutcome{}, false, errors.Join(runErr, stopErr)
	}
	if err := ctx.Err(); err != nil {
		return moduleOutcome{}, false, fmt.Errorf("check was canceled during %s of %s: %w", step, mod, err)
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return moduleOutcome{}, false, fmt.Errorf("run Go %s for %s: %w", step, mod, runErr)
	}
	code := cmd.ProcessState.ExitCode()
	fmt.Fprintf(op.out, "<== %s %s: exit %d\n", step, mod, code)
	span.SetAttributes(attribute.Int("highbay.check.exit_code", code))
	if code != 0 {
		return moduleOutcome{dir: mod, step: step, exitCode: code, start: start, end: end}, false, nil
	}
	return moduleOutcome{}, true, nil
}

// goEnv is shared by the Go runner and the Studio package loader.
func (op *checkOperation) goEnv(dir, step string) []string {
	tmp := op.workPath("tmp")
	if op.tempLink != nil {
		tmp = op.tempLink.path
	}
	env := append(slices.Clone(op.goTool.Env),
		"PATH="+op.goTool.Path, "HOME="+op.workPath("home"), "TMPDIR="+tmp, "PWD="+dir,
		"GOPROXY=off", "GONOPROXY=none", "GOSUMDB=off", "GOAUTH=off",
	)
	switch step {
	case "download", downloadModuleMetadata, "resolve", "tidy":
		env = append(env, op.goTool.ResolveEnv...)
	}
	return env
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
