// This file opens committed source for a failure recorded by the starting check.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
)

// baselineSourceTree keeps the repository and module prefix used for the
// original export. A retired baseline keeps its commit and module here once
// Discover replaces its verdict.
type baselineSourceTree struct {
	// Repo holds the absolute path from which Highbay exported the commit.
	Repo string `json:"repo"`
	// Prefix names the module inside the repository. A root module uses ".".
	Prefix string `json:"prefix"`
	// Commit identifies the checked revision after the verdict is replaced.
	Commit string `json:"commit,omitempty"`
	// Module identifies packages in that revision after the verdict is replaced.
	Module string `json:"module,omitempty"`
}

// baselineSourceFile belongs to the original check alongside its saved output.
const baselineSourceFile = "baseline-source.json"

// GetBaselineTestSource verifies the owner and the selected failed test
// before reading any source. A path supplied by the caller cannot select a blob.
func (c *ControlPlane) GetBaselineTestSource(
	ctx context.Context, p *genhighbay.GetBaselineTestSourcePayload,
) (*genhighbay.BaselineTestSource, error) {
	if err := c.requireBaselineEvidenceOwner(ctx); err != nil {
		return nil, err
	}
	check, err := c.baselineForEvidence(p.OpID)
	if err != nil {
		return nil, err
	}
	failure, err := c.findBaselineFailure(p.OpID, p.Package, p.Test)
	if err != nil {
		return nil, err
	}

	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_baseline_test_source")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	files, err := c.readBaselineSource(work, p.OpID, check, failure)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read starting test source")
		return nil, genhighbay.MakeUnavailable(errors.New("the checked commit could not be read; return to the saved output"))
	}
	current, err := c.baselineForEvidence(p.OpID)
	if err != nil {
		return nil, err
	}
	if current.Commit != check.Commit {
		return nil, genhighbay.MakeNotFound(errors.New("the selected starting check is no longer available"))
	}
	return &genhighbay.BaselineTestSource{Commit: check.Commit, Files: files}, nil
}

// findBaselineFailure accepts only an exact, unique named failure saved for the operation.
func (c *ControlPlane) findBaselineFailure(opID, pkg, test string) (baselineTestFailure, error) {
	missing := genhighbay.MakeNotFound(errors.New("the starting check has no recorded failure for this test"))
	if c.checkWorkDir == "" || !opIDPattern.MatchString(opID) {
		return baselineTestFailure{}, missing
	}
	record, err := readBaselineTestFailures(filepath.Join(c.checkWorkDir, opID))
	if errors.Is(err, os.ErrNotExist) {
		return baselineTestFailure{}, missing
	}
	if err != nil {
		return baselineTestFailure{}, err
	}
	var match baselineTestFailure
	for _, failure := range record.Failures {
		if failure.Package == pkg && failure.Test == test {
			if match.Test != "" {
				return baselineTestFailure{}, missing
			}
			match = failure
		}
	}
	if match.Test == "" {
		return baselineTestFailure{}, missing
	}
	return match, nil
}

// saveBaselineFailureSource records the exact export for a failed baseline or
// an incomplete baseline that retained named failures. Only the saved
// verdict decides what the owner can do next.
func (c *ControlPlane) saveBaselineFailureSource(opID, repo, prefix, state string) error {
	dir := filepath.Join(c.checkWorkDir, opID)
	switch state {
	case "tests_failed":
	case "interrupted", "setup_failed":
		record, err := readBaselineTestFailures(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || len(record.Failures) == 0 {
			return err
		}
	default:
		return nil
	}
	return saveBaselineSource(dir, repo, prefix)
}

// saveBaselineSource stores the export's repository and module path.
func saveBaselineSource(dir, repo, prefix string) error {
	if prefix == "" {
		prefix = "."
	}
	raw, err := json.Marshal(baselineSourceTree{Repo: repo, Prefix: prefix})
	if err != nil {
		return err
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	_, err = writeAtomic(int(f.Fd()), baselineSourceFile, raw, true)
	return errors.Join(err, f.Close())
}

// retainBaselineEvidence records the known failed operation's identity in its
// existing evidence directory. A list can survive without committed source.
func (c *ControlPlane) retainBaselineEvidence(check *genhighbay.BaselineCheck) (retErr error) {
	if !opIDPattern.MatchString(check.OpID) || !commitIDPattern.MatchString(string(check.Commit)) || check.ModulePath == "" {
		return errors.New("the failed baseline has no valid operation identity")
	}
	fd, err := openDirNoFollow(c.checkWorkDir, check.OpID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	raw, found, err := readAtNoFollow(fd, baselineSourceFile)
	if err != nil {
		return err
	}
	tree := baselineSourceTree{}
	if found {
		if err := decodeObject(raw, &tree); err != nil {
			return err
		}
		if !c.registeredBaselineSource(tree) {
			return errors.New("the earlier baseline source does not belong to this project")
		}
		if tree.Commit != "" || tree.Module != "" {
			if tree.Commit != string(check.Commit) || tree.Module != check.ModulePath {
				return errors.New("the earlier baseline evidence belongs to another check")
			}
			return nil
		}
	}
	tree.Commit, tree.Module = string(check.Commit), check.ModulePath
	raw, err = json.Marshal(tree)
	if err != nil {
		return err
	}
	_, err = writeAtomic(fd, baselineSourceFile, raw, !found)
	return err
}

// registeredBaselineSource keeps a retired baseline in the project's
// registered Git repository and selected module.
func (c *ControlPlane) registeredBaselineSource(tree baselineSourceTree) bool {
	return (tree.Repo == "" && tree.Prefix == "") ||
		(fs.ValidPath(tree.Prefix) && !strings.ContainsRune(tree.Prefix, 0) && slices.Contains(c.protectedDirs, tree.Repo) &&
			filepath.Join(tree.Repo, filepath.FromSlash(tree.Prefix)) == c.initialWorkspaceRoot)
}

// readBaselineSource opens files only from the export recorded by the
// check. Historical checks can retain their logs without this record.
func (c *ControlPlane) readBaselineSource(
	ctx context.Context, opID string, check baselineEvidenceTarget, failure baselineTestFailure,
) ([]*genhighbay.BaselineTestSourceFile, error) {
	raw, err := records.ReadRegularFile(filepath.Join(c.checkWorkDir, opID, baselineSourceFile))
	if errors.Is(err, os.ErrNotExist) {
		return []*genhighbay.BaselineTestSourceFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	var tree baselineSourceTree
	if err := decodeObject(raw, &tree); err != nil {
		return nil, err
	}
	if tree.Commit != "" || tree.Module != "" {
		if tree.Commit != string(check.Commit) || tree.Module != check.ModulePath || !c.registeredBaselineSource(tree) {
			return nil, errors.New("the earlier baseline source does not match this project and check")
		}
		if tree.Repo == "" {
			return []*genhighbay.BaselineTestSourceFile{}, nil
		}
	}
	tree.Commit = string(check.Commit)
	if !filepath.IsAbs(tree.Repo) || !fs.ValidPath(tree.Prefix) || strings.ContainsRune(tree.Prefix, 0) {
		return nil, errors.New("the starting check's source record has an invalid repository or module path")
	}
	return tree.failedTestFiles(ctx, check.ModulePath, failure)
}

// failedTestFiles groups the two locations by committed file. When both
// share a line, the response identifies both with one mark.
func (tree baselineSourceTree) failedTestFiles(
	ctx context.Context, module string, failure baselineTestFailure,
) ([]*genhighbay.BaselineTestSourceFile, error) {
	decl, err := tree.testDeclaration(ctx, module, failure)
	if err != nil {
		return nil, err
	}
	files := []*genhighbay.BaselineTestSourceFile{}
	if site := failure.Reported; site != nil && site.Line > 0 {
		var text string
		if decl != nil && decl.Path == site.Path {
			text = decl.Text
		} else {
			text, err = tree.readText(ctx, site.Path)
			if err != nil {
				return nil, err
			}
		}
		if site.Line <= physicalSourceLineCount(text) {
			mark := &genhighbay.BaselineSourceLocation{Line: site.Line, Kind: "reported_failure"}
			if decl != nil && decl.Path == site.Path {
				if mark.Line == decl.Locations[0].Line {
					decl.Locations[0].Kind = "both"
				} else {
					decl.Locations = append([]*genhighbay.BaselineSourceLocation{mark}, decl.Locations...)
				}
			} else {
				files = append(files, &genhighbay.BaselineTestSourceFile{
					Path: site.Path, Text: text, Locations: []*genhighbay.BaselineSourceLocation{mark},
				})
			}
		}
	}
	if decl != nil {
		files = append(files, decl)
	}
	return files, nil
}

// testDeclaration considers only direct test files in the checked package.
// Build alternatives with more than one matching declaration are ambiguous.
func (tree baselineSourceTree) testDeclaration(
	ctx context.Context, module string, failure baselineTestFailure,
) (*genhighbay.BaselineTestSourceFile, error) {
	dir := "."
	if module == "" {
		return nil, nil
	}
	if failure.Package != module {
		rel, ok := strings.CutPrefix(failure.Package, module+"/")
		if !ok || rel == "." || !fs.ValidPath(rel) || strings.ContainsRune(rel, 0) {
			return nil, nil
		}
		dir = rel
	}
	for parent := dir; parent != "."; parent = path.Dir(parent) {
		_, nested, err := readCommittedLeaf(ctx, tree.Repo, tree.Commit, path.Join(tree.Prefix, parent, "go.mod"))
		if err != nil || nested {
			return nil, err
		}
	}
	revision := tree.Commit
	if pkgDir := path.Join(tree.Prefix, dir); pkgDir != "." {
		leaf, found, err := readCommittedLeaf(ctx, tree.Repo, tree.Commit, pkgDir)
		if err != nil || !found || leaf.mode != "040000" {
			return nil, err
		}
		revision = leaf.oid
	}
	raw, err := runGitRead(ctx, tree.Repo, "ls-tree", "-z", "--full-tree", revision)
	if errors.Is(err, errGitReadOutputLimit) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := parseCommittedTreeEntries(raw, "")
	if err != nil {
		return nil, err
	}
	name, _, _ := strings.Cut(failure.Test, "/")
	var declaration *genhighbay.BaselineTestSourceFile
	for file, entry := range entries {
		if !entry.regular() || !strings.HasSuffix(file, "_test.go") ||
			strings.HasPrefix(file, ".") || strings.HasPrefix(file, "_") {
			continue
		}
		modulePath := path.Join(dir, file)
		text, err := tree.readText(ctx, modulePath)
		if err != nil || text == "" {
			return nil, err
		}
		lines, parsed := testDeclarationLines(modulePath, text, name)
		if !parsed || len(lines) > 1 || len(lines) == 1 && declaration != nil {
			return nil, nil
		}
		if len(lines) == 1 {
			declaration = &genhighbay.BaselineTestSourceFile{
				Path: modulePath, Text: text,
				Locations: []*genhighbay.BaselineSourceLocation{{Line: lines[0], Kind: "test_declaration"}},
			}
		}
	}
	return declaration, nil
}

// readText checks the exact regular leaf and its size before reading a blob.
func (tree baselineSourceTree) readText(ctx context.Context, file string) (string, error) {
	if file == "." || !fs.ValidPath(file) || strings.ContainsRune(file, 0) {
		return "", nil
	}
	leaf, found, err := readCommittedLeaf(ctx, tree.Repo, tree.Commit, path.Join(tree.Prefix, file))
	if err != nil || !found || !leaf.regular() {
		return "", err
	}
	raw, _, err := readCommittedText(ctx, tree.Repo, leaf, gitReadMaxOutput)
	return string(raw), err
}

// testDeclarationLines locates top-level declarations of the outer test. A
// line directive must never change the physical line that the viewer marks.
func testDeclarationLines(file, text, name string) ([]int, bool) {
	positions := token.NewFileSet()
	source, err := parser.ParseFile(positions, file, text, parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}
	var lines []int
	for _, decl := range source.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			lines = append(lines, positions.PositionFor(fn.Pos(), false).Line)
		}
	}
	return lines, true
}

// physicalSourceLineCount counts the lines that can be marked in the viewer.
func physicalSourceLineCount(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		lines++
	}
	return lines
}
