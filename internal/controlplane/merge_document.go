// This file renders the layout and design record that the project owner
// reviews and writes when merging an exact passed verification.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// mergedDesignEvidence holds the approved facts the repository can retain.
// The branch and report read are separate from the agreed design and review.
type mergedDesignEvidence struct {
	run               verifyrun.Run
	projectBase       string
	revisions         []storedRevision
	unresolvedDefects []*genhighbay.SkepticFinding
	localPaths        *regexp.Regexp
}

// mergedDesignEvidence reads the exact saved revisions of the selected target.
// The caller holds the card lock through the merge.
func (c *ControlPlane) mergedDesignEvidence(
	workspace string, target buildTarget, run verifyrun.Run,
) (mergedDesignEvidence, error) {
	roots := []string{workspace, c.cards.dir, c.runsDir, c.buildCacheDir, os.TempDir()}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, home)
	}
	evidence := mergedDesignEvidence{
		run: run, projectBase: target.ProjectCommit,
		revisions:  make([]storedRevision, 0, len(target.Agreements)),
		localPaths: mergeEvidencePaths(roots...),
	}
	for _, agreement := range target.Agreements {
		record, exists, err := c.cards.load(agreement.ChangeID)
		if err != nil {
			return mergedDesignEvidence{}, err
		}
		if !exists {
			return mergedDesignEvidence{}, fmt.Errorf("the merged agreement %q is missing", agreement.ChangeID)
		}
		revision, exists, err := record.revisionAt(agreement.RequestRevision)
		if err != nil {
			return mergedDesignEvidence{}, err
		}
		if !exists {
			return mergedDesignEvidence{}, fmt.Errorf("the merged agreement %q is missing its approved revision", agreement.ChangeID)
		}
		evidence.unresolvedDefects = append(evidence.unresolvedDefects, record.unresolvedAgreementDefects(revision)...)
		revision.skepticFindings = record.skepticFindingsOnRevision(revision, record.agreementSkepticFindings(revision))
		evidence.revisions = append(evidence.revisions, revision)
	}
	return evidence, nil
}

// buildMergedProjectFiles creates the generated layout and review commit after
// the live integration. It keeps the project's commit signing policy.
func buildMergedProjectFiles(
	ctx context.Context, repo, parentCommit, prefix, integrationBase, hooks, branch string,
	overrides map[string]json.RawMessage, evidence mergedDesignEvidence,
) (commitOID, designPath string, err error) {
	tree, designPath, err := buildMergedProjectTree(ctx, repo, repo, "", parentCommit,
		prefix, integrationBase, overrides, evidence)
	if err != nil {
		return "", "", err
	}
	if tree == "" {
		return parentCommit, designPath, nil
	}
	sign, err := runGitRead(ctx, repo, "config", "--type=bool", "--default=false", "--get", "commit.gpgsign")
	if err != nil {
		return "", "", err
	}
	args := []string{"commit-tree", tree, "-p", parentCommit, "-m", "Record build review and verification"}
	if strings.TrimSpace(string(sign)) == "true" {
		args = append(args, "-S")
	}
	commit, err := runMergeGit(ctx, repo, hooks, branch, args...)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(commit), designPath, nil
}

// buildMergedProjectTree renders the same files for preview and integration.
// The preview's object store owns new objects, while identityRepo supplies the
// project committer named in the document. An empty tree means no file changed.
func buildMergedProjectTree(
	ctx context.Context, repo, identityRepo, indexParent, parentCommit, prefix, integrationBase string,
	overrides map[string]json.RawMessage, evidence mergedDesignEvidence,
) (tree, designPath string, retErr error) {
	files := map[string][]byte{}
	if len(overrides) != 0 {
		raw, found, err := readGitBlob(ctx, repo, parentCommit, prefix+diagramLayoutPath)
		if err != nil {
			return "", "", err
		}
		var existing map[string]json.RawMessage
		if found {
			existing, err = decodeStrictRawObject(raw)
			if err != nil {
				return "", "", fmt.Errorf("parse %s at %s: %w", diagramLayoutPath, parentCommit, err)
			}
		}
		desired, err := marshalPrettyMergedLayout(existing, overrides)
		if errors.Is(err, errDiagramLayoutTooLarge) {
			// The preview refuses before the person has reviewed or approved the
			// result, so the message calls nothing approved. The reference has the
			// detailed steps for merging with Git.
			return "", "", genhighbay.MakeMergeConflict(fmt.Errorf(
				"Merging would make diagram/layout.json larger than Highbay's %d MiB limit. Nothing was merged. "+
					"Remove entries for diagrams the project no longer has, commit the file, then try again."+
					"\n\nNeed every entry? A manual Git merge leaves out this change's diagram arrangements. "+
					"Choose Copy technical details to find the commits. Review the code and tests before merging.", maxLayoutFileBytes>>20))
		}
		if err != nil {
			return "", "", err
		}
		if !bytes.Equal(raw, desired) {
			files[prefix+diagramLayoutPath] = desired
		}
	}
	designPath, design, err := mergedSystemDocument(ctx, repo, parentCommit, prefix)
	if err != nil {
		return "", "", err
	}
	if designPath != "" {
		who, err := runGitRead(ctx, identityRepo, "var", "GIT_COMMITTER_IDENT")
		if err != nil {
			return "", "", err
		}
		name, _, _ := strings.Cut(string(who), " <")
		updated, err := renderMergedDesign(design, evidence, name, integrationBase)
		if err != nil {
			return "", "", err
		}
		if !bytes.Equal(design, updated) {
			files[designPath] = updated
		}
	}
	if len(files) == 0 {
		return "", designPath, nil
	}

	tmpDir, err := os.MkdirTemp(indexParent, "highbay-merged-index-*")
	if err != nil {
		return "", "", fmt.Errorf("create temporary Git index directory: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, os.RemoveAll(tmpDir))
	}()
	index := filepath.Join(tmpDir, "index")
	if _, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "read-tree", parentCommit); err != nil {
		return "", "", err
	}
	if err := writeDesignIndex(ctx, repo, index, slices.Sorted(maps.Keys(files)), func(file string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(files[file])), nil
	}); err != nil {
		return "", "", err
	}
	tree, err = runGitPlumbingWithStdin(ctx, repo, index, nil, "write-tree")
	if err != nil {
		return "", "", err
	}
	return tree, designPath, nil
}

// mergedSystemDocument locates the project's system overview in the
// integrated tree. A project with one design document may have no index.
func mergedSystemDocument(
	ctx context.Context, repo, commit, prefix string,
) (string, []byte, error) {
	folder := path.Join(prefix, "docs/design")
	index := path.Join(folder, "index.md")
	data, found, err := readGitBlob(ctx, repo, commit, index)
	if err != nil || found {
		return index, data, err
	}
	files, err := lsCommittedTreeEntries(ctx, repo, commit, folder)
	if err != nil {
		return "", nil, err
	}
	var candidate string
	for name, entry := range files {
		if !entry.regular() || strings.Contains(name, "/") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if candidate != "" {
			return "", nil, nil
		}
		candidate = path.Join(folder, name)
	}
	if candidate == "" {
		return "", nil, nil
	}
	data, found, err = readGitBlob(ctx, repo, commit, candidate)
	if !found || err != nil {
		return "", nil, err
	}
	return candidate, data, nil
}

// renderMergedDesign preserves authored text, replaces generated assumptions
// when available, and adds the approved run's evidence at the foot.
func renderMergedDesign(
	original []byte, evidence mergedDesignEvidence, committer, integrationBase string,
) ([]byte, error) {
	report := evidence.run.State.Report
	req := evidence.run.Request
	holdouts := []string{}
	for _, scenario := range report.Scenarios {
		if scenario.Holdout {
			holdouts = append(holdouts, scenario.ID)
		}
	}
	safe := func(text string) string {
		for _, identifier := range holdouts {
			if identifier != "" && strings.Contains(text, identifier) {
				return ""
			}
		}
		text = evidence.localPaths.ReplaceAllString(text, "${1}[local path omitted]")
		return strings.Join(strings.Fields(strings.ReplaceAll(text, "<", "&lt;")), " ")
	}
	var review strings.Builder
	review.WriteString("## Review and verification\n\n")
	if name := safe(committer); name != "" && !strings.Contains(name, "@") {
		fmt.Fprintf(&review, "Approved and merged by %s.\n\n", name)
	}
	for _, agreement := range req.StoryContext.Agreements {
		if summary := safe(agreement.Summary); summary != "" {
			fmt.Fprintf(&review, "- %s\n", summary)
		}
	}
	fmt.Fprintf(&review, "\n%d of %d scenarios passed", report.Counts.Passed, report.Counts.Required)
	if mapping, mapped, err := mappedRunFlows(req); err != nil {
		return nil, err
	} else if mapped {
		fmt.Fprintf(&review, " across %d flows", mapping)
	}
	if environment := safe(report.Binding.Environment); environment != "" {
		fmt.Fprintf(&review, " in %s", environment)
	}
	fmt.Fprintf(&review, ".\n\nCandidate commit: `%.7s`\n\nTests commit: `%.7s`\n",
		req.Plan.CandidateCommit, req.Plan.SuiteCommit)
	if integrationBase != evidence.projectBase {
		fmt.Fprintf(&review, "\nThe run checked the stated candidate and tests from project base `%.7s` before integration onto `%.7s`.\n",
			evidence.projectBase, integrationBase)
	}
	if coverage := req.StoryContext.TestCoverage; coverage != nil {
		public := make(map[string]bool)
		for _, scenario := range report.ForBuilders().Scenarios {
			public[scenario.ID] = !scenario.Holdout
		}
		var descriptions []string
		for _, statement := range coverage.CoverageStatements {
			if public[string(statement.Scenario)] {
				if explanation := safe(statement.Explanation); explanation != "" {
					descriptions = append(descriptions, explanation)
				}
			}
		}
		writeDesignEvidenceList(&review, "### What verification proved", descriptions)
	}
	review.WriteString("\n### Independent review\n")
	var fixed, kept, unresolved, other, assumptions []string
	open := make(map[string]bool, len(evidence.unresolvedDefects))
	for _, finding := range evidence.unresolvedDefects {
		title := safe(finding.Title)
		if title == "" || open[finding.ID] {
			continue
		}
		open[finding.ID] = true
		unresolved = append(unresolved, fmt.Sprintf("%s. %s (Reported on proposal `%.8s`.)",
			title, safe(finding.SkepticView), finding.ReviewedRevision))
	}
	for _, revision := range evidence.revisions {
		for _, finding := range revision.skepticFindings {
			title := safe(finding.Title)
			if title == "" || open[finding.ID] {
				continue
			}
			switch {
			case len(finding.Rechecks) != 0 && finding.Rechecks[len(finding.Rechecks)-1].Outcome == "passed":
				fixed = append(fixed, title+". "+safe(finding.Rechecks[len(finding.Rechecks)-1].Observation))
			case finding.KeptAsDesigned != nil:
				kept = append(kept, title+". "+safe(finding.KeptAsDesigned.Reason))
			default:
				other = append(other, title+". "+safe(finding.SkepticView))
			}
		}
		if revision.skepticStatus == skepticStatusWaivedWhileRunning || revision.skepticStatus == skepticStatusDidNotRun {
			other = append(other, "The agreement was accepted without a completed independent review.")
		}
		if revision.systemEval != nil {
			for _, flow := range revision.systemEval.Flows {
				for _, step := range flow.Steps {
					for _, assumption := range step.Assumptions {
						if text := safe(assumption); text != "" && !slices.Contains(assumptions, text) {
							assumptions = append(assumptions, text)
						}
					}
				}
			}
		}
	}
	writeDesignEvidenceList(&review, "#### Fixed and rechecked", fixed)
	writeDesignEvidenceList(&review, "#### Kept as designed", kept)
	writeDesignEvidenceList(&review, "#### Unresolved design defects", unresolved)
	writeDesignEvidenceList(&review, "#### Other observations", other)

	markdown := string(original)
	if len(assumptions) != 0 {
		var decisionLog strings.Builder
		const heading = "## Decision log"
		// Place assumptions under an authored Decision log when one exists.
		anchor := heading + "\n"
		authored, err := designversion.StripGeneratedMarkdown(markdown)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(authored, anchor) && !strings.Contains(authored, "\n"+anchor) {
			decisionLog.WriteString(anchor)
			anchor = ""
		}
		writeDesignEvidenceList(&decisionLog, "### Assumptions", assumptions)
		markdown, err = designversion.ReplaceGeneratedMarkdown(markdown, "decisions", decisionLog.String(), anchor)
		if err != nil {
			return nil, err
		}
	}
	text, err := designversion.ReplaceGeneratedMarkdown(markdown, "verification", review.String(), "")
	return []byte(text), err
}

// mergeEvidencePaths recognizes this server's filesystem roots and explicit
// file URLs or home paths. Service routes and web URLs remain readable.
func mergeEvidencePaths(roots ...string) *regexp.Regexp {
	const pathToken = `[^[:space:]\x60"')]`
	alternatives := []string{`(?:file://|~/)` + pathToken + "+"}
	for _, root := range roots {
		if !filepath.IsAbs(root) {
			continue
		}
		paths := []string{filepath.Clean(root)}
		if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != paths[0] {
			paths = append(paths, resolved)
		}
		for _, absolute := range paths {
			if absolute != string(filepath.Separator) {
				alternatives = append(alternatives, regexp.QuoteMeta(absolute)+`(?:/`+pathToken+`*|\b)`)
			}
		}
	}
	return regexp.MustCompile(`(^|[[:space:](\x60"'])(?:` + strings.Join(alternatives, "|") + `)`)
}

// mappedRunFlows counts actual scenario-to-flow bindings only for written tests.
func mappedRunFlows(req verifyrun.Request) (int, bool, error) {
	if req.Plan.Tests != verify.TestsWritten {
		return 0, false, nil
	}
	scenarios, _, err := designeval.StoryScenarios(req.StoryContext.Stories)
	return len(scenarios), true, err
}

// writeDesignEvidenceList writes one nonempty section of authored sentences.
func writeDesignEvidenceList(out *strings.Builder, heading string, values []string) {
	if len(values) == 0 {
		return
	}
	fmt.Fprintf(out, "\n%s\n\n", heading)
	for _, item := range values {
		fmt.Fprintf(out, "- %s\n", item)
	}
}
