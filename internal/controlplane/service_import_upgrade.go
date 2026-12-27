// This file completes the import check for modules whose tests passed before
// Highbay recorded import evidence. Existing test output and its ID stay valid.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
)

// needsImportScan identifies a passing baseline saved by an earlier server,
// including a review saved before it recorded whether migration is available.
func (saved savedAdoption) needsImportScan() bool {
	return saved.Baseline != nil && saved.Baseline.State == "passed" &&
		(saved.ImportScan.needsStaticScan(saved.BaselineTarget.Class) ||
			saved.ServiceImports != nil && saved.ServiceImports.Migration.Kind() == "")
}

// needsStaticScan reclassifies previous Goa checks that could not establish
// whether modular services had a linked Model. It uses the exact tested commit
// and never evaluates the design. Remove the old outcomes once no supported
// upgrade can reopen a baseline saved by those writers.
func (outcome importScanOutcome) needsStaticScan(class repoclass.Class) bool {
	switch outcome {
	case legacyNoImportInventory, legacyNoServiceDesign:
		return class.IsGoa()
	case importsChecked, noServiceBoundaries, needsDesignInventory:
		return false
	default:
		return true
	}
}

// resumeAdoptionImports checks a previous pass before queued requests resume.
// A different checkout waits until that exact module is selected again.
func (c *ControlPlane) resumeAdoptionImports() error {
	if c.checkWorkDir == "" {
		return nil
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	saved, err := c.cards.loadAdoption()
	if err != nil || !saved.needsImportScan() {
		return err
	}
	// This recovery runs outside any request; the first-use check bounds
	// its own Git reads.
	if established, err := c.firstUseEnded(context.Background()); err != nil || established {
		return err
	}
	_, err = c.saveCheckedAdoption(saved)
	return err
}

// baselineImports reuses the operation's own scan, including one captured
// during a repair. Only older checks need a fresh static scan of the exact
// commit, and only while the original project directory is still bound.
func (c *ControlPlane) baselineImports(saved savedAdoption) (serviceImportScan, error) {
	check := saved.Baseline
	if !opIDPattern.MatchString(check.OpID) || c.checkWorkDir == "" {
		return serviceImportScan{}, errors.New("missing service import check operation")
	}
	dir := filepath.Join(c.checkWorkDir, check.OpID)
	scan, err := readServiceImports(dir)
	if err != nil || !scan.Outcome.needsStaticScan(saved.BaselineTarget.Class) {
		return scan, err
	}
	ctx, cancel := c.checkDeadline(c.serverCtx)
	defer cancel()
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return serviceImportScan{}, err
	}
	if !c.sameAdoptionTarget(saved.BaselineTarget, target) || target.Commit != check.Commit || target.Module != check.ModulePath {
		return serviceImportScan{}, genhighbay.MakeConflict(errors.New("The tested project or commit changed. Review the current project before continuing."))
	}
	if err := validateAdoptionCommit(insp, target, check.Commit); err != nil {
		return serviceImportScan{}, err
	}
	scan, err = scanCommittedImports(ctx, dir, insp.GitRoot, insp.ModulePrefix, string(check.Commit))
	if err != nil {
		return serviceImportScan{}, err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return serviceImportScan{}, err
	}
	return scan, scan.publish(dir)
}

// scanCommittedImports scans commit's module exactly as committed in repo,
// from a scratch export inside dir, the checking operation's folder.
func scanCommittedImports(ctx context.Context, dir, repo, prefix, commit string) (_ serviceImportScan, retErr error) {
	snapshot, err := os.MkdirTemp(dir, "committed-module-")
	if err != nil {
		return serviceImportScan{}, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(snapshot)) }()
	if err := exportBaselineModule(ctx, repo, prefix, commit, snapshot); err != nil {
		return serviceImportScan{}, err
	}
	return scanServiceImports(ctx, snapshot)
}

// publish opens the completed operation's directory for its own update. The
// readable report becomes available before the scan that points to it.
func (scan serviceImportScan) publish(dir string) (retErr error) {
	evidence, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, evidence.Close()) }()
	return scan.publishTo(evidence)
}

// publishTo writes the report and scan in the opened operation directory.
func (scan serviceImportScan) publishTo(evidence *os.Root) error {
	if len(scan.Findings) > 0 {
		if err := scan.appendReport(evidence); err != nil {
			return err
		}
	}
	return scan.save(evidence)
}

// appendReport publishes an immutable continuation. A crash before the scan
// is saved can only replace this same report, never append it a second time.
func (scan serviceImportScan) appendReport(evidence *os.Root) error {
	return writeCheckEvidence(evidence, importReportFile, func(file *os.File) error {
		out := &capWriter{f: file, limit: maxCheckLogBytes}
		fmt.Fprintln(out)
		return errors.Join(scan.report(out), out.err)
	})
}
