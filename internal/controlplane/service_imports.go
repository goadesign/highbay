// This file records the service imports of the exact module a project owner
// checks. Only the server writes the findings, outside the trees mounted by Go.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// importScanOutcome records whether the tested module supplied service
	// ownership. The empty value means this check predates import scanning.
	importScanOutcome string

	// serviceImportScan belongs to one immutable check operation.
	serviceImportScan struct {
		Outcome  importScanOutcome           `json:"outcome"`
		Findings []importguard.SourceFinding `json:"findings,omitempty"`
	}
)

const (
	// serviceImportsFile stays with the check output for later review.
	serviceImportsFile = "service-imports.json"
	// importReportFile extends a completed check without changing its log or cursors.
	importReportFile = "service-imports.log"
	// noImportInventory means this module had no service inventory to check.
	noImportInventory importScanOutcome = "no_inventory"
	// importsChecked includes a completed scan with zero findings.
	importsChecked importScanOutcome = "checked"
)

// captureServiceImports scans source, the sealed export of the exact baseline
// or candidate, before design regeneration and testing, and saves the evidence
// in evidenceDir, the checking operation's own folder. A module without a
// generated inventory supplies no exceptions. The original-test proof combines
// two trees and never calls it.
//
// A Go file that does not parse is returned as unparsable, apart from err: Go
// rejects it too when it compiles it, so the caller keeps Go's verdict and
// fails only a passing check, which then has no import evidence. Any other
// error, such as an unreadable inventory or file, stops the check.
func captureServiceImports(ctx context.Context, source, evidenceDir string) (unparsable, err error) {
	scan, err := scanServiceImports(ctx, source)
	if file := (*importguard.UnparsableSourceError)(nil); errors.As(err, &file) {
		return err, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, scan.save(evidenceDir)
}

// scanServiceImports never follows a link or executes the project to infer
// ownership. An invalid inventory cannot be mistaken for a missing one.
func scanServiceImports(ctx context.Context, snapshot string) (serviceImportScan, error) {
	raw, found, err := readNoFollow(snapshot, importguard.InventoryPath)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !found) {
		return serviceImportScan{Outcome: noImportInventory}, nil
	}
	if err != nil {
		return serviceImportScan{}, fmt.Errorf("read %s: %w", importguard.InventoryPath, err)
	}
	inventory, err := importguard.ParseInventory(raw)
	if err != nil {
		return serviceImportScan{}, err
	}
	findings, err := importguard.ScanServiceSources(ctx, snapshot, inventory)
	if err != nil {
		return serviceImportScan{}, fmt.Errorf("check committed service imports: %w", err)
	}
	return serviceImportScan{Outcome: importsChecked, Findings: findings}, nil
}

// readServiceImports returns no issues for an earlier check or one with no
// findings. A damaged or linked record cannot supply approval evidence.
func readServiceImports(dir string) (serviceImportScan, error) {
	data, found, err := readNoFollow(dir, serviceImportsFile)
	if errors.Is(err, os.ErrNotExist) {
		return serviceImportScan{}, nil
	}
	if err != nil || !found {
		return serviceImportScan{}, err
	}
	var scan serviceImportScan
	if err := decodeObject(data, &scan); err != nil {
		return serviceImportScan{}, fmt.Errorf("read checked service imports: %w", err)
	}
	if scan.Outcome != importsChecked && (scan.Outcome != noImportInventory || len(scan.Findings) != 0) {
		return serviceImportScan{}, errors.New("saved service import evidence has an invalid outcome")
	}
	return scan, nil
}

// save publishes the completed scan atomically in the private operation directory.
func (scan serviceImportScan) save(dir string) error {
	file, err := os.CreateTemp(dir, ".service-imports-")
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(file).Encode(scan), file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("save checked service imports: %w", err)
	}
	if err := os.Rename(file.Name(), filepath.Join(dir, serviceImportsFile)); err != nil {
		return err
	}
	return syncDir(dir)
}

// report gives a new check and a previously tested commit the same wording.
func (scan serviceImportScan) report(out *capWriter) error {
	for _, finding := range scan.Findings {
		fmt.Fprintf(out, "Service import %q: %s\n", finding.File, finding.Message)
		if out.dropped > 0 {
			return errors.New("the complete list of service import findings could not be saved in the check output")
		}
	}
	return nil
}

// checkedServiceImports looks up the saved check by its operation ID.
// Missing evidence grants no exceptions, including after a server upgrade.
func (c *ControlPlane) checkedServiceImports(opID string) ([]importguard.SourceFinding, error) {
	if !opIDPattern.MatchString(opID) {
		return nil, errors.New("invalid service import check operation ID")
	}
	if c.checkWorkDir == "" {
		return nil, nil
	}
	scan, err := readServiceImports(filepath.Join(c.checkWorkDir, opID))
	return scan.Findings, err
}

// reportServiceImports puts every finding ahead of the Go logs. Refuse to
// proceed if the owner could not read the entire list through ReadCheckOutput.
func (op *checkOperation) reportServiceImports() error {
	scan, err := readServiceImports(op.dir)
	if err != nil {
		return err
	}
	return scan.report(op.out)
}
