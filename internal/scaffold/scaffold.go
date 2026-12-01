// Package scaffold creates a new Highbay starter project for `highbay init` and
// the init_project tool: a Goa / Goa-AI service module and the evaluator suite
// that `highbay verify` runs against it. By default the project is blank: a
// service with no methods, a Story with no flows, and one scenario that checks
// the program starts and listens. With Options.Example it is a worked example
// instead, whose helper agent prices items through a tool.
//
// Init builds the whole project in the operator-provided work directory,
// running `go mod tidy` in each module and generating its code with a
// Generator (Highbay's Goa generator, the one `highbay gen` uses), and
// renames the staging directory to the target only when every step
// succeeded. A failed or canceled step removes the staging directory, so the
// target is never left half-written. When child cleanup cannot be confirmed,
// the protected stage is retained instead. Each failed command keeps its log
// and names it in the error.
package scaffold

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"text/template"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/goadesign/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitenv"
	"github.com/goadesign/highbay/internal/procgroup"
)

type (
	// Options describes the project Init creates.
	Options struct {
		// Dir is the directory to create. It must not exist.
		Dir string
		// WorkDir is an existing operator-owned parent for staging and logs,
		// outside the target parent and the builder's write grant. It needs
		// read, write, and search permission for allocation and cleanup, and
		// must share the destination filesystem so publication moves one tree.
		WorkDir string
		// Module is the candidate's Go module path, such as
		// example.com/shop. Its last element names the service.
		Module string
		// HighbayVersion is the exact github.com/goadesign/highbay version
		// required by the generated starter modules that import Highbay.
		HighbayVersion string
		// Example selects the worked example instead of the blank project:
		// a price-answering service with a helper agent, a model gateway, a
		// prompt override method, one Story flow and four scenarios. The
		// zero value creates the blank project.
		Example bool
		// OmitReadme skips the starter README when in-place publication
		// already has one to preserve outside the starter commit.
		OmitReadme bool
		// OnPhase, when set, is called as each slow part of the preparation
		// begins, with a short sentence for the user naming it: resolving a
		// module's dependencies, generating its code, building and testing
		// it, and committing the starter. An error it returns stops the
		// preparation with that error, as a canceled context does.
		OnPhase func(phase string) error
	}

	// Layout holds the starter service name and the legacy single-service
	// candidate command. Studio verification takes its commands from
	// the generated service inventory.
	Layout struct {
		// Service is the candidate service and binary name, the last element
		// of the module path, such as "shop".
		Service string
		// CandidatePackage is the candidate command package relative to the
		// project directory, such as "./cmd/shop".
		CandidatePackage string
	}

	// Runner runs one command in dir, writing its combined output to the
	// file at logPath, and returns once every process it started has
	// exited. Init uses RunCommand; tests substitute their own.
	Runner func(ctx context.Context, dir, logPath string, args ...string) error

	// Generator supplies the generated files for the two starter modules.
	// Generate takes a module's manifests and authored Go sources.
	// GenerateSystemSuite additionally reads the adjacent system's authored
	// design through its held root. Both return paths
	// relative to the module being generated. *designeval.Evaluator runs the
	// design in its own workspace. Init owns and closes the Generator.
	Generator interface {
		Generate(ctx context.Context, files map[string]string) (map[string][]byte, error)
		GenerateSystemSuite(
			ctx context.Context, parent, suite *os.Root, files map[string]string, parentModule string,
		) (map[string][]byte, error)
		Close() error
	}

	// data is what the templates are rendered with.
	data struct {
		// Name is the service name, the last element of Module.
		Name string
		// Pkg is the Go package Goa generated for the service: Name, or
		// Name with "_" appended when Name is reserved in generated Go code
		// (errors becomes errors_). Only templates rendered after generation
		// use it.
		Pkg string
		// Module is the candidate's module path.
		Module string
		// HighbayVersion is the evaluator's required Highbay version.
		HighbayVersion string
		// GoVersion is the go directive of Highbay's own go.mod.
		GoVersion string
		// GoaVersion, GoaAIVersion and ModelVersion are the versions
		// Highbay's own go.mod requires.
		GoaVersion, GoaAIVersion, ModelVersion string
		// StoryVersion is the github.com/goadesign/highbay/story version
		// Highbay's own go.mod requires: the Story language this Highbay
		// evaluates, which the starter's design/story.go imports.
		StoryVersion string
	}

	// variant is one of the two projects Init can create.
	variant struct {
		// templates is the folder in templatesFS holding its candidate/ and
		// eval/ template trees.
		templates string
		// studio selects the system and adjacent evaluator contract used by
		// the blank starter while the worked example still uses the legacy layout.
		studio bool
		// story summarizes the Story its design/story.go declares, as an
		// evaluation reports it. Init renders the test module's Story table
		// from it, as a build renders it from the evaluated Story, so the
		// starter's generated test program equals what the first build
		// prepares.
		story []designeval.StorySummary
	}

	// moduleStep is one module of the project and the files it is built
	// from.
	moduleStep struct {
		// dir is the module's directory relative to the project root.
		dir string
		// templates is the template directory holding its files.
		templates string
		// label names the module in the phases reported to the user.
		label string
	}

	// StepError reports the command that failed while creating a project.
	StepError struct {
		// Args is the command line.
		Args []string
		// Summary is a caller-safe command summary without internal git override
		// flags, such as "go mod tidy" or "git commit".
		Summary string
		// Module is the module directory it ran in: "." or "eval".
		Module string
		// Log is the file holding its complete output; Init keeps it.
		Log string
		// Tail is the end of that output.
		Tail string
		// Err is the command's error.
		Err error
	}

	// stuckError reports a command whose processes did not all exit.
	stuckError struct {
		// err is procgroup.Run's stop error.
		err error
	}
)

// SuiteDir is the directory, relative to the project directory, where Init
// writes the evaluator suite's module <module>/eval. The project server
// reads that module's go.mod from there. The generator recognizes the same
// folder (designeval.TestModuleDir) when it writes the suite's program.
const SuiteDir = designeval.TestModuleDir

const (
	// quickstartGuide is the one file generation writes outside gen/:
	// goa-ai's guide for coding agents, written at the module root.
	quickstartGuide = "AGENTS_QUICKSTART.md"
	// highbayModule is Highbay's module path.
	highbayModule = "github.com/goadesign/highbay"
	// storyModule is the path of the Story language's module, which the
	// starter's design/story.go imports.
	storyModule = "github.com/goadesign/highbay/story"
	// stopGrace is how long a canceled command's process group gets to exit
	// after SIGTERM.
	stopGrace = 5 * time.Second
	// stopTimeout bounds the wait for a command's process group to empty.
	stopTimeout = 10 * time.Second
	// maxTail bounds how much of a failed command's log a StepError quotes.
	maxTail = 4 << 10
)

var (
	// templatesFS holds the project files of both variants, each under its
	// own folder. Files end in .tmpl so the Go tooling ignores them here;
	// "_name_" in a path is the service name, and "gitignore.tmpl" becomes
	// ".gitignore".
	//
	//go:embed all:templates
	templatesFS embed.FS

	// commitHexPattern matches a full 40- or 64-character lowercase hex Git
	// commit ID.
	commitHexPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

	// blankVariant is the default Studio project. Its Story has no flows.
	blankVariant = variant{templates: "templates/blank", studio: true}

	// exampleVariant is the worked example. Its Story
	// (templates/example/candidate/design/story.go.tmpl) has one finished
	// flow.
	exampleVariant = variant{
		templates: "templates/example",
		story: []designeval.StorySummary{{
			Name:  "Prices",
			Flows: []designeval.StoryFlow{{Key: "prices-cookie", Title: "Price a cookie", Complete: true}},
		}},
	}
)

// Init creates the project described by o, running every command with run
// and generating each module's code with gen, which it closes before
// returning. It returns the service name. On error the target is unchanged.
// Logs of failed commands are retained, and a command whose child cleanup is
// unconfirmed also retains its stage.
func Init(ctx context.Context, o Options, run Runner, gen Generator) (string, error) {
	name, stage, _, err := prepare(ctx, o, run, gen, false)
	if err != nil {
		return "", err
	}
	if err := stage.publish(); err != nil {
		return "", errors.Join(err, os.RemoveAll(stage.path))
	}
	return name, nil
}

// Prepare builds and tests the starter project described by o inside a new
// protected staging directory under o.WorkDir, initializes its Git repository
// and records its initial commit ("Initial scaffold") without publishing it to
// o.Dir, closing gen and removing command logs on success. It returns the
// derived service name, the completed physical staging directory path, and the
// initial commit ID so the caller can record its write-ahead log and publish
// the directory atomically. On error the target is unchanged, failed-command
// logs are retained, and a command whose child cleanup is unconfirmed also
// retains its staging directory.
func Prepare(ctx context.Context, o Options, run Runner, gen Generator) (name, stagePath, commit string, err error) {
	name, stage, commit, err := prepare(ctx, o, run, gen, true)
	if err != nil {
		return "", "", "", err
	}
	return name, stage.path, commit, nil
}

// FirstCommitPaths returns the top-level entries of the project Init writes
// for the blank project, or with example for the worked example: what the
// project's first commit stages. The worked example also has hand-written
// packages under internal/ and, because its design declares an agent, the
// guide goa-ai generates for coding agents.
func FirstCommitPaths(example bool) []string {
	if example {
		return []string{".gitignore", "README.md", quickstartGuide, "go.mod", "go.sum", "design", "gen", "internal", "cmd", "eval"}
	}
	return []string{".gitignore", "README.md", "go.mod", "go.sum", "design", "diagram", "docs", "gen", "services", "eval"}
}

// RunCommand runs args in dir as its own process group with GOWORK=off, so a
// go.work file around dir cannot change the new modules, strips inherited
// repository-redirecting Git variables while preserving operator author and
// config variables, and writes the combined output to a new file at logPath.
// Go command temporary files also use that protected log directory rather than
// inherited TMPDIR or GOTMPDIR, including Go's saved GOTMPDIR setting. When ctx
// ends the group gets SIGTERM, then SIGKILL; a group that does not exit is
// reported as a stuck error so Init keeps the staging directory its processes
// may still use.
func RunCommand(ctx context.Context, dir, logPath string, args ...string) error {
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create command log: %w", err)
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = commandEnv(filepath.Dir(logPath))
	cmd.Stdout, cmd.Stderr = log, log
	runErr, stopErr := procgroup.Run(cmd, syscall.SIGTERM, stopGrace, stopTimeout)
	if stopErr != nil {
		return errors.Join(&stuckError{err: stopErr}, runErr, log.Close())
	}
	return errors.Join(runErr, log.Close())
}

// ValidVersion reports whether v is an exact module version: a canonical
// semantic version such as v1.2.3, v1.2.3-pre or a pseudo-version, not a
// query such as latest or a branch name, and without build metadata such as
// +dirty.
func ValidVersion(v string) bool {
	return semver.IsValid(v) && semver.Canonical(v) == v
}

// HighbayVersion returns the exact canonical github.com/goadesign/highbay module
// version recorded in info, or empty when info is nil, Highbay is an unpublished
// "(devel)" build or local replacement, or info records no valid Highbay version.
// When the binary's main module is github.com/goadesign/highbay, it checks
// info.Main; when Highbay is embedded as a dependency of another main module, it
// checks the github.com/goadesign/highbay entry in info.Deps and never uses the
// host application's info.Main.Version.
func HighbayVersion(info *debug.BuildInfo) string {
	if info == nil {
		return ""
	}
	if info.Main.Path == highbayModule {
		return moduleHighbayVersion(&info.Main)
	}
	for _, dep := range info.Deps {
		if dep != nil && dep.Path == highbayModule {
			return moduleHighbayVersion(dep)
		}
	}
	return ""
}

// LayoutForModule validates a Go module path and derives the starter's
// service name from its last element. For example, example.com/shop gives
// shop and, for the legacy layout, the command ./cmd/shop. Invalid module
// paths or service names return an error without running tooling.
func LayoutForModule(modulePath string) (Layout, error) {
	if err := module.CheckPath(modulePath); err != nil {
		return Layout{}, fmt.Errorf("%q: %w", modulePath, err)
	}
	name := path.Base(modulePath)
	if !designeval.ValidServiceName(name) {
		return Layout{}, fmt.Errorf("%q must end in a service name of lowercase letters and digits starting with a letter, other than a Go keyword or main, such as example.com/shop", modulePath)
	}
	return Layout{
		Service:          name,
		CandidatePackage: "./cmd/" + name,
	}, nil
}

// StarterLayout parses a starter project's go.mod and SuiteDir/go.mod, which
// the caller read from one commit, without running Go tooling or project code.
// It checks that the root module path ends in a valid service name and that
// the suite module is <module>/eval. Its result includes the candidate
// command path used by the legacy single-service layout.
func StarterLayout(rootGoMod, evalGoMod []byte) (Layout, error) {
	rootMod, err := modfile.ParseLax("go.mod", rootGoMod, nil)
	if err != nil {
		return Layout{}, fmt.Errorf("parse go.mod: %w", err)
	}
	if rootMod.Module == nil || rootMod.Module.Mod.Path == "" {
		return Layout{}, errors.New("go.mod does not declare a module path")
	}
	modulePath := rootMod.Module.Mod.Path
	layout, err := LayoutForModule(modulePath)
	if err != nil {
		return Layout{}, fmt.Errorf("go.mod module %w", err)
	}
	evalFile := SuiteDir + "/go.mod"
	evalMod, err := modfile.ParseLax(evalFile, evalGoMod, nil)
	if err != nil {
		return Layout{}, fmt.Errorf("parse %s: %w", evalFile, err)
	}
	if evalMod.Module == nil || evalMod.Module.Mod.Path == "" {
		return Layout{}, fmt.Errorf("%s does not declare a module path", evalFile)
	}
	if want := modulePath + "/" + SuiteDir; evalMod.Module.Mod.Path != want {
		return Layout{}, fmt.Errorf("%s declares module %q, want %q", evalFile, evalMod.Module.Mod.Path, want)
	}
	return layout, nil
}

// GeneratedSuiteCommand returns the package, relative to SuiteDir, of the
// evaluator suite's program, which the generator writes with the test
// module's gen/ folder: ./gen/cmd/<service>-evals, named by
// designeval.SuiteCommandPackage, the rule the generator uses. It uses only
// l.Service, so a Layout from LayoutForModule or StarterLayout gives the same
// path. For example, the layout of example.com/shop gives
// ./gen/cmd/shop-evals.
func (l Layout) GeneratedSuiteCommand() string {
	return designeval.SuiteCommandPackage(l.Service)
}

// Error describes the failed command and the end of its output.
func (e *StepError) Error() string {
	return fmt.Sprintf("%s (in module %s) failed: %v; full output in %s\n%s", strings.Join(e.Args, " "), e.Module, e.Err, e.Log, e.Tail)
}

// Unwrap returns the command's error.
func (e *StepError) Unwrap() error {
	return e.Err
}

// Error describes the processes left running.
func (e *stuckError) Error() string {
	return "command processes did not exit: " + e.err.Error()
}

// Unwrap returns procgroup.Run's stop error.
func (e *stuckError) Unwrap() error {
	return e.err
}

// prepare validates o, builds and tests the starter project in a protected
// staging directory under o.WorkDir, closes gen, optionally records the initial
// Git commit in the staged repository when commitRepo is true, and removes
// command logs once every step succeeds.
func prepare(ctx context.Context, o Options, run Runner, gen Generator, commitRepo bool) (name string, stage *initStage, commit string, err error) {
	genClosed := false
	defer func() {
		if !genClosed {
			err = errors.Join(err, gen.Close())
		}
	}()
	d, err := newData(o)
	if err != nil {
		return "", nil, "", err
	}
	target, err := filepath.Abs(o.Dir)
	if err != nil {
		return "", nil, "", err
	}
	// Prepare returns only a staged tree. Its caller validates the actual
	// publication destinations, which may be entries of an existing workspace.
	if !commitRepo {
		if _, err := os.Lstat(target); err == nil {
			return "", nil, "", fmt.Errorf(
				"%s already exists; highbay init only creates a new directory (pass a new path such as -dir %s, or change to the parent directory and remove an empty directory first)",
				target,
				filepath.Join(target, d.Name),
			)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, "", fmt.Errorf("check %s: %w", target, err)
		}
	}
	stage, err = newInitStage(target, o.WorkDir)
	if err != nil {
		return "", nil, "", err
	}
	staging, logs := stage.path, stage.logs
	phase := o.OnPhase
	if phase == nil {
		phase = func(string) error { return nil }
	}
	v := blankVariant
	if o.Example {
		v = exampleVariant
	}
	if err := build(ctx, staging, logs, d, v, run, gen, phase, o.OmitReadme); err != nil {
		var stuck *stuckError
		if errors.As(err, &stuck) {
			return "", nil, "", fmt.Errorf("%w; the staging directory %s is kept because processes may still use it", err, staging)
		}
		return "", nil, "", errors.Join(err, os.RemoveAll(staging))
	}
	// The generator's processes worked on their own copies of the files, so
	// whatever its Close reports, nothing of it uses the staging directory.
	// It is closed and the context checked before publishing, so a project
	// appears only when generation is fully over and Init was not canceled.
	genClosed = true
	if err := errors.Join(gen.Close(), ctx.Err()); err != nil {
		return "", nil, "", errors.Join(err, os.RemoveAll(logs), os.RemoveAll(staging))
	}
	if commitRepo {
		if err := phase("Committing the starter project"); err != nil {
			return "", nil, "", errors.Join(err, os.RemoveAll(logs), os.RemoveAll(staging))
		}
		commit, err = commitScaffold(ctx, staging, logs, run)
		if err != nil {
			var stuck *stuckError
			if errors.As(err, &stuck) {
				return "", nil, "", fmt.Errorf("%w; the staging directory %s is kept because processes may still use it", err, staging)
			}
			return "", nil, "", errors.Join(err, os.RemoveAll(staging))
		}
	}
	// Every step succeeded, so the logs are no longer needed. They are removed
	// before publishing so that the exclusive rename is the last thing that can
	// fail. A successful publication cannot be reported as a failed init.
	if err := os.RemoveAll(logs); err != nil {
		return "", nil, "", errors.Join(fmt.Errorf("remove command logs: %w", err), os.RemoveAll(staging))
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return "", nil, "", errors.Join(fmt.Errorf("set project permissions: %w", err), os.RemoveAll(staging))
	}
	return d.Name, stage, commit, nil
}

// newData validates o and returns the template data, with the Go, Goa,
// Goa-AI, Model and Story versions read from Highbay's own go.mod.
func newData(o Options) (data, error) {
	layout, err := LayoutForModule(o.Module)
	if err != nil {
		return data{}, fmt.Errorf("-module %w", err)
	}
	if !ValidVersion(o.HighbayVersion) {
		return data{}, fmt.Errorf("Highbay version %q is not an exact module version such as v0.0.0-20261125231720-7e4be2233e61", o.HighbayVersion)
	}
	mod, err := modfile.Parse("go.mod", []byte(highbay.GoMod()), nil)
	if err != nil {
		return data{}, fmt.Errorf("parse Highbay's go.mod: %w", err)
	}
	d := data{Name: layout.Service, Module: o.Module, HighbayVersion: o.HighbayVersion, GoVersion: mod.Go.Version}
	for _, req := range []struct {
		path string
		dst  *string
	}{
		{"goa.design/goa/v3", &d.GoaVersion},
		{"goa.design/goa-ai", &d.GoaAIVersion},
		{"goa.design/model", &d.ModelVersion},
		{storyModule, &d.StoryVersion},
	} {
		for _, r := range mod.Require {
			if r.Mod.Path == req.path {
				*req.dst = r.Mod.Version
			}
		}
		if *req.dst == "" {
			return data{}, fmt.Errorf("Highbay's go.mod does not require %s", req.path)
		}
	}
	return d, nil
}

// build renders the design, resolves dependencies, generates code, then vets
// and tests each of the two staged modules. The Studio evaluator compiles
// against the adjacent system's generated contract. The legacy example still
// supplies a standalone evaluator design and Story table.
func build(
	ctx context.Context, root, logs string, d data, v variant, run Runner, gen Generator,
	phase func(string) error, omitReadme bool,
) error {
	for _, m := range []moduleStep{
		{dir: ".", templates: v.templates + "/candidate", label: "service"},
		{dir: SuiteDir, templates: v.templates + "/eval", label: "test module"},
	} {
		dir := filepath.Join(root, m.dir)
		isSuite := m.dir == SuiteDir
		designFiles, err := render(dir, m.templates, d, func(p string) bool {
			// The overview also specifies a service named index.
			return isDesignFile(p) && (d.Name != "index" || p != "docs/design/_name_.md.tmpl")
		})
		if err != nil {
			return err
		}
		// The design documents belong to the authored system. Only Go
		// sources and manifests are inputs to standalone code generation.
		designFiles = slices.DeleteFunc(designFiles, func(name string) bool {
			return strings.HasSuffix(name, ".md")
		})
		if isSuite && !v.studio {
			if err := writeStoryTests(dir, v.story); err != nil {
				return err
			}
			designFiles = append(designFiles, designeval.StoryTestsPath)
		}
		steps := [][]string{{"go", "mod", "tidy"}}
		if isSuite || v.studio {
			// Pinning Highbay first may raise Goa or Goa-AI to what this Highbay
			// version requires, so generation runs once with the final
			// versions.
			steps = append(steps, []string{"go", "get", highbayModule + "@" + d.HighbayVersion})
		}
		if err := phase("Resolving the " + m.label + "'s Go modules"); err != nil {
			return err
		}
		if err := runAll(ctx, dir, m.dir, logs, steps, run); err != nil {
			return err
		}
		inputs := designFiles
		if isSuite {
			acceptance, err := render(dir, m.templates, d, isAcceptanceFile)
			if err != nil {
				return err
			}
			inputs = append(inputs, acceptance...)
		}
		if err := phase("Generating the " + m.label + "'s code"); err != nil {
			return err
		}
		compile := gen.Generate
		if isSuite && v.studio {
			compile = func(ctx context.Context, files map[string]string) (_ map[string][]byte, retErr error) {
				parent, err := os.OpenRoot(root)
				if err != nil {
					return nil, err
				}
				defer func() { retErr = errors.Join(retErr, parent.Close()) }()
				suite, err := parent.OpenRoot(SuiteDir)
				if err != nil {
					return nil, err
				}
				defer func() { retErr = errors.Join(retErr, suite.Close()) }()
				return gen.GenerateSystemSuite(ctx, parent, suite, files, d.Module)
			}
		}
		if err := generate(ctx, dir, m.dir, inputs, compile); err != nil {
			return err
		}
		switch {
		case !v.studio:
			pkg, err := generatedServicePackage(dir)
			if err != nil {
				return err
			}
			if isSuite && pkg != d.Pkg {
				return fmt.Errorf("the test module's generated service package %q is not the service module's %q, "+
					"which its acceptance package was written with", pkg, d.Pkg)
			}
			d.Pkg = pkg
		case !isSuite:
			file := filepath.Join(dir, "services", d.Name, "dependencies_gen.go")
			dependencies, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.PackageClauseOnly)
			if err != nil {
				return fmt.Errorf("read generated implementation package for %s: %w", d.Name, err)
			}
			d.Pkg = dependencies.Name.Name
		}
		written := func(p string) bool {
			return !isDesignFile(p) && !(isSuite && isAcceptanceFile(p)) &&
				!(omitReadme && m.dir == "." && p == "README.md.tmpl")
		}
		if _, err := render(dir, m.templates, d, written); err != nil {
			return err
		}
		steps = [][]string{{"go", "mod", "tidy"}, {"go", "vet", "./..."}, {"go", "test", "./..."}}
		if err := phase("Building and testing the " + m.label); err != nil {
			return err
		}
		if err := runAll(ctx, dir, m.dir, logs, steps, run); err != nil {
			return err
		}
	}
	return nil
}

// commitScaffold initializes a Git repository in staging, commits all
// generated starter files as "Initial scaffold", and returns the verified
// commit ID of HEAD. Explicit -c overrides neutralize hooks, fsmonitor,
// templates, worktree redirection, and attribute/CRLF filters even when set
// via GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM, GIT_CONFIG_COUNT, or
// GIT_CONFIG_PARAMETERS, while preserving the operator's author/committer
// identity and commit signing configuration.
func commitScaffold(ctx context.Context, staging, logs string, run Runner) (string, error) {
	gitFlags := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.worktree=",
		"-c", "init.templateDir=",
		"-c", "core.attributesFile=/dev/null",
		"-c", "core.autocrlf=false",
		"-c", "core.safecrlf=false",
	}
	repoFlags := append(slices.Clone(gitFlags), "--git-dir=.git", "--work-tree=.")
	steps := [][]string{
		append(append([]string{"git"}, gitFlags...), "init", "--template="),
		append(append([]string{"git"}, repoFlags...), "add", "-A"),
		append(append([]string{"git"}, repoFlags...), "commit", "--no-verify", "-m", "Initial scaffold"),
	}
	if err := runAll(ctx, staging, ".", logs, steps, run); err != nil {
		return "", err
	}
	revArgs := append(append([]string{"git"}, repoFlags...), "rev-parse", "--verify", "HEAD^{commit}")
	log, err := newLogPath(logs, ".", revArgs)
	if err != nil {
		return "", err
	}
	if err := run(ctx, staging, log, revArgs...); err != nil {
		step := &StepError{Args: revArgs, Summary: "git rev-parse", Module: ".", Log: log, Err: err}
		var stuck *stuckError
		if errors.As(err, &stuck) {
			return "", step
		}
		tail, tailErr := readTail(log)
		step.Tail = tail
		return "", errors.Join(step, tailErr)
	}
	out, err := os.ReadFile(log)
	if err != nil {
		return "", fmt.Errorf("read git rev-parse output: %w", err)
	}
	commit := strings.TrimSpace(string(out))
	if !commitHexPattern.MatchString(commit) {
		return "", &StepError{
			Args:    revArgs,
			Summary: "git rev-parse",
			Module:  ".",
			Log:     log,
			Tail:    commit,
			Err:     fmt.Errorf("git rev-parse returned %q, want a 40- or 64-character lowercase hex commit ID", commit),
		}
	}
	return commit, nil
}

// commandEnv returns os.Environ() without the variables that would make git
// act on another repository, work tree, index, object store or reference
// store (gitenv.WithoutRedirects) and with isolated Go/Git non-interactive
// settings appended, while preserving the operator's Git identity and commit
// signing configuration. Beyond the redirects it drops GIT_TEMPLATE_DIR as a
// second guard: the first commit's git init already passes --template=, which
// ignores an inherited template folder. It also drops the five variables it
// sets again below, so each holds only its isolated value.
func commandEnv(logDir string) []string {
	env := gitenv.WithoutRedirects(os.Environ(),
		"GIT_TEMPLATE_DIR",
		"GIT_ATTR_NOSYSTEM", "GIT_TERMINAL_PROMPT", "GOWORK", "TMPDIR", "GOTMPDIR",
	)
	return append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ATTR_NOSYSTEM=1",
		"GOWORK=off",
		"TMPDIR="+logDir,
		"GOTMPDIR="+logDir,
	)
}

// runAll runs each command in dir in order, each logging to its own new file
// in logs, and stops at the first failure.
func runAll(ctx context.Context, dir, moduleDir, logs string, steps [][]string, run Runner) error {
	for _, args := range steps {
		log, err := newLogPath(logs, moduleDir, args)
		if err != nil {
			return err
		}
		if err := run(ctx, dir, log, args...); err != nil {
			step := &StepError{Args: args, Summary: stepSummary(args), Module: moduleDir, Log: log, Err: err}
			var stuck *stuckError
			if errors.As(err, &stuck) {
				// Processes may still be writing the log, so it is not read.
				return step
			}
			tail, tailErr := readTail(log)
			step.Tail = tail
			return errors.Join(step, tailErr)
		}
	}
	return nil
}

// writeStoryTests writes the Story table of the test module in dir, rendered
// from the variant's story with the package its rendered design files declare,
// before the module is tidied and generated, so both see it. dir is a new,
// unpublished module, so there is nothing to replace.
func writeStoryTests(dir string, story []designeval.StorySummary) error {
	table, _, err := designeval.StoryTests(os.DirFS(dir), story)
	if err != nil {
		return fmt.Errorf("render the test module's Story table: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(designeval.StoryTestsPath)), table, 0o644); err != nil {
		return fmt.Errorf("write the test module's Story table: %w", err)
	}
	return nil
}

// generate runs gen on the module in dir, whose files are exactly
// inputs (go.mod and design/, as rendered and then resolved, and the test
// module's acceptance package) plus the go.sum the resolution wrote, and
// writes the generated files into dir.
// The same publisher serves init, standalone generation and the project
// server, so a newly generated starter can be regenerated byte for byte.
func generate(
	ctx context.Context, dir, moduleDir string, inputs []string,
	compile func(context.Context, map[string]string) (map[string][]byte, error),
) error {
	files := map[string]string{}
	for _, name := range append(slices.Clone(inputs), "go.sum") {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return fmt.Errorf("generate code for module %s: %w", moduleDir, err)
		}
		files[name] = string(b)
	}
	generated, err := compile(ctx, files)
	if err != nil {
		return fmt.Errorf("generate code for module %s: %w", moduleDir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("generate code for module %s: %w", moduleDir, err)
	}
	result, publishErr := genpublish.Publish(ctx, root, generated)
	if err := errors.Join(publishErr, root.Close()); err != nil {
		return fmt.Errorf("generate code for module %s: %w", moduleDir, err)
	}
	if len(result.Warnings) > 0 {
		return fmt.Errorf("generate code for module %s: %s", moduleDir, strings.Join(result.Warnings, "; "))
	}
	return nil
}

// newLogPath returns a new, unused file path in logs for one command, named
// after its module and the command's verb, such as eval-get-123.log.
func newLogPath(logs, moduleDir string, args []string) (string, error) {
	module := moduleDir
	if module == "." {
		module = "root"
	}
	f, err := os.CreateTemp(logs, module+"-"+stepVerb(args)+"-*.log")
	if err != nil {
		return "", fmt.Errorf("create command log: %w", err)
	}
	return f.Name(), errors.Join(f.Close(), os.Remove(f.Name()))
}

// stepSummary returns a caller-safe command summary for args without internal
// git override flags, such as "go mod tidy" or "git commit".
func stepSummary(args []string) string {
	if len(args) > 0 && args[0] == "git" {
		return "git " + stepVerb(args)
	}
	return strings.Join(args, " ")
}

// stepVerb returns the subcommand verb (such as "mod", "vet", "init", or
// "commit") used to name a command's log file.
func stepVerb(args []string) string {
	for i := 1; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "-") {
			continue
		}
		return args[i]
	}
	if len(args) > 1 {
		return args[1]
	}
	return "cmd"
}

// generatedServicePackage returns the package Goa generated for the
// project's only service: the one directory under gen/ holding service.go.
// Goa owns that name, so the templates import it instead of predicting it.
func generatedServicePackage(dir string) (string, error) {
	// dir is opened as a file system so characters such as [ in the user's
	// path are not read as pattern syntax; the only wildcard is Goa's.
	matches, err := fs.Glob(os.DirFS(dir), "gen/*/service.go")
	if err != nil {
		return "", err
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("the generator produced %d service packages under %s, want exactly 1", len(matches), filepath.Join(dir, "gen"))
	}
	return path.Base(path.Dir(matches[0])), nil
}

// isDesignFile reports whether a template provides module or authored design
// inputs the generator needs before it can produce the service commands.
func isDesignFile(p string) bool {
	return p == "go.mod.tmpl" || designeval.IsAuthoredDesignPath(strings.TrimSuffix(p, ".tmpl"))
}

// isAcceptanceFile reports whether a template path belongs to the test
// module's acceptance package, which is written before the test module's
// generation.
func isAcceptanceFile(p string) bool {
	return strings.HasPrefix(p, designeval.AcceptancePackage+"/")
}

// render writes every template under root in templatesFS for which keep
// reports true into dir, with "_name_" in paths replaced by the service name,
// and returns the slash-separated paths it wrote, relative to dir.
func render(dir, root string, d data, keep func(string) bool) ([]string, error) {
	var written []string
	err := fs.WalkDir(templatesFS, root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, root+"/")
		if !keep(rel) {
			return nil
		}
		raw, err := templatesFS.ReadFile(p)
		if err != nil {
			return err
		}
		t, err := template.New(rel).Delims("[[", "]]").Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return fmt.Errorf("parse template %s: %w", rel, err)
		}
		var b bytes.Buffer
		if err := t.Execute(&b, d); err != nil {
			return fmt.Errorf("render template %s: %w", rel, err)
		}
		out := strings.ReplaceAll(strings.TrimSuffix(rel, ".tmpl"), "_name_", d.Name)
		content := b.Bytes()
		if strings.HasSuffix(out, ".go") {
			// Import order depends on the service name, so the rendered
			// source is formatted rather than the template.
			if content, err = format.Source(content); err != nil {
				return fmt.Errorf("format %s: %w", out, err)
			}
		}
		if out == "gitignore" {
			out = ".gitignore"
		}
		dst := filepath.Join(dir, filepath.FromSlash(out))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		written = append(written, out)
		return os.WriteFile(dst, content, 0o644)
	})
	return written, err
}

// readTail returns at most the last maxTail bytes of the file at path, which
// its command has finished writing.
func readTail(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read command log: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read command log: %w", err)
	}
	prefix := ""
	if info.Size() > maxTail {
		if _, err := f.Seek(-maxTail, io.SeekEnd); err != nil {
			return "", fmt.Errorf("read command log: %w", err)
		}
		prefix = "...\n"
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", fmt.Errorf("read command log: %w", err)
	}
	return prefix + string(b), nil
}

// moduleHighbayVersion returns the canonical github.com/goadesign/highbay version
// from m, honoring a version replacement of github.com/goadesign/highbay and
// returning empty for local directory or foreign-module replacements.
func moduleHighbayVersion(m *debug.Module) string {
	if m == nil {
		return ""
	}
	if m.Replace != nil {
		if m.Replace.Path == highbayModule && ValidVersion(m.Replace.Version) {
			return m.Replace.Version
		}
		return ""
	}
	if ValidVersion(m.Version) {
		return m.Version
	}
	return ""
}
