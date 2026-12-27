// This file proves when an authored edit only links an existing Decision to a finding.
package controlplane

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// storyDSLImport is the Story DSL package that owns Decision and AddressesFinding.
const storyDSLImport = storyDSLModule + "/dsl"

// storyDSLModule identifies the published implementation of the Story DSL.
const storyDSLModule = "github.com/goadesign/highbay/story"

// reviewLinkChange describes one changed finding reference on an existing Decision.
type reviewLinkChange struct{ before, after string }

// changedReviewLinks admits only concrete links to findings the person must decide.
// A caller separately compares the remaining evaluation and the authored files.
func changedReviewLinks(before, after storedRevision) map[string]reviewLinkChange {
	if before.systemEval == nil || after.systemEval == nil {
		return nil
	}
	// The published DSL call only records the link. A replacement could give
	// it other behavior, so the review covers the source edit in that case.
	version, checksum, found := strings.Cut(before.designDeps[storyDSLModule], "#")
	if !found || !semver.IsValid(version) || !strings.HasPrefix(checksum, "h1:") {
		return nil
	}
	decisions := make(map[string]string, len(before.systemEval.Decisions))
	for _, decision := range before.systemEval.Decisions {
		if decision != nil {
			decisions[decision.Key] = derefStr(decision.AddressesFindingID)
		}
	}
	valid := map[string]bool{"": true}
	for _, finding := range before.skepticFindings {
		if finding.Kind == "needs_decision" {
			valid[finding.ID] = true
		}
	}
	links := make(map[string]reviewLinkChange)
	for _, decision := range after.systemEval.Decisions {
		if decision == nil {
			continue
		}
		from, known := decisions[decision.Key]
		to := derefStr(decision.AddressesFindingID)
		if known && from != to {
			if !valid[from] || !valid[to] {
				return nil
			}
			links[decision.Key] = reviewLinkChange{before: from, after: to}
		}
	}
	return links
}

// sameAuthoredReviewInputs compares byte-for-byte after removing only the
// verified link statements from existing Story Decision bodies.
func (s *cardStore) sameAuthoredReviewInputs(
	ctx context.Context, before, after storedRevision, links map[string]reviewLinkChange,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	paths, err := s.changedDesignCommitPaths(ctx, before.designCommit, after.designCommit)
	if err != nil {
		return false, err
	}
	oldLinks, newLinks := make(map[string]string), make(map[string]string)
	for key, link := range links {
		if link.before != "" {
			oldLinks[key] = link.before
		}
		if link.after != "" {
			newLinks[key] = link.after
		}
	}
	repo := filepath.Join(s.dir, designRepoName)
	for _, name := range paths {
		if !strings.HasSuffix(name, ".go") || !authoredRevisionPath(name, before.madeFrom, after.madeFrom) {
			return false, nil
		}
		oldSource, oldFound, err := readGitBlob(ctx, repo, before.designCommit, name)
		if err != nil || !oldFound {
			return false, err
		}
		newSource, newFound, err := readGitBlob(ctx, repo, after.designCommit, name)
		if err != nil || !newFound {
			return false, err
		}
		oldText := removeReviewLinks(name, oldSource, oldLinks)
		newText := removeReviewLinks(name, newSource, newLinks)
		if oldText == nil || newText == nil || !bytes.Equal(oldText, newText) {
			return false, nil
		}
	}
	return len(oldLinks) == 0 && len(newLinks) == 0, nil
}

// removeReviewLinks removes exact whole lines containing admitted direct DSL calls.
// Imports, comments and all other source bytes stay part of the proof.
func removeReviewLinks(name string, source []byte, expected map[string]string) []byte {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, name, source, 0)
	if err != nil {
		return nil
	}
	var alias string
	for _, spec := range file.Imports {
		pkg, err := strconv.Unquote(spec.Path.Value)
		if err == nil && pkg == storyDSLImport {
			alias = "dsl"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
		}
	}
	if alias == "" || alias == "_" {
		return source
	}
	var result []byte
	offset := 0
	for node := range ast.Preorder(file) {
		call, ok := node.(*ast.CallExpr)
		if !ok || !callsStoryFunction(call, alias, "Decision") || len(call.Args) != 3 {
			continue
		}
		key := literalReviewString(call.Args[0])
		id, known := expected[key]
		body, direct := call.Args[2].(*ast.FuncLit)
		if !known || !direct {
			continue
		}
		for _, statement := range body.Body.List {
			expression, ok := statement.(*ast.ExprStmt)
			if !ok {
				continue
			}
			link, ok := expression.X.(*ast.CallExpr)
			if !ok || !callsStoryFunction(link, alias, "AddressesFinding") || len(link.Args) != 1 || literalReviewString(link.Args[0]) != id {
				continue
			}
			start := positions.PositionFor(link.Pos(), false).Offset
			end := positions.PositionFor(link.End(), false).Offset
			line := bytes.LastIndexByte(source[:start], '\n') + 1
			next := bytes.IndexByte(source[end:], '\n')
			if next < 0 || line < offset || len(bytes.TrimSpace(source[line:start])) != 0 || len(bytes.TrimSpace(source[end:end+next])) != 0 {
				return nil
			}
			result = append(result, source[offset:line]...)
			offset = end + next + 1
			delete(expected, key)
			break
		}
	}
	return append(result, source[offset:]...)
}

// callsStoryFunction matches an import of the Story DSL without a shadowing name.
func callsStoryFunction(call *ast.CallExpr, alias, name string) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return alias == "." && fn.Obj == nil && fn.Name == name
	case *ast.SelectorExpr:
		id, ok := fn.X.(*ast.Ident)
		return ok && id.Obj == nil && id.Name == alias && fn.Sel.Name == name
	default:
		return false
	}
}

// literalReviewString reads a literal DSL argument without evaluating Go code.
func literalReviewString(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return value
}
