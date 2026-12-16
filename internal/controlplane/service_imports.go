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

// serviceImportsFile stays with the check output for later review.
const serviceImportsFile = "service-imports.json"

// captureServiceImports scans the exact baseline or candidate before design
// regeneration and testing. A module without a generated inventory supplies
// no exceptions. The original-test proof combines two trees and never calls it.
func captureServiceImports(ctx context.Context, snapshot string) error {
	raw, found, err := readNoFollow(snapshot, importguard.InventoryPath)
	if errors.Is(err, os.ErrNotExist) {
		// The module has no gen directory.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", importguard.InventoryPath, err)
	}
	if !found {
		return nil
	}
	inventory, err := importguard.ParseInventory(raw)
	if err != nil {
		return err
	}
	findings, err := importguard.ScanServiceSources(ctx, snapshot, inventory)
	if err != nil {
		return fmt.Errorf("check committed service imports: %w", err)
	}
	if len(findings) == 0 {
		return nil
	}

	// Publish the evidence before lending a copy of the module to the helper.
	dir := filepath.Dir(snapshot)
	name := filepath.Join(dir, serviceImportsFile)
	file, err := os.OpenFile(name+".tmp", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(file).Encode(findings), file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("save checked service imports: %w", err)
	}
	if err := os.Rename(file.Name(), name); err != nil {
		return err
	}
	return syncDir(dir)
}

// readServiceImports returns no issues for an earlier check or one with no
// findings. A damaged or linked record cannot supply approval evidence.
func readServiceImports(dir string) ([]importguard.SourceFinding, error) {
	data, found, err := readNoFollow(dir, serviceImportsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !found {
		return nil, err
	}
	var findings []importguard.SourceFinding
	if err := json.Unmarshal(data, &findings); err != nil {
		return nil, fmt.Errorf("read checked service imports: %w", err)
	}
	if len(findings) == 0 {
		return nil, errors.New("saved service import evidence contains no findings")
	}
	return findings, nil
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
	return readServiceImports(filepath.Join(c.checkWorkDir, opID))
}

// reportServiceImports puts every finding ahead of the Go logs. Refuse to
// proceed if the owner could not read the entire list through ReadCheckOutput.
func (op *checkOperation) reportServiceImports() error {
	findings, err := readServiceImports(op.dir)
	if err != nil {
		return err
	}
	for _, finding := range findings {
		fmt.Fprintf(op.out, "Service import %q: %s\n", finding.File, finding.Message)
		if op.out.dropped > 0 {
			return errors.New("the complete list of service import findings could not be saved in the check output")
		}
	}
	return nil
}
