// This file verifies a candidate and then tests it with the original test tree.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// verifyTestRepair runs both proofs against the saved candidate, recording a
// second output ID only after the candidate's own tests pass.
func (c *ControlPlane) verifyTestRepair(ctx context.Context, repair testRepairRecord) {
	candidate := *repair.Candidate
	check := c.runRepairCheck(ctx, repair, candidate.CandidateCheck.OpID, checkToolRepair)
	candidate.CandidateCheck = check
	if check.State != "passed" {
		c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) {
			current.State = "working"
			if check.State == "interrupted" {
				current.State = "interrupted"
			}
			current.Candidate = &candidate
		})
		return
	}
	originalID := newOperationID()
	candidate.OriginalTestProof = repairSetupFailure(originalID, "Checking the starting commit's original tests and fixtures.")
	candidate.OriginalTestProof.State = "running"
	c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) { current.Candidate = &candidate })
	proof := c.runRepairCheck(ctx, repair, originalID, checkToolOriginalTests)
	candidate.OriginalTestProof = proof
	c.updateTestRepair(repair.ID, "checking", func(current *testRepairRecord) {
		current.State = "working"
		if originalRepairProofComplete(proof) {
			current.State = "ready_for_approval"
		} else if proof.State == "interrupted" {
			current.State = "interrupted"
		}
		current.Candidate = &candidate
	})
}

// runRepairCheck selects a committed snapshot and delegates all Go execution
// and container cleanup to the supervised helper.
func (c *ControlPlane) runRepairCheck(
	ctx context.Context, repair testRepairRecord, opID, tool string,
) *genhighbay.RepairCheck {
	work, cancel := c.checkDeadline(ctx)
	defer cancel()
	result, err := c.runExportedModuleCheck(work, opID, tool, func(destination string) error {
		if tool == checkToolOriginalTests {
			return exportRepairProofTrees(work, repair, destination)
		}
		if err := captureRepositoryDiff(work, repair.Repo, string(repair.Target.Commit), string(repair.Candidate.Commit), filepath.Dir(destination)); err != nil {
			return err
		}
		return exportBaselineModule(work, repair.Repo, repair.Prefix, string(repair.Candidate.Commit), destination)
	})
	if err == nil {
		return result.Repair
	}
	check := repairSetupFailure(opID, validText([]byte(clipText(err.Error(), 1500))))
	if ctx.Err() != nil {
		check.State = "interrupted"
		check.Message = new("The repair check was interrupted before it produced a verdict.")
	}
	return check
}

// exportRepairProofTrees prepares the original inventory and a hybrid test
// tree. Selecting entries before writing excludes new candidate tests without
// deleting or changing any checkout.
func exportRepairProofTrees(ctx context.Context, repair testRepairRecord, destination string) error {
	original, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Target.Commit))
	if err != nil {
		return err
	}
	candidate, err := listBaselineFiles(ctx, repair.Repo, repair.Prefix, string(repair.Candidate.Commit))
	if err != nil {
		return err
	}
	baseDir, hybridDir := filepath.Join(destination, "base"), filepath.Join(destination, "hybrid")
	for _, dir := range []string{baseDir, hybridDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := exportBaselineFiles(ctx, repair.Repo, original, baseDir); err != nil {
		return err
	}
	hybrid := make([]baselineFile, 0, len(candidate))
	for _, file := range candidate {
		if repairFileCategory(file.name) != "test" {
			hybrid = append(hybrid, file)
		}
	}
	for _, file := range original {
		if repairFileCategory(file.name) == "test" {
			hybrid = append(hybrid, file)
		}
	}
	return exportBaselineFiles(ctx, repair.Repo, hybrid, hybridDir)
}

// checkRepair runs inside the same check helper used for selected baselines.
// The original proof verifies package discovery on both trees before testing.
func (op *checkOperation) checkRepair(ctx context.Context, original bool) (*genhighbay.RepairCheck, error) {
	if err := op.start(ctx); err != nil {
		return nil, err
	}
	module := "."
	var originalPackages map[string]string
	if original {
		module = "hybrid"
		if !slices.Contains(op.copy.modules, "base") {
			return nil, op.finish(errors.New("the original test snapshot has no starting Go module"))
		}
		if outcome, err := op.downloadRepairModules(ctx, "base"); err != nil || outcome != nil {
			return outcome, op.finish(err)
		}
		var err error
		originalPackages, err = op.repairTestPackages(ctx, "base")
		if err != nil {
			return repairSetupFailure(op.id, "Highbay could not identify the starting commit's original test packages."), op.finish(err)
		}
	}
	if !slices.Contains(op.copy.modules, module) {
		return nil, op.finish(errors.New("the repair snapshot has no selected Go module"))
	}
	if outcome, err := op.downloadRepairModules(ctx, module); err != nil || outcome != nil {
		return outcome, op.finish(err)
	}
	var expected []string
	if original {
		hybridPackages, err := op.repairTestPackages(ctx, module)
		if err != nil {
			return nil, op.finish(err)
		}
		for rel := range originalPackages {
			name, found := hybridPackages[rel]
			if !found {
				return repairSetupFailure(op.id, "The candidate no longer discovers an original test package. Read the package discovery output."), op.finish(nil)
			}
			expected = append(expected, name)
		}
	}
	events := &repairTestEvents{}
	op.inspectOutput = events
	_, passed, err := op.runGo(ctx, module, "test", "none", false, []string{"GOPROXY=off"},
		"test", "-count=1", "-json", "./...")
	op.inspectOutput = nil
	if err != nil {
		return nil, op.finish(err)
	}
	result := events.outcome(op.id, passed)
	for _, name := range expected {
		if !slices.Contains(result.Packages, name) {
			return repairSetupFailure(op.id, "Go did not report a result for every original test package."), op.finish(nil)
		}
	}
	return &result.Check, op.finish(nil)
}

// downloadRepairModules separates dependency preparation from test outcomes.
func (op *checkOperation) downloadRepairModules(ctx context.Context, module string) (*genhighbay.RepairCheck, error) {
	_, ok, err := op.runGo(ctx, module, "download", "bridge", true, op.goProxyEnv, "mod", "download", "all")
	if err != nil {
		return nil, err
	}
	if !ok {
		return repairSetupFailure(op.id, "Highbay could not prepare this snapshot's Go dependencies. Read the check output."), nil
	}
	return nil, nil
}

// repairTestPackages discovers Go test directories within this module under
// the same toolchain and environment the proof uses. It compares relative
// paths so changed module imports still receive an actual build verdict.
func (op *checkOperation) repairTestPackages(ctx context.Context, module string) (map[string]string, error) {
	capture := &cappedBuffer{limit: gitReadMaxOutput}
	op.inspectOutput = capture
	_, passed, err := op.runGo(ctx, module, "inventory", "none", true, []string{"GOPROXY=off"},
		"list", "-e", "-json=Dir,ImportPath,TestGoFiles,XTestGoFiles,InvalidGoFiles", "./...")
	op.inspectOutput = nil
	if err != nil {
		return nil, err
	}
	if !passed || capture.overflow {
		return nil, errors.New("Go did not produce a complete test package inventory")
	}
	decoder := json.NewDecoder(bytes.NewReader(capture.buf.Bytes()))
	root := filepath.Join(op.grantRoot, filepath.FromSlash(op.moduleGrantRel(module)))
	packages := make(map[string]string)
	for {
		var pkg struct {
			Dir, ImportPath                           string
			TestGoFiles, XTestGoFiles, InvalidGoFiles []string
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode Go test discovery: %w", err)
		}
		if len(pkg.TestGoFiles)+len(pkg.XTestGoFiles) == 0 &&
			!slices.ContainsFunc(pkg.InvalidGoFiles, func(name string) bool { return strings.HasSuffix(name, "_test.go") }) {
			continue
		}
		rel, err := filepath.Rel(root, pkg.Dir)
		if err != nil || !filepath.IsLocal(rel) || pkg.ImportPath == "" {
			return nil, errors.New("Go did not resolve a test package inside the selected module")
		}
		packages[path.Clean(filepath.ToSlash(rel))] = pkg.ImportPath
	}
	return packages, nil
}

// repairSetupFailure means there is no completed verdict to approve.
func repairSetupFailure(id, detail string) *genhighbay.RepairCheck {
	return &genhighbay.RepairCheck{
		OpID: id, State: "setup_failed", Message: &detail,
		FailedPackages: []*genhighbay.TestPackageFailure{}, BuildFailedPackages: []string{},
	}
}
