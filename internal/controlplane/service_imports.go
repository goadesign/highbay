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
	"time"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// importScanOutcome records whether the tested module supplied service
	// ownership. The empty value means this check predates import scanning.
	importScanOutcome string

	// serviceImportScan belongs to one immutable check operation.
	serviceImportScan struct {
		Outcome  importScanOutcome           `json:"outcome"`
		Findings []importguard.SourceFinding `json:"findings,omitempty"`
		// Generation protects evaluation files until the commands are known
		// stopped. A completed scan and a generation never coexist.
		Generation *serviceImportGeneration `json:"generation,omitempty"`
	}

	// serviceImportGeneration binds a possibly running check to its passed
	// baseline's operation directory. Its target comes from that baseline.
	serviceImportGeneration struct {
		// ID identifies this attempt when the owner confirms its commands stopped.
		ID string `json:"id"`
		// StartedAt gives the owner the earliest time its commands could start.
		StartedAt time.Time `json:"started_at"`
		// Confirmed records the owner's decision before temporary files are removed.
		Confirmed bool `json:"confirmed,omitempty"`
	}
)

const (
	// serviceImportsFile stays with the check output for later review.
	serviceImportsFile = "service-imports.json"
	// importReportFile extends a completed check without changing its log or cursors.
	importReportFile = "service-imports.log"
	// legacyNoImportInventory did not distinguish a missing design from an unindexed one.
	legacyNoImportInventory importScanOutcome = "no_inventory"
	// legacyNoServiceDesign inferred absence from the old diagram directory check.
	legacyNoServiceDesign importScanOutcome = "no_service_design"
	// noServiceBoundaries records a non-modular design or an authorized check
	// that found no Model bindings to modular services in the checked commit.
	noServiceBoundaries importScanOutcome = "no_service_boundaries"
	// needsDesignInventory requires an owner's Start before the generator runs.
	needsDesignInventory importScanOutcome = "needs_design"
	// importsChecked includes a completed scan with zero findings.
	importsChecked importScanOutcome = "checked"
)

// captureServiceImports scans source, the sealed export of the exact baseline
// or candidate, before design regeneration and testing, and saves the evidence
// in evidence, the held operation's own folder. A module without a
// generated inventory supplies no exceptions. The original-test proof combines
// two trees and never calls it.
//
// A Go file that does not parse is returned as unparsable, apart from err: Go
// rejects it too when it compiles it, so the caller keeps Go's verdict and
// fails only a passing check, which then has no import evidence. Any other
// error, such as an unreadable inventory or file, stops the check.
func captureServiceImports(ctx context.Context, source string, evidence *os.Root) (unparsable, err error) {
	scan, err := scanServiceImports(ctx, source)
	if file := (*importguard.UnparsableSourceError)(nil); errors.As(err, &file) {
		return err, nil
	}
	if err != nil {
		return nil, err
	}
	return nil, scan.save(evidence)
}

// scanServiceImports never follows a link or executes the project to infer
// ownership. An invalid inventory cannot be mistaken for a missing one.
func scanServiceImports(ctx context.Context, snapshot string) (serviceImportScan, error) {
	raw, found, err := readNoFollow(snapshot, importguard.InventoryPath)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !found) {
		// Modular service sources need the authorized design check. A
		// missing diagram directory does not rule out linked Model code.
		info, err := os.Lstat(filepath.Join(snapshot, "services"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return serviceImportScan{}, err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return serviceImportScan{}, errors.New("the services directory is a symbolic link")
		}
		if err == nil && info.IsDir() {
			root, err := os.OpenRoot(snapshot)
			if err != nil {
				return serviceImportScan{}, err
			}
			modular, err := designeval.HasModularServiceDesignFromRoot(root)
			if err := errors.Join(err, root.Close()); err != nil {
				return serviceImportScan{}, err
			}
			if modular {
				return serviceImportScan{Outcome: needsDesignInventory}, nil
			}
		}
		return serviceImportScan{Outcome: noServiceBoundaries}, nil
	}
	if err != nil {
		return serviceImportScan{}, fmt.Errorf("read %s: %w", importguard.InventoryPath, err)
	}
	root, err := os.OpenRoot(snapshot)
	if err != nil {
		return serviceImportScan{}, err
	}
	entryDir, err := repoclass.GoaDesignEntryFromSource(ctx, designeval.SourceFromRoot(root))
	if errors.Is(err, repoclass.ErrNoGoaDesignEntry) {
		entryDir, err = repoclass.StandardDesignDir, nil
	}
	if err := errors.Join(err, root.Close()); err != nil {
		return serviceImportScan{}, err
	}
	return checkServiceSources(ctx, snapshot, entryDir, raw)
}

// checkServiceSources applies the same rules to a published inventory and
// one generated in private for the first design request.
func checkServiceSources(ctx context.Context, snapshot, entryDir string, raw []byte) (serviceImportScan, error) {
	inventory, err := importguard.ParseInventory(raw)
	if err != nil {
		return serviceImportScan{}, err
	}
	findings, err := importguard.ScanServiceSources(ctx, snapshot, entryDir, inventory)
	if err != nil {
		return serviceImportScan{}, fmt.Errorf("check committed service imports: %w", err)
	}
	return serviceImportScan{Outcome: importsChecked, Findings: findings}, nil
}

// readServiceImports returns no issues for an earlier check or one with no
// findings. A damaged or linked record cannot supply approval evidence.
func readServiceImports(dir string) (serviceImportScan, error) {
	fd, err := openDirNoFollow(dir, ".")
	if errors.Is(err, os.ErrNotExist) {
		return serviceImportScan{}, nil
	}
	if err != nil {
		return serviceImportScan{}, err
	}
	scan, err := readServiceImportsAt(fd)
	return scan, errors.Join(err, unix.Close(fd))
}

// readServiceImportsAt decodes the operation's import record without
// following a file link or reopening the operation by name.
func readServiceImportsAt(fd int) (serviceImportScan, error) {
	data, found, err := readAtNoFollow(fd, serviceImportsFile)
	if err != nil || !found {
		return serviceImportScan{}, err
	}
	var scan serviceImportScan
	if err := decodeObject(data, &scan); err != nil {
		return serviceImportScan{}, fmt.Errorf("read checked service imports: %w", err)
	}
	if scan.Generation != nil && (scan.Outcome != needsDesignInventory ||
		!opIDPattern.MatchString(scan.Generation.ID) || scan.Generation.StartedAt.IsZero()) {
		return serviceImportScan{}, errors.New("saved service import generation has an invalid outcome, ID, or start time")
	}
	switch scan.Outcome {
	case importsChecked:
		return scan, nil
	case legacyNoImportInventory, legacyNoServiceDesign, noServiceBoundaries, needsDesignInventory:
		if len(scan.Findings) == 0 {
			return scan, nil
		}
	}
	return serviceImportScan{}, errors.New("saved service import evidence has an invalid outcome")
}

// finishedDesignCheck reports whether the operation already saved its result.
// A restart can publish it without evaluating the design again.
func (outcome importScanOutcome) finishedDesignCheck() bool {
	return outcome == importsChecked || outcome == noServiceBoundaries
}

// saveLocked persists scan in the exact operation directory the caller holds.
func (scan serviceImportScan) saveLocked(lock *os.File) error {
	evidence, err := openCheckEvidence(lock)
	if err != nil {
		return err
	}
	return errors.Join(scan.save(evidence), evidence.Close())
}

// save publishes the completed scan atomically in the open operation directory.
func (scan serviceImportScan) save(evidence *os.Root) error {
	return writeCheckEvidence(evidence, serviceImportsFile, func(file *os.File) error {
		return json.NewEncoder(file).Encode(scan)
	})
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
	scan, err := readServiceImportsAt(int(op.evidenceLock.Fd()))
	if err != nil {
		return err
	}
	return scan.report(op.out)
}
