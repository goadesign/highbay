package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/goadesign/highbay/internal/buildversion"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/shquote"
)

// initNextSteps is what `highbay init` prints after creating a project; the
// verbs are the shell-quoted project directory, the service name, the
// sentence saying what was created (initCreatedBlank or initCreatedExample,
// which take the service name) and the entries the first commit stages
// (scaffold.FirstCommitPaths: fixed names that need no shell quoting). The
// commands end at `highbay`, which starts the project's server and opens its
// views page; the operator tools come after them.
const initNextSteps = `%[3]s

Next, make the first commit and start Highbay in the project:
  cd %[1]s
  git init
  git add %[4]s
  git commit -m "Start %[2]s from highbay init"
  highbay

highbay starts the project's server and opens the project in your browser,
where you agree to designs and approve merges.

README.md in the project explains each change's steps. Run
check_project before committing, then check the clean committed slice again.
Highbay starts Studio verification after every service slice passes its checks
and the tests are ready. Builders read get_builder_assignment without arguments
and follow the next actions. Coding agents read the architecture
and evaluator guide at highbay://golden-path. Tool inputs and results:
https://github.com/goadesign/highbay/blob/main/docs/REFERENCE.md#mcp-tools

After the project has a verification suite, highbay verify and highbay
approve can check a commit outside the server.
`

const (
	// initCreatedBlank says what `highbay init` created by default.
	initCreatedBlank = "Created %s with a system design, diagram, and empty Story. The first change adds its services and tests."
	// initCreatedExample says what `highbay init -example` created.
	initCreatedExample = "Created the %s service as Highbay's worked example: a price-answering service with a helper agent, its Story (design/stories/prices.go) and its evaluator suite (eval/)."
)

// init creates a starter project with scaffold.Init and prints the commands
// that commit it and start Highbay in it. The project is blank unless -example
// asks for the worked example. The example pins the binary's Highbay version
// or the exact version named by -highbay-version. The project server selects
// the default project's test module version when its first draft opens.
// SIGINT and SIGTERM cancel it, leaving -dir unchanged.
func (runtime projectRuntime) init(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory to create; it must not exist (required)")
	modulePath := fs.String("module", "", "Go module path of the new project, such as example.com/shop (required)")
	version := fs.String("highbay-version", "", "exact github.com/goadesign/highbay version for the worked example (default: this binary's module version or its build stamp)")
	yes := fs.Bool("yes", false, "Install missing pinned build tools if the starter requires them")
	example := fs.Bool("example", false, "create Highbay's worked example, a price-answering service with a helper agent, instead of a blank project")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if *dir == "" || *modulePath == "" {
		return errors.New("init requires -dir and -module")
	}
	versionSet := false
	fs.Visit(func(option *flag.Flag) {
		if option.Name == "highbay-version" {
			versionSet = true
		}
	})
	if versionSet && !*example {
		return errors.New("-highbay-version applies only with -example. A new project starts without eval/; " +
			"the Highbay server chooses the Highbay version when it prepares eval/ for your first draft.")
	}
	binaryVersion := buildversion.GenerationVersion()
	if *example && *version == "" {
		*version = binaryVersion
		if *version == "" {
			return fmt.Errorf("this Highbay binary has no exact published module version for generation. "+
				"Pass -highbay-version with the version to use. %s", buildversion.GenerationVersionHelp)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	target, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	workDir, err := runtime.localInitWorkDir(filepath.Dir(target))
	if err != nil {
		return err
	}
	ev, err := runtime.newLocalEvaluator(filepath.Dir(target))
	if err != nil {
		return err
	}
	ev.SetProtobufResolver(runtime.protobufResolver(*yes, stdout, filepath.Dir(target)))
	name, err := scaffold.Init(ctx, scaffold.Options{
		Dir: target, Module: *modulePath, HighbayVersion: *version, WorkDir: workDir, Example: *example,
	}, scaffold.RunCommand, ev)
	if err != nil {
		return err
	}
	created := fmt.Sprintf(initCreatedBlank, name)
	if *example {
		created = fmt.Sprintf(initCreatedExample, name)
	} else if binaryVersion == "" {
		created += "\n\nNote: this Highbay binary has no published version stamp. " +
			"The starter project was created, but opening your first draft requires a stamped Highbay server " +
			"(or a published release) so Highbay can prepare eval/. " + buildversion.GenerationVersionHelp
	}
	staged := strings.Join(scaffold.FirstCommitPaths(*example), " ")
	_, err = fmt.Fprintf(stdout, initNextSteps, shquote.Quote(*dir), name, created, staged)
	return err
}

// runVersion prints the module version this highbay binary was built from to
// stdout. It accepts -h/--help through its FlagSet and rejects positional
// arguments.
func runVersion(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	v := buildVersion()
	if v == "" {
		v = "(devel)"
	}
	_, err := fmt.Fprintln(stdout, v)
	return err
}

// buildVersion returns the module version this binary was built from, such
// as a pseudo-version stamped from a clean checkout, or "(devel)".
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return info.Main.Version
}
