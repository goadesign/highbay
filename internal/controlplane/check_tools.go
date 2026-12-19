// This file selects tool requirements for the tests Go will actually run and
// checks that their commands are available on the developer's tool path.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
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
	ctx context.Context, mod, step string, args, targets []string,
) ([]checkToolRequirement, moduleOutcome, bool, error) {
	if !op.moduleNeedsToolInventory(mod) {
		failure, passed, err := op.runGo(ctx, mod, step,
			append(append(args, `-f={{""}}`), targets...)...)
		return nil, failure, passed, err
	}
	return op.inventoryCheckTools(ctx, mod, step, args, targets)
}

// inventoryCheckTools confirms the test files chosen by Go for this module
// or slice. Both declaration styles consume the same inventory.
func (op *checkOperation) inventoryCheckTools(
	ctx context.Context, mod, step string, args, targets []string,
) ([]checkToolRequirement, moduleOutcome, bool, error) {
	capture := &cappedBuffer{limit: gitReadMaxOutput}
	op.commandOutput = io.MultiWriter(op.out, capture)
	defer func() { op.commandOutput = nil }()
	failure, passed, err := op.runGo(ctx, mod, step,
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
		rel, err := filepath.Rel(op.workPath("src"), dir)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		rel = filepath.ToSlash(rel)
		needs = append(needs, op.copy.toolRequirements[path.Join(rel, file)]...)
	}
	return needs, failure, true, nil
}

// checkModuleToolRequirements adds a targeted package inventory only for an
// exported module that has a tool declaration to confirm against Go's view.
func (op *checkOperation) checkModuleToolRequirements(ctx context.Context, mod string) ([]checkToolRequirement, error) {
	if !op.moduleNeedsToolInventory(mod) {
		return nil, nil
	}
	return op.inventoryModuleCheckTools(ctx, mod)
}

// inventoryModuleCheckTools runs the offline inventory of a module whose
// dependencies are already prepared and whose source may require test tools.
func (op *checkOperation) inventoryModuleCheckTools(ctx context.Context, mod string) ([]checkToolRequirement, error) {
	needs, _, passed, err := op.inventoryCheckTools(ctx, mod, "inventory",
		[]string{"list", "-e"}, []string{"./..."})
	if err == nil && !passed {
		err = errors.New("Go did not produce the test tool inventory")
	}
	return needs, err
}

// moduleNeedsToolInventory avoids a Go inventory unless this module has a
// literal external tool requirement.
func (op *checkOperation) moduleNeedsToolInventory(mod string) bool {
	prefix := op.moduleGrantRel(mod)
	for file := range op.copy.toolRequirements {
		if prefix == "." || strings.HasPrefix(file, prefix+"/") {
			return true
		}
	}
	return false
}

// requireCheckTools reports commands missing from the same search path the
// Go test process receives, including the source that needs each command.
func (op *checkOperation) requireCheckTools(needs []checkToolRequirement) error {
	seen := make(map[string]bool)
	var missing []error
	for _, need := range needs {
		if seen[need.command] {
			continue
		}
		seen[need.command] = true
		fmt.Fprintf(op.out, "test tool %s required at %q:%d\n", need.command, need.file, need.line)
		if !checkToolOnPath(op.goTool.Path, need.command) {
			err := fmt.Errorf("install %s on the host tool path for %s:%d and rerun the check", need.command, need.file, need.line)
			fmt.Fprintln(op.out, err)
			missing = append(missing, err)
		}
	}
	return errors.Join(missing...)
}

// checkToolOnPath looks for an executable regular file on the native command path.
func checkToolOnPath(search, name string) bool {
	for _, dir := range filepath.SplitList(search) {
		file := filepath.Join(dir, name)
		info, err := os.Stat(file)
		if err == nil && info.Mode().IsRegular() && unix.Access(file, unix.X_OK) == nil {
			return true
		}
	}
	return false
}
