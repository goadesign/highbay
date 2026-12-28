// This file replaces only the Model drawings Highbay generated earlier, for a
// Build that changes nothing else under gen/.
package genpublish

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

const (
	// nativeViewPath is the Model that Architecture displays. It carries its
	// ownership marker in the file and has no recorded digest.
	nativeViewPath = "diagram/design.json"
	// structurizrExportPath is the exported Model. Its digest is in OutputsPath.
	structurizrExportPath = "gen/structurizr/model.json"
)

// PublishDrawings refreshes a module's generated Model drawings and leaves
// every other file as it is. The receiver holds the starting commit's outputs,
// and its source must stay open during the call. root is a disposable staged
// copy of that commit with no other writer. Discard it after any error, since
// a failed write can leave the export without its new digest.
//
// native replaces diagram/design.json only when that file carries Highbay's
// marker. The bytes export returns replace gen/structurizr/model.json only
// when the staged file matches its digest in both the starting and the staged
// output records. That digest is then the only change to the staged record.
// export is not called for any other file. A drawing that is missing, edited,
// unmarked or not a regular file belongs to the project and stays untouched
// without an error. Neither a drawing, a record nor a directory is created.
//
// An invalid native view, an unreadable output record and a failed export stop
// the publication before its first write.
func (o Outputs) PublishDrawings(
	root *os.Root, native []byte, export func() ([]byte, error),
) error {
	view, err := markedContent(nativeViewPath, native)
	if err != nil {
		return err
	}
	recorded, err := readOutputs(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // A missing gen/ has no record.
		return existingOutputReadError(OutputsPath, err)
	}
	replaceView, err := ownsDrawing(root, nativeViewPath, func(file io.Reader) (bool, error) {
		start, err := io.ReadAll(io.LimitReader(file, 4096))
		return generatedMarker(nativeViewPath, start), err
	})
	if err != nil {
		return err
	}
	exported, record, err := o.refreshedExport(root, recorded, export)
	if err != nil {
		return err
	}

	// Every input is ready. Write the record last so its digest never names
	// bytes that were not published.
	if replaceView {
		if err := writeSideFile(root, nativeViewPath, view); err != nil {
			return fmt.Errorf("publish %s: %w", nativeViewPath, err)
		}
	}
	if record == nil {
		return nil
	}
	if err := writeSideFile(root, structurizrExportPath, exported); err != nil {
		return fmt.Errorf("publish %s: %w", structurizrExportPath, err)
	}
	if err := writeSideFile(root, OutputsPath, record); err != nil {
		return fmt.Errorf("publish %s: %w", OutputsPath, err)
	}
	return nil
}

// refreshedExport returns the new export and the output record that names it.
// Both are nil when the staged export is not Highbay's or already current.
func (o Outputs) refreshedExport(
	root *os.Root, recorded map[string]string, export func() ([]byte, error),
) (exported, record []byte, err error) {
	if recorded[structurizrExportPath] == "" {
		return nil, nil, nil
	}
	owned, err := ownsDrawing(root, structurizrExportPath, func(file io.Reader) (bool, error) {
		return o.ownsCopy(recorded, structurizrExportPath, file)
	})
	if err != nil || !owned {
		return nil, nil, err
	}
	exported, err = export()
	if err != nil {
		return nil, nil, fmt.Errorf("export %s: %w", structurizrExportPath, err)
	}
	sum := sha256.Sum256(exported)
	digest := hex.EncodeToString(sum[:])
	if digest == recorded[structurizrExportPath] {
		return nil, nil, nil
	}
	next := maps.Clone(recorded)
	next[structurizrExportPath] = digest
	record, err = encodeOutputs(next)
	return exported, record, err
}

// ownsDrawing applies owns to the staged drawing through no-follow handles. A
// missing drawing, or one that is or sits below a link or special file, is not
// Highbay's. An ordinary file that cannot be read is an error.
func ownsDrawing(
	root *os.Root, name string, owns func(io.Reader) (bool, error),
) (owned bool, err error) {
	parent, err := openSideDir(root, path.Dir(name), false)
	if err == nil {
		defer func() { err = errors.Join(err, parent.Close()) }()
		var file *os.File
		if file, _, err = openRegularSideEntry(parent, path.Base(name)); err == nil {
			defer func() { err = errors.Join(err, file.Close()) }()
			return owns(file)
		}
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNonregularSideOutput) ||
		errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return false, nil
	}
	return false, fmt.Errorf("read existing generated path %s: %w", name, err)
}
