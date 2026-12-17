// This file selects tool requirements for the tests Go will actually run and
// supplies one authenticated offline environment before starting tests.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	needed, err := op.moduleNeedsToolInventory(mod)
	if err != nil {
		return nil, moduleOutcome{}, false, err
	}
	if !needed {
		failure, passed, err := op.runGo(ctx, mod, step, network, true, env,
			append(append(args, `-f={{""}}`), targets...)...)
		return nil, failure, passed, err
	}
	return op.inventoryCheckTools(ctx, mod, step, network, env, args, targets)
}

// inventoryCheckTools confirms the test files chosen by Go for this module
// or slice. Both declaration styles consume the same inventory.
func (op *checkOperation) inventoryCheckTools(
	ctx context.Context, mod, step, network string, env, args, targets []string,
) ([]checkToolRequirement, moduleOutcome, bool, error) {
	capture := &cappedBuffer{limit: gitReadMaxOutput}
	op.commandOutput = io.MultiWriter(op.out, capture)
	defer func() { op.commandOutput = nil }()
	failure, passed, err := op.runGo(ctx, mod, step, network, true, env,
		append(append(args, checkToolGoList), targets...)...)
	if err != nil || !passed {
		return nil, failure, passed, err
	}
	if capture.overflow {
		return nil, failure, false, errors.New("could not read the complete Go test tool inventory")
	}
	var needs []checkToolRequirement
	var selections map[string][]string
	if len(op.toolSetup) != 0 {
		selections = make(map[string][]string)
	}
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
		rel, err := filepath.Rel(containerSource, dir)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		rel = filepath.ToSlash(rel)
		needs = append(needs, op.copy.toolRequirements[path.Join(rel, file)]...)
		if selections != nil {
			selections[rel] = append(selections[rel], file)
		}
	}
	if len(selections) == 0 {
		return needs, failure, true, nil
	}
	root, err := os.OpenRoot(op.path("src"))
	if err != nil {
		return nil, failure, false, err
	}
	for _, dir := range slices.Sorted(maps.Keys(selections)) {
		files := selections[dir]
		if !slices.ContainsFunc(files, func(file string) bool {
			return op.copy.toolInvocationFiles[path.Join(dir, file)]
		}) {
			continue
		}
		invocations, err := checkRequiredInvocations(root.FS(), dir, files, op.toolSetup)
		if err != nil {
			return nil, failure, false, errors.Join(err, root.Close())
		}
		needs = append(needs, invocations...)
	}
	return needs, failure, true, root.Close()
}

// checkModuleToolRequirements adds a targeted package inventory only for an
// exported module that has a tool declaration to confirm against Go's view.
func (op *checkOperation) checkModuleToolRequirements(ctx context.Context, mod string) ([]checkToolRequirement, error) {
	needed, err := op.moduleNeedsToolInventory(mod)
	if err != nil || !needed {
		return nil, err
	}
	return op.inventoryModuleCheckTools(ctx, mod)
}

// inventoryModuleCheckTools runs the offline inventory of a module whose
// dependencies are already prepared and whose source may require test tools.
func (op *checkOperation) inventoryModuleCheckTools(ctx context.Context, mod string) ([]checkToolRequirement, error) {
	needs, _, passed, err := op.inventoryCheckTools(ctx, mod, "inventory", "none", []string{"GOPROXY=off"},
		[]string{"list", "-e"}, []string{"./..."})
	if err == nil && !passed {
		err = errors.New("Go did not produce the test tool inventory")
	}
	return needs, err
}

// moduleNeedsToolInventory avoids a Go inventory unless this module has a
// declaration or a possible invocation backed by setup evidence.
func (op *checkOperation) moduleNeedsToolInventory(mod string) (bool, error) {
	prefix := op.moduleGrantRel(mod)
	for file := range op.copy.toolInvocationFiles {
		if prefix == "." || strings.HasPrefix(file, prefix+"/") {
			if err := op.readToolSetup(); err != nil || len(op.toolSetup) != 0 {
				return len(op.toolSetup) != 0, err
			}
			break
		}
	}
	for file := range op.copy.toolRequirements {
		if prefix == "." || strings.HasPrefix(file, prefix+"/") {
			return true, nil
		}
	}
	return false, nil
}

// readToolSetup inspects the immutable grant's setup files once. The server
// may already have supplied evidence from outside a committed module export.
func (op *checkOperation) readToolSetup() error {
	if len(op.copy.toolSetupFiles) == 0 {
		return nil
	}
	root, err := os.OpenRoot(op.path("src"))
	if err != nil {
		return err
	}
	if op.toolSetup == nil {
		op.toolSetup = make(map[string]checkToolSource)
	}
	for _, file := range op.copy.toolSetupFiles {
		data, err := fs.ReadFile(root.FS(), file)
		if err != nil {
			return errors.Join(fmt.Errorf("read copied test setup %q: %w", file, err), root.Close())
		}
		collectCheckSetupPackages(op.toolSetup, file, data)
	}
	op.copy.toolSetupFiles = nil
	return root.Close()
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
			if setup, found := op.toolSetup[need.command]; found {
				fmt.Fprintf(op.out, "test setup declares %s at %q:%d\n", need.command, setup.File, setup.Line)
			}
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
