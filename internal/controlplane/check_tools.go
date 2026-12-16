// This file selects tool requirements for the tests Go will actually run and
// supplies one authenticated offline environment before starting tests.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/verify/candidate"
)

const (
	// checkToolFilePrefix marks selected test files in go list output.
	checkToolFilePrefix = "highbay-check-test-file\t"
	// checkToolGoList includes external tests and excludes synthetic test
	// variants and packages Go loaded only as dependencies.
	checkToolGoList = `-f={{if and (not .DepOnly) (not .ForTest)}}{{$dir := .Dir}}` +
		`{{range .TestGoFiles}}{{printf "highbay-check-test-file\t%q\t%q\n" $dir .}}{{end}}` +
		`{{range .XTestGoFiles}}{{printf "highbay-check-test-file\t%q\t%q\n" $dir .}}{{end}}{{end}}`
)

// selectCheckToolRequirements uses the operation's existing go list command
// when present. The ordinary dependency phase stays quiet for Go-only checks.
func (op *checkOperation) selectCheckToolRequirements(
	ctx context.Context, mod, step, network string, env, args, targets []string,
) ([]checkToolRequirement, moduleOutcome, bool, error) {
	if len(op.copy.toolRequirements) == 0 {
		failure, passed, err := op.runGo(ctx, mod, step, network, true, env,
			append(append(args, `-f={{""}}`), targets...)...)
		return nil, failure, passed, err
	}
	capture := &cappedBuffer{limit: gitReadMaxOutput}
	op.inspectOutput = capture
	defer func() { op.inspectOutput = nil }()
	failure, passed, err := op.runGo(ctx, mod, step, network, true, env,
		append(append(args, checkToolGoList), targets...)...)
	if err != nil || !passed {
		return nil, failure, passed, err
	}
	if capture.overflow {
		return nil, failure, false, errors.New("could not read the complete Go test tool inventory")
	}
	var needs []checkToolRequirement
	for line := range strings.SplitSeq(capture.buf.String(), "\n") {
		fields, ok := strings.CutPrefix(line, checkToolFilePrefix)
		if !ok {
			continue
		}
		dirText, fileText, _ := strings.Cut(fields, "\t")
		dir, dirErr := strconv.Unquote(dirText)
		file, fileErr := strconv.Unquote(fileText)
		if dirErr != nil || fileErr != nil || !filepath.IsLocal(file) {
			return nil, failure, false, errors.New("the Go test tool inventory contained an invalid file")
		}
		needs = append(needs, op.checkToolRequirementsInFiles(dir, []string{file})...)
	}
	return needs, failure, true, nil
}

// checkToolRequirementsInFiles looks up selected Linux test paths in the
// server-owned grant copy. Files outside that copy cannot request tools.
func (op *checkOperation) checkToolRequirementsInFiles(dir string, files []string) []checkToolRequirement {
	rel, err := filepath.Rel(containerSource, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return nil
	}
	var needs []checkToolRequirement
	for _, file := range files {
		needs = append(needs, op.copy.toolRequirements[path.Join(filepath.ToSlash(rel), file)]...)
	}
	return needs
}

// checkModuleToolRequirements adds a targeted package inventory only for an
// exported module that has a tool declaration to confirm against Go's view.
func (op *checkOperation) checkModuleToolRequirements(ctx context.Context, mod string) ([]checkToolRequirement, error) {
	if !op.moduleDeclaresCheckTools(mod) {
		return nil, nil
	}
	needs, _, passed, err := op.selectCheckToolRequirements(ctx, mod, "inventory", "none", []string{"GOPROXY=off"},
		[]string{"list", "-e"}, []string{"./..."})
	if err == nil && !passed {
		err = errors.New("Go did not produce the test tool inventory")
	}
	return needs, err
}

// moduleDeclaresCheckTools checks the copied module before starting a package
// inventory. Go-only exports avoid an additional container.
func (op *checkOperation) moduleDeclaresCheckTools(mod string) bool {
	prefix := op.moduleGrantRel(mod)
	for file := range op.copy.toolRequirements {
		if prefix == "." || strings.HasPrefix(file, prefix+"/") {
			return true
		}
	}
	return false
}

// prepareCheckTools resolves the union of required commands once. Docker's
// local image store owns reuse. The operation reports why each command was
// requested and records the exact image used by the offline proofs.
func (op *checkOperation) prepareCheckTools(ctx context.Context, needs []checkToolRequirement) (string, error) {
	if len(needs) == 0 {
		return "", nil
	}
	commands := make(map[string]struct{}, len(needs))
	for _, need := range needs {
		if _, exists := commands[need.command]; !exists {
			fmt.Fprintf(op.out, "test tool %s required at %q:%d\n", need.command, need.file, need.line)
			commands[need.command] = struct{}{}
		}
	}
	names := slices.Sorted(maps.Keys(commands))
	identity, err := op.engine.CheckToolsIdentity(ctx, names)
	if err != nil {
		return "", err
	}
	if image, hashes := op.engine.FindCheckTools(ctx, identity); image != "" {
		fmt.Fprintf(op.out, "reused prepared test tools image %s\n%s", image, hashes)
		return image, nil
	}

	name, dir, err := op.prepareContainerWork()
	if err != nil {
		return "", err
	}
	work := candidate.CheckToolsWork{
		Name: name, Operation: op.id, Directory: dir,
		User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
	}
	fmt.Fprintln(op.out, "==> prepare required test tools")
	err = op.runCheckToolsContainer(ctx, name, func(ctx context.Context) error {
		return op.engine.CreateCheckToolsDownload(ctx, work, names)
	}, nil)
	if err != nil {
		return "", fmt.Errorf("prepare test tools %s; read check output %s: %w", strings.Join(names, ", "), op.id, err)
	}
	missing, err := os.Stat(filepath.Join(dir, "missing"))
	if err != nil {
		return "", fmt.Errorf("read resolved test tools: %w", err)
	}
	if missing.Size() == 0 {
		return "", nil
	}
	hashes, err := os.ReadFile(filepath.Join(dir, "archives", "SHA256SUMS"))
	if err != nil {
		return "", fmt.Errorf("read authenticated test tool hashes: %w", err)
	}

	work.Name = op.nextContainerName()
	var image string
	err = op.runCheckToolsContainer(ctx, work.Name, func(ctx context.Context) error {
		return op.engine.CreateCheckToolsAssembly(ctx, work)
	}, func(ctx context.Context) error {
		var err error
		image, err = op.engine.CommitCheckTools(ctx, work.Name, identity, hashes)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("assemble test tools %s; read check output %s: %w", strings.Join(names, ", "), op.id, err)
	}
	fmt.Fprintf(op.out, "<== prepared test tools image %s\n", image)
	return image, nil
}

// runCheckToolsContainer gives a preparation phase the same durable cleanup
// ownership as a Go container. A finalizer can record a successful assembly
// before its stopped container is removed.
func (op *checkOperation) runCheckToolsContainer(
	ctx context.Context, name string, create, finalize func(context.Context) error,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	op.owner.Containers = append(op.owner.Containers, ownedContainer{Name: name, State: stateCreationPending})
	if err := op.writeOwner(); err != nil {
		return err
	}
	code, err := op.runOwnedContainer(ctx, name, create)
	if err == nil && code != 0 {
		err = fmt.Errorf("tool preparation exited %d", code)
	}
	if err == nil && finalize != nil {
		err = finalize(ctx)
	}
	return errors.Join(err, op.settle(ctx, name))
}
