// This file owns 4-layer System Studio build starts, immutable highbay/base-<n>-g<k>
// commit synthesis, startup recovery of interrupted base_generation transitions,
// and serialized update_dependencies base advancement across queued, active, and
// checked service slices.
package controlplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
)

// buildTreeEntry records the index data for one staged file.
type buildTreeEntry struct {
	// path is the name relative to the repository root, including any module prefix.
	path string
	// mode is Git's regular, executable, or symbolic link mode.
	mode string
}

const (
	// buildRolesTestWriterOnly records a Studio build where |S| == 0 and only
	// finished Flows or Concrete Examples changed, admitting only the Tester copy.
	buildRolesTestWriterOnly = "test_writer_only"
	// buildRevisionAction updates the draft's project commit before a refresh
	// can inspect the packages and files that stopped Build.
	buildRevisionAction = "Ask the Architect to update the draft, refresh the design and propose a revision before building."
)

// gitHashPathEscapes keeps an arbitrary filesystem path on one C-quoted line
// for Git hash-object --stdin-paths.
var gitHashPathEscapes = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\r", "\\r", "\n", "\\n")

// isStudioBuildCard reports whether record carries an evaluated 4-layer System
// Studio topology whose build is governed by highbay/base-<n>-g<k> and slices.
func isStudioBuildCard(record storedChangeCard) bool {
	return record.evaluation.hasServiceContracts(record.systemEval)
}

// studioWorkerCount implements the locked §0.3 / §3.2 cardinality rule:
// |S| == 0 -> 0 Builders (Tester-only), 1 <= |S| <= 2 -> 1 sequential Builder,
// |S| >= 3 -> min(|S|, the project's limit) parallel Builders.
func studioWorkerCount(affectedCount, limit int) int {
	switch {
	case affectedCount <= 0:
		return 0
	case affectedCount <= 2:
		return 1
	default:
		return min(affectedCount, limit)
	}
}

// studioFlowsOrExamplesChanged reports whether finished Story Flows or Flow
// Examples changed from beforeEval using the same structural and example
// comparison predicates enforced by ConfirmIntent.
func studioFlowsOrExamplesChanged(beforeEval, afterEval *designeval.SystemEvaluation) bool {
	return beforeEval == nil || len(changedFinishedFlowKeys(beforeEval, afterEval)) > 0
}

// teamIDSuffix extracts the 12-char project ID suffix from an existing role handle
// or team name when available.
func teamIDSuffix(snap *genhighbay.TeamSnapshot) string {
	for _, r := range snap.Roles {
		if idx := strings.LastIndexByte(r.Handle, '-'); idx >= 0 && len(r.Handle)-(idx+1) == 12 {
			return r.Handle[idx+1:]
		}
	}
	if idx := strings.LastIndexByte(snap.Team, '-'); idx >= 0 && len(snap.Team)-(idx+1) == 12 {
		return snap.Team[idx+1:]
	}
	return ""
}

// ensureInitialServiceStub writes a minimal compilable services/<svc>/service.go
// when services/<svc>/ contains no handwritten Go source file yet.
func ensureInitialServiceStub(moduleDir, serviceKey string, generated map[string][]byte) error {
	svcDir := filepath.Join(moduleDir, "services", serviceKey)
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		return fmt.Errorf("create service directory services/%s: %w", serviceKey, err)
	}
	entries, err := os.ReadDir(svcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasSuffix(name, ".go") &&
			!strings.HasSuffix(name, "_gen.go") && !strings.HasSuffix(name, "_test.go") {
			return nil
		}
	}
	pkgName := studioGoPackageName(serviceKey, generated["services/"+serviceKey+"/dependencies_gen.go"])
	genImport := studioGenServiceImport(generated["services/"+serviceKey+"/cmd/"+serviceKey+"/main.go"])
	var stub string
	switch {
	case genImport != "" && generated["services/"+serviceKey+"/dependencies_gen.go"] != nil:
		stub = fmt.Sprintf(
			"// Package %s implements the %s service.\npackage %s\n\nimport (\n\t\"context\"\n\n\tgenservice %q\n)\n\n// Service implements the %s domain handlers.\ntype Service struct {\n\tgenservice.Service\n}\n\n// New constructs the %s service with its generated dependencies.\nfunc New(_ context.Context, _ Dependencies) (genservice.Service, func() error, error) {\n\treturn &Service{}, func() error { return nil }, nil\n}\n",
			pkgName, serviceKey, pkgName, genImport, serviceKey, serviceKey,
		)
	case generated["services/"+serviceKey+"/dependencies_gen.go"] != nil:
		stub = fmt.Sprintf(
			"// Package %s implements the %s service.\npackage %s\n\nimport \"context\"\n\n// Service implements the %s domain handlers.\ntype Service struct{}\n\n// New constructs the %s service with its generated dependencies.\nfunc New(_ context.Context, _ Dependencies) (*Service, func() error, error) {\n\treturn &Service{}, func() error { return nil }, nil\n}\n",
			pkgName, serviceKey, pkgName, serviceKey, serviceKey,
		)
	default:
		stub = fmt.Sprintf(
			"// Package %s implements the %s service.\npackage %s\n\n// Service implements the %s domain handlers.\ntype Service struct{}\n",
			pkgName, serviceKey, pkgName, serviceKey,
		)
	}
	return os.WriteFile(filepath.Join(svcDir, "service.go"), []byte(stub), 0o600)
}

// studioGenServiceImport extracts the generated service package import path from
// services/<svc>/cmd/<svc>/main.go when the composition root wires Goa endpoints.
func studioGenServiceImport(cmdMain []byte) string {
	for _, line := range strings.Split(string(cmdMain), "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "genservice ")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
			return rest[1 : len(rest)-1]
		}
	}
	return ""
}

// studioGoPackageName extracts the package name from dependencies_gen.go when
// present, or sanitizes serviceKey into a lowercase Go identifier.
func studioGoPackageName(serviceKey string, depsGen []byte) string {
	for _, line := range strings.Split(string(depsGen), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "package "); ok && rest != "" {
			return rest
		}
	}
	var b strings.Builder
	for _, r := range strings.ToLower(serviceKey) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' && b.Len() > 0 {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "service"
	}
	return b.String()
}

// commitStagedModuleTree replaces the selected module in baseCommit with the
// staged files and creates a child commit using a private Git index. baseCommit
// is a full object ID and prefix ends in a slash or is empty at the root. One
// Git process hashes the staged bytes and one applies the index entries. The
// real index, working tree and refs stay untouched.
func commitStagedModuleTree(
	ctx context.Context,
	repo, prefix, baseCommit, stageModuleDir, indexPath, message string,
) (_ string, retErr error) {
	if _, err := runBuildTreeGit(ctx, repo, indexPath, nil, "read-tree", baseCommit); err != nil {
		return "", err
	}
	lsOut, err := runBuildTreeGit(ctx, repo, indexPath, nil, "ls-files", "-z")
	if err != nil {
		return "", err
	}
	removed := make(map[string]struct{})
	for entry := range strings.SplitSeq(lsOut, "\x00") {
		if entry != "" && strings.HasPrefix(entry, prefix) {
			removed[entry] = struct{}{}
		}
	}

	// Git hashes regular files where they already live. A link's target text
	// becomes a private input file so Git never follows the link.
	var linkDir string
	defer func() {
		if linkDir != "" {
			if err := os.RemoveAll(linkDir); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove temporary link contents: %w", buildTreeCause(err)))
			}
		}
	}()
	var paths strings.Builder
	var entries []buildTreeEntry
	walkErr := filepath.WalkDir(stageModuleDir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".highbay") || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(stageModuleDir, full)
		if err != nil {
			return errors.New("a staged file could not be located in the module")
		}
		entry := buildTreeEntry{path: prefix + filepath.ToSlash(rel)}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			if linkDir == "" {
				linkDir, err = os.MkdirTemp(filepath.Dir(indexPath), "build-links-")
				if err != nil {
					return err
				}
			}
			full = filepath.Join(linkDir, strconv.Itoa(len(entries)))
			if err := os.WriteFile(full, []byte(target), 0o600); err != nil {
				return err
			}
			entry.mode = "120000"
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			entry.mode = "100644"
			if info.Mode()&0o111 != 0 {
				entry.mode = "100755"
			}
		default:
			return nil
		}
		paths.WriteByte('"')
		paths.WriteString(gitHashPathEscapes.Replace(full))
		paths.WriteString("\"\n")
		entries = append(entries, entry)
		delete(removed, entry.path)
		return nil
	})
	if walkErr != nil {
		return "", fmt.Errorf("read staged build source files: %w", buildTreeCause(walkErr))
	}

	// Apply removals first so a file can replace a directory or vice versa.
	var update strings.Builder
	zeroOID := strings.Repeat("0", len(baseCommit))
	for name := range removed {
		fmt.Fprintf(&update, "0 %s\t%s\x00", zeroOID, name)
	}
	if len(entries) > 0 {
		blobs, err := runBuildTreeGit(ctx, repo, indexPath, strings.NewReader(paths.String()),
			"hash-object", "-w", "--no-filters", "--stdin-paths")
		if err != nil {
			return "", err
		}
		ids := strings.Fields(blobs)
		if len(ids) != len(entries) {
			return "", fmt.Errorf("Git returned %d blob IDs for %d staged build files", len(ids), len(entries))
		}
		for i, entry := range entries {
			fmt.Fprintf(&update, "%s %s\t%s\x00", entry.mode, ids[i], entry.path)
		}
	}
	if update.Len() > 0 {
		if _, err := runBuildTreeGit(ctx, repo, indexPath, strings.NewReader(update.String()),
			"update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	treeOID, err := runBuildTreeGit(ctx, repo, indexPath, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return runBuildTreeGit(ctx, repo, indexPath, nil,
		"commit-tree", "--no-gpg-sign", treeOID, "-p", baseCommit, "-m", message)
}

// runBuildTreeGit applies plumbing operations to the private build index and
// reads stdout separately. Git's diagnostics may include private paths.
func runBuildTreeGit(ctx context.Context, repo, index string, stdin io.Reader, args ...string) (string, error) {
	cmd := gitread.Command(ctx, repo, args...)
	cmd.Env = append(cmd.Env,
		"GIT_INDEX_FILE="+index,
		"GIT_AUTHOR_NAME=Highbay", "GIT_AUTHOR_EMAIL=highbay@example.com",
		"GIT_COMMITTER_NAME=Highbay", "GIT_COMMITTER_EMAIL=highbay@example.com",
	)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	if cause := ctx.Err(); cause != nil {
		return "", fmt.Errorf("prepare the build source tree: %w", cause)
	}
	if err != nil {
		return "", fmt.Errorf("Git %s failed while preparing the build source tree: %w", args[0], buildTreeCause(err))
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// buildTreeCause keeps a filesystem failure's cause without its private path.
func buildTreeCause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// runGitWithIndex runs a git plumbing command against repo with an isolated GIT_INDEX_FILE.
func runGitWithIndex(ctx context.Context, repo, indexPath string, stdin []byte, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = append(os.Environ(),
		"GIT_INDEX_FILE="+indexPath,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Highbay",
		"GIT_AUTHOR_EMAIL=highbay@example.com",
		"GIT_COMMITTER_NAME=Highbay",
		"GIT_COMMITTER_EMAIL=highbay@example.com",
	)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, shquote.Quote(strings.TrimSpace(string(out))))
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// runGitWrite runs a ref-updating git command in repo with deterministic Highbay identity.
func runGitWrite(ctx context.Context, repo string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Highbay",
		"GIT_AUTHOR_EMAIL=highbay@example.com",
		"GIT_COMMITTER_NAME=Highbay",
		"GIT_COMMITTER_EMAIL=highbay@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, shquote.Quote(strings.TrimSpace(string(out))))
	}
	return strings.TrimSpace(string(out)), nil
}

// newStudioAttemptID generates a 32-hex-character random attempt identifier.
func newStudioAttemptID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// startStudioBuild validates fast pre-save invariants, records the first build
// target as pending preparation, and launches server-owned async base synthesis,
// working-copy creation, and worker startup so the browser transitions to Build
// immediately while live setup steps stream.
func (c *ControlPlane) startStudioBuild(
	work, accepted context.Context,
	span trace.Span,
	team Team,
	principal Principal,
	agreements []buildAgreement,
	choices map[string]*genhighbay.RoleAgentModel,
	record storedChangeCard,
	checkedHistory *madeFromSnapshot,
	open buildFile,
	openFound bool,
	openProgress *genhighbay.StartedBuild,
	source testSource,
	workspace, repo, prefix, base string,
	number int,
	releaseTurns func(),
	takeFinish func() func(),
) (*genhighbay.BuildTargetProgress, error) {
	lastAgreement := agreements[len(agreements)-1]
	projectBranch, local, err := checkedOutBranch(work, repo)
	if err != nil {
		return nil, recordBuildError(span, err, "read the target project branch")
	}
	if !local {
		projectBranch = ""
	}
	target := buildTarget{
		ProjectCommit: base, ProjectBranch: projectBranch, Agreements: agreements, Cause: buildTargetAgreement,
	}
	revision := record.revisionInForce()
	unchanged, err := c.agreedDesignMatchesCommit(work, revision, repo, prefix, base)
	if err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "compare agreed design with base commit")
	}
	if unchanged {
		issues, err := c.migrationSourceIssues(repo, prefix, target)
		if err != nil {
			return nil, recordBuildError(span, err, "read the migration's service imports")
		}
		if len(migrationServices(issues, evaluatedServiceKeys(revision.systemEval))) == 0 {
			return nil, genhighbay.MakeUnprocessable(errors.New(
				"No service contracts, specifications, flows, or examples changed from the base commit; revise the Change Card before starting a build.",
			))
		}
	}
	observed, err := team.ReadTeam(work)
	if err != nil {
		return nil, recordBuildError(span, genhighbay.MakeUnavailable(err), "read team state")
	}
	if err := inspectInitialBuildCopies(work, workspace, source, number, len(record.systemEval.ServiceContracts), observed.MaxParallelBuilders); err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "inspect build working copies")
	}

	attemptID, err := newStudioAttemptID()
	if err != nil {
		return nil, recordBuildError(span, err, "generate attempt ID")
	}

	var saveChoices func() error
	if len(choices) > 0 {
		saveChoices, err = team.PrepareAgentModels(work, choices)
		if err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	rechecked, err := c.buildableCard(principal, lastAgreement.ChangeID, lastAgreement.RequestRevision)
	if err == nil {
		err = work.Err()
	}
	if err == nil && !reflect.DeepEqual(rechecked.madeFrom, checkedHistory) {
		err = genhighbay.MakeConflict(errors.New("The agreed revision's saved design provenance changed while this build was being prepared. Read the change and build again."))
	}
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "check change before save")
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, err, "check the open build before save")
	}
	var current buildFile
	currentFound := state.Current != nil
	if currentFound {
		current = *state.Current
	}
	if currentFound != openFound || currentFound && (current.ChangeID != open.ChangeID || !current.StartedAt.Equal(open.StartedAt)) {
		c.mu.Unlock()
		return nil, buildTargetChanged(current.newestAcceptedTarget())
	}
	if err := checkProjectCheckout(work, repo, projectBranch, base); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.checkReadyAgreements(work, principal, agreements, openProgress); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if draftedBeforeDrop(rechecked, provenance) {
		c.mu.Unlock()
		return nil, genhighbay.MakeDraftedBeforeDrop(errors.New("A build was dropped after this revision was drafted. Ask your coding agent to call refresh_story and revise_change, adopt the revision, then build."))
	}
	if currentFound && hasProvenance && buildDropped(provenance, current) != (openProgress.Taking.Kind() == genhighbay.BuildDispositionKindDropped) {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("The open build changed while this start was being prepared. Read get_build and decide again."))
	}
	target.ID, target.DesignCommit = attemptID, rechecked.designCommit
	saved := buildFile{
		ChangeID:           lastAgreement.ChangeID,
		RequestRevision:    lastAgreement.RequestRevision,
		StartedAt:          time.Now().UTC(),
		Number:             number,
		Roles:              buildRolesBuilderAndTestWriter,
		PendingTargets:     []buildTargetTransition{{buildTarget: target}},
		TargetSetup:        buildTargetSetup{State: "preparing", Step: "prepare_base"},
		Base:               base,
		MadeFrom:           *rechecked.madeFrom,
		Stories:            cloneStorySummaries(rechecked.stories),
		DesignCommit:       rechecked.designCommit,
		TestWriter:         testWriterAssignment{State: testsAssigned},
		Answers:            confirmedAnswers(rechecked.card),
		Examples:           append([]*genhighbay.AcceptanceExample{}, rechecked.card.Examples...),
		PreservedBehaviors: append([]string{}, rechecked.card.PreservedBehaviors...),
		AttemptID:          attemptID,
		BaseGeneration:     0,
		BaseCommits:        map[int]string{},
		DesignDeps:         maps.Clone(rechecked.designDeps),
	}
	if saveChoices != nil {
		if err := saveChoices(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	if state.Current != nil {
		state.finishCurrentBuild(observedBuildMerge(openProgress.Taking))
	}
	state.Current = &saved
	err = c.cards.saveProjectBuilds(state)
	c.mu.Unlock()
	if err != nil {
		return nil, recordBuildError(span, err, "save Studio build")
	}
	releaseTurns()
	go c.prepareAcceptedTargets(accepted, takeFinish(), team)
	return saved.targetProgress(WorkspaceTeam{}), nil
}

// agreedDesignMatchesCommit performs a fast Git-object comparison to refuse
// byte-identical no-op agreements synchronously without compiling or generating.
func (c *ControlPlane) agreedDesignMatchesCommit(
	ctx context.Context, revision storedRevision, repo, prefix, commit string,
) (matches bool, retErr error) {
	authored, err := c.cards.readAuthoredDesign(ctx, revision.designCommit)
	if err != nil {
		return false, fmt.Errorf("read the agreed design: %w", err)
	}
	if len(authored) == 0 {
		return false, nil
	}
	committed, err := lsCommittedTreeEntries(ctx, repo, commit, prefix)
	if err != nil {
		return false, fmt.Errorf("list committed design files at %s: %w", commit, err)
	}
	maps.DeleteFunc(committed, func(rel string, entry committedTreeEntry) bool {
		return entry.mode == "160000" || !validProvenancePath(rel)
	})
	if len(committed) != len(authored) {
		return false, nil
	}
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() {
		retErr = errors.Join(retErr, blobs.Close())
		matches = matches && retErr == nil
	}()
	for _, rel := range slices.Sorted(maps.Keys(authored)) {
		entry := committed[rel]
		if !entry.regular() {
			return false, nil
		}
		blob, err := readGitBlobByID(blobs, entry.oid)
		if err != nil {
			return false, fmt.Errorf("read committed design file %q at commit %s: %w", rel, commit, err)
		}
		if string(blob) != authored[rel] {
			return false, nil
		}
	}
	designAssets := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit)
	projectAssets := gitread.NewModuleSource(ctx, repo, prefix, commit)
	differences, err := changedEmbeddedDesignPaths(ctx, authored, designAssets, authored, projectAssets)
	return len(differences) == 0, errors.Join(err, designAssets.Close(), projectAssets.Close())
}

// inspectInitialBuildCopies performs fast pre-save working-copy folder and
// branch conflict checks without synthesizing a base commit. Whenever the
// cardinality rule (studioWorkerCount) guarantees a single sequential Builder
// (slot 0), it checks slot 0 up front; parallel slots 1..N depend on which
// services changed and are inspected in prepareTransitionFolders instead.
func inspectInitialBuildCopies(
	ctx context.Context, workspace string, source testSource, number, serviceCount, maxBuilders int,
) error {
	if studioWorkerCount(serviceCount, max(maxBuilders, 1)) == 1 {
		if _, _, err := testwriter.InspectCopy(ctx, workspace, testwriter.BuilderSlotRole(0), testwriter.BuilderRole.Branch(number)); err != nil {
			return err
		}
	}
	if source != testSourceStoredEvaluator {
		if _, _, err := testwriter.InspectCopy(ctx, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(number)); err != nil {
			return err
		}
	}
	return nil
}

// studioBuildRoles assigns a Tester when the accepted inputs require new
// scenarios or an update to the project suite.
func (c *ControlPlane) studioBuildRoles(
	ctx context.Context, serviceCount int, changesFlows bool,
	repo, prefix, base string,
) (roles string, existingSuite bool, err error) {
	if c.storedEvaluator() {
		return buildRolesBuilderOnly, false, nil
	}
	suiteDir := path.Join(prefix, scaffold.SuiteDir)
	layout, err := starterLayoutAt(ctx, repo, base, prefix, suiteDir, testWriterActs)
	if err != nil {
		return "", false, err
	}
	switch {
	case serviceCount == 0:
		return buildRolesTestWriterOnly, false, nil
	case changesFlows:
		return buildRolesBuilderAndTestWriter, false, nil
	}
	if err := requireLayoutTree(ctx, repo, base, path.Join(suiteDir, layout.GeneratedSuiteCommand()), testWriterActs); err != nil {
		if isLayoutRefusal(err) {
			return buildRolesBuilderAndTestWriter, false, nil
		}
		return "", false, err
	}
	return buildRolesBuilderOnly, true, nil
}

// synthesizeBuildTargetBase prepares the exact target in a staging directory
// and returns its commit object and the services requiring work.
func (c *ControlPlane) synthesizeBuildTargetBase(
	ctx context.Context, revision storedRevision, source testSource,
	repo, prefix string, target buildTarget, number, generation int,
	previousBuild buildFile,
) (_ string, _ []string, resultErr error) {
	projectCommit := target.ProjectCommit
	agreedFiles, err := c.cards.readDesignCommit(ctx, revision.designCommit)
	if err != nil {
		return "", nil, fmt.Errorf("read the agreed design: %w", err)
	}
	authored, manifests := splitAuthoredAndManifests(agreedFiles)
	agreedAssets := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit)
	defer func() { resultErr = errors.Join(resultErr, agreedAssets.Close()) }()
	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-base-*")
	if err != nil {
		return "", nil, fmt.Errorf("create build base staging directory: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stageDir)) }()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create staged project tree: %w", err)
	}
	if err := exportCommitToDir(ctx, repo, projectCommit, treeDir); err != nil {
		return "", nil, fmt.Errorf("export the project commit: %w", err)
	}
	moduleDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	if err := os.MkdirAll(moduleDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create staged build module: %w", err)
	}
	root, err := os.OpenRoot(moduleDir)
	if err != nil {
		return "", nil, fmt.Errorf("open staged build module: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	if source == testSourceStarterLayout {
		kind, err := gitEntry(ctx, repo, projectCommit, path.Join(prefix, scaffold.SuiteDir))
		if err != nil {
			return "", nil, err
		}
		if kind == gitMissing {
			seed, err := c.cards.readDraftSuiteCommit(ctx, revision.designCommit)
			if err != nil {
				return "", nil, err
			}
			if err := writeDraftSuiteToBuild(root, seed); err != nil {
				return "", nil, err
			}
		}
	}
	previous, previousManifests, err := designeval.ReadSystemDesignFromRoot(root)
	if err != nil {
		return "", nil, fmt.Errorf("read the project design: %w", err)
	}
	previousAssets := designeval.SourceFromRoot(root)
	assetChanges, err := changedEmbeddedDesignPaths(ctx, previous, previousAssets, authored, agreedAssets)
	if err != nil {
		return "", nil, fmt.Errorf("compare embedded design files: %w", err)
	}
	var previousEval *designeval.SystemEvaluation
	if len(previous) > 0 && previousManifests["go.mod"] != "" {
		result, err := c.evaluator.EvaluateSystem(ctx, designeval.SystemSnapshot{
			Authored: previous, Manifests: previousManifests, Source: designeval.SourceFromRoot(root),
		})
		if err == nil && result.Outcome != designeval.OutcomeFailed {
			previousEval = result
		}
	}
	affected := designeval.AffectedServices(previousEval, revision.systemEval, previous, authored, assetChanges)
	issues, err := c.migrationSourceIssues(repo, prefix, target)
	if err != nil {
		return "", nil, err
	}
	if services := migrationServices(issues, evaluatedServiceKeys(revision.systemEval)); len(services) > 0 {
		affected = append(affected, services...)
		slices.Sort(affected)
		affected = slices.Compact(affected)
	}
	if generation == 0 && len(affected) == 0 && !studioFlowsOrExamplesChanged(previousEval, revision.systemEval) {
		return "", nil, genhighbay.MakeUnprocessable(errors.New(
			"No service contracts, specifications, flows, or examples changed from the base commit; revise the Change Card before starting a build.",
		))
	}
	if len(affected) == 0 && source == testSourceStoredEvaluator {
		return "", nil, genhighbay.MakeUnprocessable(errors.New(
			"Only Flows or Examples changed and this project uses operator-stored verification tests, so no worker has changes to build.",
		))
	}
	var runtimeSum []byte
	var runtimeChanged bool
	if previousBase := previousBuild.CurrentBaseCommit(); previousBase != "" {
		runtimeSum, _, err = readGitBlob(ctx, repo, previousBase, path.Join(prefix, "go.sum"))
		if err != nil {
			return "", nil, fmt.Errorf("read the current build's go.sum: %w", err)
		}
		runtimeMod, found, err := readGitBlob(ctx, repo, previousBase, path.Join(prefix, "go.mod"))
		if err != nil {
			return "", nil, fmt.Errorf("read the current build's go.mod: %w", err)
		}
		if !found {
			return "", nil, errors.New("the current build base has no go.mod")
		}
		manifests["go.mod"], runtimeChanged, err = carryStudioRuntimeRequirements(
			manifests["go.mod"], runtimeMod, previousBuild.DesignDeps, revision.designDeps,
		)
		if err != nil {
			return "", nil, err
		}
	}
	// The generator needs the checksums of the project, the agreed design and
	// any runtime dependencies kept from an earlier target.
	sums := strings.TrimSpace(previousManifests["go.sum"] + "\n" + manifests["go.sum"] + "\n" + string(runtimeSum))
	if sums != "" {
		lines := strings.Split(sums, "\n")
		lines = slices.DeleteFunc(lines, func(line string) bool { return line == "" })
		slices.Sort(lines)
		manifests["go.sum"] = strings.Join(slices.Compact(lines), "\n") + "\n"
	}
	localDesign := false
	for _, dependency := range revision.designDeps {
		if strings.HasPrefix(dependency, "local:") {
			localDesign = true
			break
		}
	}
	locations := revision.systemEval.ServiceLocations
	projectMoved := revision.madeFrom != nil && revision.madeFrom.projectCommit() != projectCommit
	checkLocations := c.studioGenerate == nil && (locations == nil || projectMoved) &&
		(designeval.ModuleSnapshot{Files: authored}).HasC4ServiceDesign()
	if runtimeChanged || localDesign || checkLocations {
		combined, err := c.evaluator.EvaluateSystem(ctx, designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, Source: previousAssets, Embedded: agreedAssets,
		})
		if err != nil {
			return "", nil, fmt.Errorf("evaluate the agreed design at the build base: %w", err)
		}
		if combined.Outcome == designeval.OutcomeFailed || !maps.Equal(combined.DesignDeps, revision.designDeps) {
			return "", nil, genhighbay.MakeUnprocessable(errors.New("The build base resolves different dependencies from the agreed design. Ask the Architect to reconcile the requirements before finishing setup."))
		}
		if checkLocations {
			// Verify the agreed locations when the project moved. Agreements
			// saved before locations were recorded use the same lookup.
			project, err := c.readCommittedServicePackages(ctx, repo, prefix, projectCommit, combined)
			if err != nil {
				return "", nil, err
			}
			project.Selections = combined.ServiceSelections
			resolved, newCode, issues := designeval.ResolveProjectServiceLocations(combined.ServicePackages, project)
			if len(issues) > 0 {
				return "", nil, buildLocationError(issues)
			}
			if locations != nil {
				if err := missingAgreedServicesError(revision.systemEval.NewServiceCode, newCode); err != nil {
					return "", nil, err
				}
				if !maps.Equal(locations, resolved) {
					return "", nil, genhighbay.MakeDesignChangedOutside(errors.New(
						"The project's service locations changed after Agreement. " + buildRevisionAction,
					))
				}
			}
			locations = resolved
		}
	}
	if !runtimeChanged && !localDesign {
		changedPackage, err := designeval.ChangedBuildBasePackage(ctx, stageDir, previousAssets, revision.designDeps)
		if err != nil {
			return "", nil, err
		}
		if changedPackage != "" {
			return "", nil, genhighbay.MakeDesignChangedOutside(fmt.Errorf(
				"Project package %s changed outside this agreement. %s", changedPackage, buildRevisionAction,
			))
		}
	}
	commit, err := c.generateStudioBase(
		ctx, repo, prefix, projectCommit, stageDir, moduleDir, root,
		previous, authored, manifests, agreedAssets, locations, number, generation,
	)
	return commit, affected, err
}

// missingAgreedServicesError distinguishes a removed service from a service
// the Agreement already reserved as new code. Put the cause and recovery
// before the names so they survive the saved Build reason's length limit.
func missingAgreedServicesError(agreedNewCode, newCode []string) error {
	var missing []string
	for _, key := range newCode {
		if !slices.Contains(agreedNewCode, key) {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	reason := fmt.Sprintf(
		"The project commit is missing agreed code for existing services (%d affected). %s The affected services are %s.",
		len(missing), buildRevisionAction, strings.Join(missing, ", "),
	)
	return genhighbay.MakeDesignChangedOutside(errors.New(boundReason(reason)))
}

// buildLocationError keeps the matching packages when they fit in the saved
// setup reason. Otherwise name the services and direct the Architect to the
// per-service diagnostics that a design refresh returns.
func buildLocationError(issues map[string]error) error {
	detail := fmt.Errorf("%s %w", buildRevisionAction, importguard.JoinLocationIssues(issues))
	if boundedText(detail.Error(), maxCheckReason) {
		return genhighbay.MakeUnprocessable(detail)
	}
	keys := slices.Sorted(maps.Keys(issues))
	summary := fmt.Sprintf("%s The refresh shows details for these unresolved service locations (%d) — %s.",
		buildRevisionAction, len(keys), strings.Join(keys, ", "))
	return genhighbay.MakeUnprocessable(errors.New(boundReason(summary)))
}

// carryStudioRuntimeRequirements keeps additive requirements without replacing
// either design's pinned dependencies or the selected design's directives.
func carryStudioRuntimeRequirements(
	agreed string, runtime []byte, priorDesignDeps, nextDesignDeps map[string]string,
) (string, bool, error) {
	next, err := modfile.Parse("go.mod", []byte(agreed), nil)
	if err != nil {
		return "", false, fmt.Errorf("parse the agreed go.mod: %w", err)
	}
	previous, err := modfile.Parse("go.mod", runtime, nil)
	if err != nil {
		return "", false, fmt.Errorf("parse the current build's go.mod: %w", err)
	}
	versions := make(map[string]string, len(next.Require))
	for _, req := range next.Require {
		versions[req.Mod.Path] = req.Mod.Version
	}
	changed := false
	for _, req := range previous.Require {
		module := req.Mod.Path
		if priorDesignDeps[module] != "" || nextDesignDeps[module] != "" {
			continue
		}
		if version, found := versions[module]; found {
			if semver.Compare(req.Mod.Version, version) <= 0 {
				continue
			}
			if err := next.AddRequire(module, req.Mod.Version); err != nil {
				return "", false, err
			}
		} else {
			next.AddNewRequire(module, req.Mod.Version, req.Indirect)
		}
		changed = true
	}
	if !changed {
		return agreed, false, nil
	}
	next.Cleanup()
	return string(modfile.Format(next.Syntax)), true, nil
}

// generateStudioBase writes the agreed design and manifests, generates code
// and new service stubs, then creates the base commit object. The caller
// records it with the target before publishing a branch or preparing tests.
func (c *ControlPlane) generateStudioBase(
	ctx context.Context,
	repo, prefix, baseCommit, stageRootDir, stageModuleDir string,
	stageRoot *os.Root,
	previousDesign, agreedDesign, agreedManifests map[string]string,
	agreedAssets designeval.ModuleSource,
	locations map[string]importguard.ServiceLocation,
	buildNumber, generation int,
) (string, error) {
	generate := c.studioGenerate
	if generate == nil {
		generate = func(ctx context.Context, snapshot designeval.ModuleSnapshot) (map[string][]byte, error) {
			return c.evaluator.GenerateLocatedProject(ctx, snapshot, locations)
		}
	}
	priorAssets, err := designeval.EmbeddedDesignPaths(ctx, previousDesign, designeval.SourceFromRoot(stageRoot))
	if err != nil {
		return "", err
	}
	if err := writeBuildDesign(ctx, stageRoot, agreedDesign); err != nil {
		return "", fmt.Errorf("write agreed design into the staged base: %w", err)
	}
	if err := writeDesignAssets(ctx, stageRoot, agreedDesign, agreedAssets); err != nil {
		return "", fmt.Errorf("write agreed embedded files into the staged base: %w", err)
	}
	if err := removeUnagreedBuildEmbeds(ctx, stageRoot, agreedDesign, agreedAssets, priorAssets); err != nil {
		return "", err
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		if content, exists := agreedManifests[name]; exists {
			if err := os.WriteFile(filepath.Join(stageModuleDir, name), []byte(content), 0o600); err != nil {
				return "", fmt.Errorf("write agreed %s into the staged base: %w", name, err)
			}
		}
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(ctx, stageModuleDir, stageRoot)
	if err != nil {
		return "", fmt.Errorf("read staged base module snapshot: %w", err)
	}
	generated, err := generate(ctx, designeval.ModuleSnapshot{Files: files, Source: designeval.SourceFromRoot(stageRoot)})
	if err != nil {
		return "", fmt.Errorf("generate base contracts and clients: %w", err)
	}
	var inventory importguard.Inventory
	if raw, present := generated[importguard.InventoryPath]; present || c.studioGenerate == nil {
		inventory, err = importguard.ParseInventory(raw)
		if err != nil {
			return "", fmt.Errorf("read generated service ownership: %w", err)
		}
	}
	if _, err := genpublish.Publish(ctx, stageRoot, generated); err != nil {
		return "", fmt.Errorf("publish generated base outputs: %w", err)
	}
	for _, service := range slices.Sorted(maps.Keys(inventory)) {
		if inventory[service].Composition != importguard.HighbayComposition {
			continue
		}
		if err := ensureInitialServiceStub(stageModuleDir, service, generated); err != nil {
			return "", err
		}
	}
	indexPath := filepath.Join(stageRootDir, "base.index")
	baseBranch := testwriter.BaseBranch(buildNumber, generation)
	commit, err := commitStagedModuleTree(
		ctx, repo, prefix, baseCommit, stageModuleDir, indexPath,
		fmt.Sprintf("Synthesize Studio build base %s", baseBranch),
	)
	if err != nil {
		return "", err
	}
	return commit, nil
}

// planStudioWorkerSlots assigns slot numbers and initial handles before saving
// buildFile; syncStudioWorkerHandles refreshes exact handles after RegisterBuildRoles.
func (c *ControlPlane) planStudioWorkerSlots(
	ctx context.Context, team Team, affectedCount int,
) ([]savedBuilderWorkerSlot, error) {
	if affectedCount == 0 {
		return nil, nil
	}
	snap, err := team.ReadTeam(ctx)
	if err != nil {
		return nil, err
	}
	count := studioWorkerCount(affectedCount, snap.MaxParallelBuilders)
	if count == 1 {
		handle := "builder"
		var existingBuilders []string
		for _, r := range snap.Roles {
			if r.Role == "builder" && r.Handle != "" {
				existingBuilders = append(existingBuilders, r.Handle)
			}
		}
		if len(existingBuilders) == 1 {
			handle = existingBuilders[0]
		} else if sfx := teamIDSuffix(snap); sfx != "" {
			handle = "builder-" + sfx
		}
		return []savedBuilderWorkerSlot{{Slot: 0, Handle: handle}}, nil
	}
	suffix := teamIDSuffix(snap)
	slots := make([]savedBuilderWorkerSlot, count)
	for i := 0; i < count; i++ {
		slot := i + 1
		handle := fmt.Sprintf("builder-%d", slot)
		if suffix != "" {
			handle = fmt.Sprintf("builder-%d-%s", slot, suffix)
		}
		slots[i] = savedBuilderWorkerSlot{Slot: slot, Handle: handle}
	}
	return slots, nil
}

// syncStudioWorkerHandles updates saved WorkerSlots and active Slice WorkerHandles
// with the exact handles persisted by Team.RegisterBuildRoles.
func (c *ControlPlane) syncStudioWorkerHandles(ctx context.Context, team Team, attemptID string) error {
	snap, err := team.ReadTeam(ctx)
	if err != nil {
		return err
	}
	var handles []string
	for _, r := range snap.Roles {
		if r.Role == "builder" && r.Handle != "" {
			handles = append(handles, r.Handle)
		}
	}
	if len(handles) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found || saved.AttemptID != attemptID || len(handles) != len(saved.WorkerSlots) {
		return err
	}
	slotHandle := make(map[int]string, len(saved.WorkerSlots))
	changed := false
	for i := range saved.WorkerSlots {
		if saved.WorkerSlots[i].Handle != handles[i] {
			saved.WorkerSlots[i].Handle = handles[i]
			changed = true
		}
		slotHandle[saved.WorkerSlots[i].Slot] = handles[i]
	}
	for i := range saved.Slices {
		if h, ok := slotHandle[saved.Slices[i].WorkerSlot]; ok && saved.Slices[i].WorkerHandle != h {
			saved.Slices[i].WorkerHandle = h
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return c.cards.saveOpenBuild(saved)
}
