package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

// quickstartGuide names Goa-AI's generated guide at the module root.
const quickstartGuide = "AGENTS_QUICKSTART.md"

// gen evaluates the selected module in an isolated workspace and publishes
// generated code through the same held module directory it read. The
// publisher exchanges gen atomically and records outside outputs for
// recovery. Neither generation nor publication changes the Go manifests.
func (runtime projectRuntime) gen(args []string, stdout, stderr io.Writer) (err error) {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "Install missing pinned protobuf tools if the design requires them")
	dir := fs.String("dir", ".", "root directory of the Go module containing the design")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cleanDir, root, err := designeval.OpenModuleRoot(*dir)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		closeErr := root.Close()
		switch {
		case closeErr == nil:
		case published:
			// gen/ is already updated; a failure to close the handle does not
			// undo that.
			fmt.Fprintf(stderr, "warning: gen/ was updated; closing the module directory failed: %v\n", closeErr)
		default:
			err = errors.Join(err, closeErr)
		}
	}()
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, cleanDir, root)
	if err != nil {
		return err
	}

	parent := localSuiteParent(files["go.mod"])
	roots := []string{cleanDir}
	var designDir string
	if parent == "" {
		designDir, err = repoclass.GoaDesignEntry(files)
		if err != nil {
			return err
		}
	} else {
		roots = append(roots, filepath.Dir(cleanDir))
	}
	ev, err := runtime.newLocalEvaluator(roots...)
	if err != nil {
		return err
	}
	ev.SetProtobufResolver(runtime.protobufResolver(*yes, stderr, cleanDir))
	evClosed := false
	defer func() {
		if !evClosed {
			err = errors.Join(err, ev.Close())
		}
	}()
	var generated map[string][]byte
	if parent == "" {
		snapshot := designeval.ModuleSnapshot{Files: files, Source: designeval.SourceFromRoot(root)}
		generated, err = ev.GenerateRepository(ctx, root, snapshot, designDir)
	} else {
		generated, err = generateStudioSuite(ctx, ev, cleanDir, root, files, parent)
	}
	if err != nil {
		return err
	}
	// The command owns its evaluator; a failed close leaves gen/ untouched.
	evClosed = true
	if err := ev.Close(); err != nil {
		return err
	}
	result, publishErr := genpublish.Publish(ctx, root, generated)
	published = publishErr == nil
	if published {
		fmt.Fprintf(stdout, "gen/ updated in %s\n", cleanDir)
		for _, group := range []struct {
			label string
			paths []string
		}{{"added", result.Added}, {"changed", result.Changed}, {"removed", result.Removed}} {
			fmt.Fprintf(stdout, "%s: %d\n", group.label, len(group.paths))
			for _, p := range group.paths {
				fmt.Fprintf(stdout, "  %s\n", p)
			}
		}
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", warning)
	}
	if publishErr != nil {
		return publishErr
	}
	if missing := missingRequirements(files, generated); len(missing) > 0 {
		fmt.Fprintf(stdout, "The generated code imports %s, which go.mod does not require. Run `go mod tidy` in %s.\n",
			strings.Join(missing, ", "), cleanDir)
	}
	if parent != "" {
		fmt.Fprintln(stdout, "The evaluator was generated. Run GOWORK=off go test ./... in", cleanDir,
			"to check the acceptance package against it.")
		return nil
	}
	if _, studio := generated[importguard.InventoryPath]; studio {
		fmt.Fprintln(stdout, "Run GOWORK=off go test ./... in", cleanDir,
			"to check the services against the generated code.")
		return nil
	}
	// Generation compiles only what the design imports; it does not build the
	// whole application against the new gen/, so it cannot tell whether the
	// rest of the hand-written code still matches it.
	fmt.Fprintln(stdout, "highbay gen did not build the whole application against the new gen/;"+
		" check that hand-written code such as internal/ and cmd/ still matches it"+
		" before you run highbay verify or start a live target.")
	fmt.Fprintln(stdout, "Next: highbay preview -dir", cleanDir)
	return nil
}

// missingRequirements returns, sorted, the import paths in the generated Go
// files whose module go.mod does not require, ignoring the standard library
// and the module's own packages. It reads import lines only.
func missingRequirements(files map[string]string, generated map[string][]byte) []string {
	mod, requires := moduleRequirements(files["go.mod"])
	seen := map[string]bool{}
	for p, content := range generated {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		for _, imp := range goImports(content) {
			first, _, _ := strings.Cut(imp, "/")
			if !strings.Contains(first, ".") || imp == mod || strings.HasPrefix(imp, mod+"/") {
				continue
			}
			if !slices.ContainsFunc(requires, func(r string) bool { return imp == r || strings.HasPrefix(imp, r+"/") }) {
				seen[imp] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
