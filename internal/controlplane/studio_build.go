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
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/testwriter"
)

const (
	// buildRolesTestWriterOnly records a Studio build where |S| == 0 and only
	// finished Flows or Concrete Examples changed, admitting only the Tester copy.
	buildRolesTestWriterOnly = "test_writer_only"
)

// isStudioBuildCard reports whether record carries an evaluated 4-layer System
// Studio topology whose build is governed by highbay/base-<n>-g<k> and slices.
func isStudioBuildCard(record storedChangeCard) bool {
	return record.systemEval != nil && len(record.systemEval.ServiceContracts) > 0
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
func studioFlowsOrExamplesChanged(beforeEval *designeval.SystemEvaluation, record storedChangeCard) bool {
	if beforeEval == nil {
		return true
	}
	afterEval := record.systemEval
	if afterEval == nil {
		return false
	}
	completeBefore := make(map[string]*genhighbay.StudioFlow, len(beforeEval.Flows))
	for _, f := range beforeEval.Flows {
		if f != nil && f.Complete {
			completeBefore[f.Key] = f
		}
	}
	completeAfter := make(map[string]*genhighbay.StudioFlow, len(afterEval.Flows))
	for _, f := range afterEval.Flows {
		if f != nil && f.Complete {
			completeAfter[f.Key] = f
		}
	}
	if len(completeBefore) != len(completeAfter) {
		return true
	}
	for key, afterFlow := range completeAfter {
		beforeFlow, existed := completeBefore[key]
		if !existed || !sameFinishedFlowStructure(beforeFlow, afterFlow) || !sameFlowExamples(beforeFlow.Examples, afterFlow.Examples) {
			return true
		}
	}
	return false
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

// exportCommitToDir materializes commit's tree into destDir using a private
// GIT_INDEX_FILE without touching repo's index or working tree.
func exportCommitToDir(ctx context.Context, repo, commit, indexPath, destDir string) error {
	if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "read-tree", commit); err != nil {
		return err
	}
	prefix := destDir
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	_, err := runGitWithIndex(ctx, repo, indexPath, nil, "checkout-index", "-a", "-f", "--prefix="+prefix)
	return err
}

// commitStagedModuleTree updates prefix inside baseCommit's tree with the files
// in stageModuleDir via a private GIT_INDEX_FILE and creates a commit parented
// on baseCommit without mutating repo's working tree or real index.
func commitStagedModuleTree(
	ctx context.Context,
	repo, prefix, baseCommit, stageModuleDir, indexPath, message string,
) (string, error) {
	if _, err := runGitWithIndex(ctx, repo, indexPath, nil, "read-tree", baseCommit); err != nil {
		return "", err
	}
	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(prefix, "\\", "/")), "/")
	if cleanPrefix == "." {
		cleanPrefix = ""
	}
	lsOut, err := runGitWithIndex(ctx, repo, indexPath, nil, "ls-files", "-z")
	if err != nil {
		return "", err
	}
	existing := make(map[string]bool)
	for _, entry := range strings.Split(strings.TrimSuffix(lsOut, "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		if cleanPrefix == "" || strings.HasPrefix(entry, cleanPrefix+"/") {
			existing[entry] = true
		}
	}

	present := make(map[string]bool)
	walkErr := filepath.WalkDir(stageModuleDir, func(full string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".highbay") || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(stageModuleDir, full)
		if rErr != nil {
			return rErr
		}
		repoRel := filepath.ToSlash(rel)
		if cleanPrefix != "" {
			repoRel = cleanPrefix + "/" + repoRel
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, lErr := os.Readlink(full)
			if lErr != nil {
				return lErr
			}
			present[repoRel] = true
			blob, hErr := runGitWithIndex(ctx, repo, indexPath, []byte(target), "hash-object", "-w", "--stdin")
			if hErr != nil {
				return hErr
			}
			_, uErr := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--add", "--cacheinfo", "120000,"+blob+","+repoRel)
			return uErr
		case d.Type().IsRegular():
			info, iErr := d.Info()
			if iErr != nil {
				return iErr
			}
			mode := "100644"
			if info.Mode()&0o111 != 0 {
				mode = "100755"
			}
			present[repoRel] = true
			blob, hErr := runGitWithIndex(ctx, repo, indexPath, nil, "hash-object", "-w", "--", full)
			if hErr != nil {
				return hErr
			}
			_, uErr := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--add", "--cacheinfo", mode+","+blob+","+repoRel)
			return uErr
		default:
			return nil
		}
	})
	if walkErr != nil {
		return "", walkErr
	}

	for oldPath := range existing {
		if !present[oldPath] {
			if _, rmErr := runGitWithIndex(ctx, repo, indexPath, nil, "update-index", "--force-remove", "--", oldPath); rmErr != nil {
				return "", rmErr
			}
		}
	}
	treeOID, err := runGitWithIndex(ctx, repo, indexPath, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return runGitWithIndex(ctx, repo, indexPath, nil, "commit-tree", "--no-gpg-sign", treeOID, "-p", baseCommit, "-m", message)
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

// startStudioBuild executes StartBuild for a confirmed 4-layer System Studio
// Change Card while the caller holds all Builder slot turns and workingCopyTurn.
func (c *ControlPlane) startStudioBuild(
	work, accepted context.Context,
	span trace.Span,
	team Team,
	principal Principal,
	p *genhighbay.StartBuildPayload,
	turn *queuedBuild,
	record storedChangeCard,
	checkedHistory *madeFromSnapshot,
	open buildFile,
	openFound bool,
	openProgress *genhighbay.StartedBuild,
	source testSource,
	workspace, repo, prefix, preflightTip, base string,
	number int,
	releaseTurns func(),
) (result *genhighbay.StartBuildResult, resultErr error) {
	projectBranch, local, err := checkedOutBranch(work, repo)
	if err != nil {
		return nil, recordBuildError(span, err, "read the target project branch")
	}
	if !local {
		projectBranch = ""
	}
	agreedFiles, err := c.cards.readDesignCommit(work, record.designCommit)
	if err != nil {
		return nil, failGenerateFault(span, "the agreed revision's saved design could not be read", err)
	}
	agreedDesign, agreedManifests := splitAuthoredAndManifests(agreedFiles)
	stageRootDir, err := os.MkdirTemp(c.cards.dir, "studio-base-*")
	if err != nil {
		return nil, recordBuildError(span, fmt.Errorf("create Studio base staging directory: %w", err), "stage studio base")
	}
	defer func() {
		if rmErr := os.RemoveAll(stageRootDir); rmErr != nil {
			span.RecordError(rmErr)
		}
	}()

	checkoutDir := filepath.Join(stageRootDir, "tree")
	if err := os.MkdirAll(checkoutDir, 0o700); err != nil {
		return nil, recordBuildError(span, err, "prepare studio base tree")
	}
	if err := exportCommitToDir(work, repo, base, filepath.Join(stageRootDir, "export.index"), checkoutDir); err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "export base commit")
	}
	stageModuleDir := filepath.Join(checkoutDir, filepath.FromSlash(prefix))
	if err := os.MkdirAll(stageModuleDir, 0o700); err != nil {
		return nil, recordBuildError(span, err, "prepare staged module directory")
	}

	var (
		beforeAuthored map[string]string
		beforeEval     *designeval.SystemEvaluation
	)
	stageRoot, err := os.OpenRoot(stageModuleDir)
	if err != nil {
		return nil, recordBuildError(span, err, "open staged module root")
	}
	beforeAuthored, beforeManifests, readBeforeErr := designeval.ReadSystemDesignFromRoot(stageRoot)
	if readBeforeErr != nil {
		return nil, recordBuildError(span, errors.Join(readBeforeErr, stageRoot.Close()), "read base system design")
	}
	if len(beforeAuthored) > 0 && beforeManifests["go.mod"] != "" {
		evalRes, evalErr := c.evaluator.EvaluateSystem(work, beforeAuthored, beforeManifests)
		if evalErr == nil && evalRes.Outcome != designeval.OutcomeFailed {
			beforeEval = evalRes
		}
	}

	affected := designeval.AffectedServices(beforeEval, record.systemEval, beforeAuthored, agreedDesign)
	flowsChanged := studioFlowsOrExamplesChanged(beforeEval, record)
	if len(affected) == 0 && !flowsChanged {
		if closeErr := stageRoot.Close(); closeErr != nil {
			span.RecordError(closeErr)
		}
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"No service contracts, specifications, flows, or examples changed from the base commit; revise the Change Card before starting a build.",
		))
	}
	if len(affected) == 0 && source == testSourceStoredEvaluator {
		if closeErr := stageRoot.Close(); closeErr != nil {
			span.RecordError(closeErr)
		}
		return nil, genhighbay.MakeUnprocessable(errors.New(
			"Only Flows or Examples changed and this project uses operator-stored verification tests, so no worker has changes to build.",
		))
	}

	if agreedSum := agreedManifests["go.sum"]; agreedSum != "" {
		// Code generation runs with -mod=readonly. Keep sums from the
		// checkout and add the ones required by the evaluated design.
		lines := strings.FieldsFunc(beforeManifests["go.sum"]+"\n"+agreedSum, func(r rune) bool {
			return r == '\n'
		})
		slices.Sort(lines)
		agreedManifests["go.sum"] = strings.Join(slices.Compact(lines), "\n") + "\n"
	}
	g0Commit, genErr := c.synthesizeStudioBaseZero(
		work, repo, prefix, base, stageRootDir, stageModuleDir, stageRoot,
		agreedDesign, agreedManifests, record.systemEval, number,
	)
	if closeErr := stageRoot.Close(); closeErr != nil && genErr == nil {
		genErr = closeErr
	}
	if genErr != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, genErr), "synthesize Studio base g0")
	}

	slots, err := c.planStudioWorkerSlots(work, team, len(affected))
	if err != nil {
		return nil, recordBuildError(span, buildStartError(work, workspace, err), "plan Studio worker slots")
	}

	// Inspect target Builder slot copies and Tester copy before saving buildFile.
	builderExisting := make([]bool, len(slots))
	for i, sl := range slots {
		role := testwriter.BuilderSlotRole(sl.Slot)
		sliceBranch := testwriter.SliceBranch(number, affected[i])
		_, existed, inspectErr := testwriter.InspectCopy(work, workspace, role, sliceBranch)
		if inspectErr != nil {
			return nil, recordBuildError(span, buildStartError(work, workspace, inspectErr), "inspect slice builder copy")
		}
		builderExisting[i] = existed
	}
	var testsExisted bool
	if source != testSourceStoredEvaluator {
		_, testsExisted, err = testwriter.InspectCopy(
			work, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(number),
		)
		if err != nil {
			return nil, recordBuildError(span, buildStartError(work, workspace, err), "inspect test-writer copy")
		}
	}

	attemptID, err := newStudioAttemptID()
	if err != nil {
		return nil, recordBuildError(span, err, "generate attempt ID")
	}

	testOnly := len(affected) == 0
	var roles string
	switch {
	case testOnly:
		roles = buildRolesTestWriterOnly
	case source == testSourceStoredEvaluator:
		roles = buildRolesBuilderOnly
	default:
		roles = buildRolesBuilderAndTestWriter
	}

	sliceItems := make([]sliceAssignment, len(affected))
	for i, svc := range affected {
		if i < len(slots) {
			sliceItems[i] = sliceAssignment{
				ServiceKey:     svc,
				State:          "active",
				WorkerSlot:     slots[i].Slot,
				WorkerHandle:   slots[i].Handle,
				BaseGeneration: 0,
			}
		} else {
			sliceItems[i] = sliceAssignment{
				ServiceKey:     svc,
				State:          "queued",
				WorkerSlot:     -1,
				BaseGeneration: 0,
			}
		}
	}

	assembled := ""
	if testOnly {
		assembled = g0Commit
	}

	var saveChoices func() error
	if len(p.Choices) > 0 {
		saveChoices, err = team.PrepareAgentChoices(work, p.Choices)
		if err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	if turn != nil {
		qErr := c.checkQueueTurn(*turn)
		if qErr == nil {
			qErr = checkProjectTip(work, repo, preflightTip)
		}
		if qErr != nil {
			c.mu.Unlock()
			span.AddEvent("queue_turn_changed")
			return nil, qErr
		}
	}
	rechecked, err := c.buildableCard(principal, p.ChangeID, p.RequestRevision)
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
	current, currentFound, err := c.cards.loadOpenBuild()
	if err != nil {
		c.mu.Unlock()
		return nil, recordBuildError(span, err, "check the open build before save")
	}
	if currentFound != openFound || currentFound && (current.ChangeID != open.ChangeID || !current.StartedAt.Equal(open.StartedAt)) {
		c.mu.Unlock()
		return nil, genhighbay.MakeConflict(errors.New("The open build changed while this start was being prepared. Read get_build and decide again."))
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
	if currentFound {
		currentProgress, pErr := startedBuild(heldBuild{file: current, inForce: buildInForce(current, rechecked), storedEvaluator: c.storedEvaluator()}, openProgress.Taking)
		if pErr != nil {
			c.mu.Unlock()
			return nil, pErr
		}
		if pErr := checkBuildReplacement(p, current, currentProgress); pErr != nil {
			c.mu.Unlock()
			return nil, pErr
		}
	}

	saved := buildFile{
		ChangeID:        p.ChangeID,
		RequestRevision: p.RequestRevision,
		StartedAt:       time.Now().UTC(),
		Number:          number,
		Targets: []publishedBuildTarget{{
			buildTarget: buildTarget{
				ID: attemptID, DesignCommit: rechecked.designCommit, ProjectCommit: base,
				ProjectBranch: projectBranch, Cause: buildTargetAgreement,
				Agreements: []buildAgreement{{ChangeID: p.ChangeID, RequestRevision: p.RequestRevision}},
			},
			BaseCommit: g0Commit,
		}},
		TargetSetup:        buildTargetSetup{State: "preparing"},
		Base:               base,
		MadeFrom:           *rechecked.madeFrom,
		Roles:              roles,
		Stories:            cloneStorySummaries(rechecked.stories),
		DesignCommit:       rechecked.designCommit,
		TestWriter:         testWriterAssignment{State: testsAssigned},
		Answers:            confirmedAnswers(rechecked.card),
		Examples:           append([]*genhighbay.AcceptanceExample{}, rechecked.card.Examples...),
		PreservedBehaviors: append([]string{}, rechecked.card.PreservedBehaviors...),
		StudioBuild:        true,
		AttemptID:          attemptID,
		BaseGeneration:     0,
		BaseCommits:        map[int]string{0: g0Commit},
		DesignDeps:         maps.Clone(rechecked.designDeps),
		WorkerSlots:        slots,
		Slices:             sliceItems,
		AssembledCommit:    assembled,
		TestWriterOnly:     testOnly,
	}
	progress, err := startedBuild(heldBuild{
		file: saved, record: rechecked, inForce: true, storedEvaluator: c.storedEvaluator(),
	}, genhighbay.NewBuildDispositionBuilding(&genhighbay.BuildBuilding{}))
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if saveChoices != nil {
		if err := saveChoices(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	err = c.cards.saveOpenBuild(saved)
	if err == nil {
		if queueErr := c.dequeueStarted(p.ChangeID); queueErr != nil {
			span.RecordError(queueErr)
		}
	}
	c.mu.Unlock()
	if err != nil {
		return nil, recordBuildError(span, err, "save Studio build")
	}
	setupStep := "prepare_base"
	defer func() {
		outcome := buildTargetSetup{State: "ready"}
		if resultErr != nil {
			outcome = buildTargetSetup{State: "stopped", Step: setupStep, Reason: boundedBuildReason(resultErr.Error())}
		} else if unavailable, ok := result.Team.AsUnavailable(); ok {
			outcome = buildTargetSetup{State: "stopped", Step: setupStep, Reason: string(unavailable.Step)}
		}
		if err := c.saveBuildTargetSetup(attemptID, outcome); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()

	// Publish immutable g0 and initial slice/candidate refs only after the build
	// record is durably committed so refused StartBuild calls leave zero orphan refs.
	zeroOID := strings.Repeat("0", len(g0Commit))
	baseBranch := testwriter.BaseBranch(number, 0)
	if _, refErr := runGitWrite(work, repo, "update-ref", "refs/heads/"+baseBranch, g0Commit, zeroOID); refErr != nil {
		return nil, recordBuildError(span, fmt.Errorf("record %s ref: %w", baseBranch, refErr), "record g0 ref")
	}
	for i := 0; i < len(slots) && i < len(affected); i++ {
		sliceBranch := testwriter.SliceBranch(number, affected[i])
		if _, refErr := runGitWrite(work, repo, "update-ref", "refs/heads/"+sliceBranch, g0Commit, zeroOID); refErr != nil {
			return nil, recordBuildError(span, refErr, "create initial slice branch")
		}
	}
	if testOnly {
		targetBranch := testwriter.BuilderRole.Branch(number)
		if _, refErr := runGitWrite(work, repo, "update-ref", "refs/heads/"+targetBranch, g0Commit, zeroOID); refErr != nil {
			return nil, recordBuildError(span, refErr, "point candidate branch at g0")
		}
	}

	setupStep = "prepare_workers"
	result = &genhighbay.StartBuildResult{Build: progress}

	// Materialize Builder slot working copies and Tester working copy.
	var makeErr error
	regSlots := make([]BuilderWorkerSlot, 0, len(slots))
	for i, sl := range slots {
		role := testwriter.BuilderSlotRole(sl.Slot)
		folder := filepath.Join(workspace, role.Folder, filepath.FromSlash(prefix))
		sliceBranch := testwriter.SliceBranch(saved.Number, affected[i])
		if !builderExisting[i] {
			bWC, bErr := testwriter.MakeCopy(work, workspace, role, sliceBranch, g0Commit)
			if bErr != nil {
				if makeErr == nil {
					makeErr = bErr
				}
			} else {
				builderExisting[i] = true
				folder = bWC.Project()
			}
		}
		if builderExisting[i] {
			regSlots = append(regSlots, BuilderWorkerSlot{
				Slot:       sl.Slot,
				Folder:     folder,
				ServiceKey: affected[i],
			})
		}
	}
	testsFolder := ""
	if source != testSourceStoredEvaluator {
		testsFolder = filepath.Join(workspace, testwriter.TestsRole.Folder, filepath.FromSlash(prefix))
		if !testsExisted {
			tWC, tErr := testwriter.MakeCopy(work, workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(saved.Number), g0Commit)
			if tErr != nil {
				if makeErr == nil {
					makeErr = tErr
				}
			} else {
				testsExisted = true
				testsFolder = tWC.Project()
			}
		}
	}

	var folders BuildFolders
	switch {
	case testOnly && testsExisted:
		folders = TestWriterOnly{TestWriterFolder: testsFolder}
	case !testOnly && len(regSlots) == len(slots) && (source == testSourceStoredEvaluator || testsExisted):
		twFolder := ""
		if source != testSourceStoredEvaluator {
			twFolder = testsFolder
		}
		folders = SliceBuilders{Builders: regSlots, TestWriterFolder: twFolder}
	}
	if folders != nil {
		if err := team.RegisterBuildRoles(accepted, folders); err != nil {
			span.RecordError(errors.New("saved Studio build roles could not be registered"))
			span.SetStatus(codes.Error, "register saved Studio build roles")
			result.Team = buildAgainTeamOutcome()
			return result, nil
		}
		if err := c.syncStudioWorkerHandles(accepted, team, saved.AttemptID); err != nil {
			span.RecordError(err)
		}
	}
	if makeErr != nil {
		span.RecordError(makeErr)
		span.SetStatus(codes.Error, "make Studio working copy")
		result.Team = buildAgainTeamOutcome()
		return result, nil
	}

	releaseTurns()
	if accepted.Err() != nil {
		result.Team = buildAgainTeamOutcome()
		return result, nil
	}
	prepared, err := team.StartAgents(accepted, nil)
	result.Team = buildTeamOutcome(prepared, err)
	return result, nil
}

// synthesizeStudioBaseZero writes the agreed design and the build's module
// manifests, generates code, scaffolds initial service.go stubs for brand-new
// services, and creates the g0 commit object with parent baseCommit (which
// startStudioBuild publishes to refs/heads/highbay/base-<n>-g0 after saving
// buildFile). The eval/ test suite is prepared later by testwriter.Checker.Prepare
// when the Tester starts its assignment against g0.
func (c *ControlPlane) synthesizeStudioBaseZero(
	ctx context.Context,
	repo, prefix, baseCommit, stageRootDir, stageModuleDir string,
	stageRoot *os.Root,
	agreedDesign, agreedManifests map[string]string,
	sysEval *designeval.SystemEvaluation,
	buildNumber int,
) (string, error) {
	if err := writeBuildDesign(ctx, stageRoot, agreedDesign); err != nil {
		return "", fmt.Errorf("write agreed 4-layer design into g0 staging tree: %w", err)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		if content, exists := agreedManifests[name]; exists {
			if err := os.WriteFile(filepath.Join(stageModuleDir, name), []byte(content), 0o600); err != nil {
				return "", fmt.Errorf("write agreed %s into g0 staging tree: %w", name, err)
			}
		}
	}
	files, err := designeval.ReadModuleSnapshotFromRoot(stageModuleDir, stageRoot)
	if err != nil {
		return "", fmt.Errorf("read staged g0 module snapshot: %w", err)
	}
	generate := c.studioGenerate
	if generate == nil {
		generate = c.evaluator.Generate
	}
	generated, err := generate(ctx, files)
	if err != nil {
		return "", fmt.Errorf("generate g0 contracts and clients: %w", err)
	}
	if _, err := genpublish.Publish(ctx, stageRoot, generated); err != nil {
		return "", fmt.Errorf("publish g0 generated outputs: %w", err)
	}
	for _, sc := range sysEval.ServiceContracts {
		if sc == nil || sc.ServiceKey == "" {
			continue
		}
		if err := ensureInitialServiceStub(stageModuleDir, sc.ServiceKey, generated); err != nil {
			return "", err
		}
	}
	indexPath := filepath.Join(stageRootDir, "g0.index")
	baseBranch := testwriter.BaseBranch(buildNumber, 0)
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
