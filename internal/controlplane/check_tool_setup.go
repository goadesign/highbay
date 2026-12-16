// This file reads existing package declarations as evidence for test commands.
// A declaration alone never authorizes preparing an executable.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
	"go.yaml.in/yaml/v3"
	"mvdan.cc/sh/v3/syntax"
)

// checkToolSource locates a package declaration in the accepted source tree.
type checkToolSource struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// checkSetupWorkflow reads only the shell steps declared in a CI workflow.
type checkSetupWorkflow struct {
	Jobs map[string]struct {
		Steps []struct{ Run yaml.Node }
	}
}

// checkSetupFile identifies readable sources of package declarations. Files
// under vendored packages and test fixtures do not configure the check.
func checkSetupFile(name string) bool {
	if !checkMakefile(name) && !strings.HasSuffix(name, ".sh") && !checkWorkflowFile(name) {
		return false
	}
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if base := path.Base(dir); base == "vendor" || base == "testdata" {
			return false
		}
	}
	return true
}

// checkWorkflowFile recognizes tracked GitHub Actions workflow definitions.
func checkWorkflowFile(name string) bool {
	dir := path.Dir(name)
	return (dir == ".github/workflows" || strings.HasSuffix(dir, "/.github/workflows")) &&
		slices.Contains([]string{".yml", ".yaml"}, path.Ext(name))
}

// checkMakefile recognizes the conventional Make filenames and includes.
func checkMakefile(name string) bool {
	return slices.Contains([]string{"Makefile", "makefile", "GNUmakefile"}, path.Base(name)) || path.Ext(name) == ".mk"
}

// collectCheckSetupPackages adds literal apt package declarations from one
// source file. Setup recipes are read as text and never executed or expanded.
func collectCheckSetupPackages(packages map[string]checkToolSource, file string, source []byte) {
	if !bytes.Contains(source, []byte("apt")) {
		return
	}
	switch {
	case checkWorkflowFile(file):
		var workflow checkSetupWorkflow
		if err := yaml.Unmarshal(source, &workflow); err != nil {
			return
		}
		for _, name := range slices.Sorted(maps.Keys(workflow.Jobs)) {
			for _, step := range workflow.Jobs[name].Steps {
				if step.Run.Kind == yaml.ScalarNode {
					readCheckSetupCommands(packages, file, step.Run.Value, step.Run.Line)
				}
			}
		}
	case checkMakefile(file):
		var recipes strings.Builder
		for line := range strings.SplitSeq(string(source), "\n") {
			if recipe, ok := strings.CutPrefix(line, "\t"); ok {
				recipes.WriteString(strings.TrimLeft(recipe, "@+-"))
			}
			recipes.WriteByte('\n')
		}
		readCheckSetupCommands(packages, file, recipes.String(), 0)
	default:
		readCheckSetupCommands(packages, file, string(source), 0)
	}
}

// committedCheckToolSetup reads regular setup files from the accepted Git
// tree outside a nested module. Only the derived declarations go to the
// check helper. It never grants the container an additional source path.
func committedCheckToolSetup(
	ctx context.Context, repo, prefix string, commits ...string,
) (_ map[string]checkToolSource, retErr error) {
	prefix = cleanPrefixDir(prefix)
	if prefix == "." {
		return nil, nil
	}
	packages := make(map[string]checkToolSource)
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, blobs.Close()) }()
	for _, commit := range commits {
		out, err := runGitRead(ctx, repo, "ls-tree", "-r", "-z", commit, "--",
			"Makefile", "makefile", "GNUmakefile", ".github/workflows", "scripts", "ci", "hack", "setup.sh", "setup-test.sh")
		if err != nil {
			return nil, fmt.Errorf("list committed test setup: %w", err)
		}
		entries, err := parseCommittedTreeEntries(out, "")
		if err != nil {
			return nil, err
		}
		for _, file := range slices.Sorted(maps.Keys(entries)) {
			entry := entries[file]
			if !entry.regular() || strings.HasPrefix(file, prefix+"/") || !checkSetupFile(file) {
				continue
			}
			data, err := readGitBlobByID(blobs, entry.oid)
			if err != nil {
				return nil, fmt.Errorf("read committed test setup %q: %w", file, err)
			}
			collectCheckSetupPackages(packages, file, data)
		}
	}
	return packages, nil
}

// readCheckSetupCommands identifies literal package names supplied to apt
// install commands. The shell parser does not evaluate expressions or steps.
func readCheckSetupCommands(packages map[string]checkToolSource, file, source string, line int) {
	parsed, err := syntax.NewParser().Parse(strings.NewReader(source), file)
	if err != nil {
		return
	}
	syntax.Walk(parsed, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Assigns) != 0 || len(call.Args) == 0 {
			return true
		}
		args := call.Args
		if args[0].Lit() == "sudo" {
			args = args[1:]
		}
		if len(args) < 3 || !slices.Contains([]string{"apt", "apt-get"}, args[0].Lit()) || args[1].Lit() != "install" {
			return false
		}
		origin := checkToolSource{File: file, Line: line}
		if origin.Line == 0 {
			origin.Line = int(args[0].Pos().Line())
		}
		var names []string
		for _, arg := range args[2:] {
			name := arg.Lit()
			switch name {
			case "-y", "--yes", "--no-install-recommends", "-q", "-qq", "--quiet":
				continue
			}
			if !checkCommandName(name) {
				return false
			}
			names = append(names, name)
		}
		for _, name := range names {
			if _, ok := packages[name]; !ok {
				packages[name] = origin
			}
		}
		return false
	})
}
