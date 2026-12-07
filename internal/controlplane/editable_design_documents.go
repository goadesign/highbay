// This file owns the local document copies the change owner edits outside Highbay.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"go.opentelemetry.io/otel/codes"
)

// editableDesignCopy tracks an issued editor file even after the user opens
// another copy. Its base advances only when Highbay accepts an outside save.
type editableDesignCopy struct {
	// Path identifies the authored document the file edits.
	Path string `json:"path"`
	// Base names the exact words Highbay last accepted for this copy.
	Base *genhighbay.DesignTextOrigin `json:"base"`
}

// editableDesignDirectory keeps unagreed edits outside the project's Git tree.
const editableDesignDirectory = "editable-design"

// OpenDesignDocument returns the person's editable file, creating it from the
// latest accepted text when needed. Older copies keep their own saved bases
// so that an editor still using one can save its work.
func (c *ControlPlane) OpenDesignDocument(
	ctx context.Context, p *genhighbay.OpenDesignDocumentPayload,
) (_ *genhighbay.EditableDesignDocument, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if !validDesignDocumentPath(p.Path) {
		return nil, genhighbay.MakeUnprocessable(errors.New("name an authored design document"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if p.RequestRevision != record.latest().card.RequestRevision {
		return nil, genhighbay.MakeConflict(errors.New("reopen the current proposal before opening its editable document"))
	}
	base := record.editableDesignBase(p.Path)
	var copyID string
	for _, id := range slices.Sorted(maps.Keys(record.editableDocuments)) {
		copy := record.editableDocuments[id]
		if copy.Path == p.Path && reflect.DeepEqual(copy.Base, base) {
			copyID = id
			break
		}
	}
	newCopy := copyID == ""
	if newCopy {
		copyID = newOperationID()
	}
	path := c.cards.editableDesignPath(p.ChangeID, copyID, p.Path)
	root, err := os.OpenRoot(c.cards.dir)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	_, readErr := designeval.ReadRegularFile(root, path, maxLayoutFileBytes)
	switch {
	case readErr == nil && !newCopy:
		return &genhighbay.EditableDesignDocument{EditablePath: filepath.Join(c.cards.dir, path), Base: base}, nil
	case readErr == nil:
		return nil, genhighbay.MakeConflict(errors.New("an editable copy exists without its saved base; preserve that file before opening another"))
	case !errors.Is(readErr, fs.ErrNotExist):
		return nil, fmt.Errorf("read the editable document: %w", readErr)
	}
	text, err := c.designUpdateMarkdown(ctx, record, base, p.Path)
	if err != nil {
		return nil, err
	}
	if newCopy {
		if record.editableDocuments == nil {
			record.editableDocuments = make(map[string]editableDesignCopy)
		}
		record.editableDocuments[copyID] = editableDesignCopy{Path: p.Path, Base: base}
		if err := c.cards.save(record); err != nil {
			return nil, err
		}
	}
	if err := root.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create private editable document folder: %w", err)
	}
	directory, err := root.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, directory.Close()) }()
	if _, err := writeAtomic(int(directory.Fd()), filepath.Base(path), []byte(text), true); err != nil {
		return nil, err
	}
	return &genhighbay.EditableDesignDocument{EditablePath: filepath.Join(c.cards.dir, path), Base: base}, nil
}

// editableDesignPath uses the store's hashed change filename to place each
// document under its owner, keeping the original name for the local editor.
func (s *cardStore) editableDesignPath(changeID, copyID, path string) string {
	return filepath.Join(editableDesignDirectory, filepath.Base(s.path(changeID)), copyID, filepath.FromSlash(path))
}

// editableDesignBase finds the newest accepted words for the document the
// person is now editing. A terminal update uses the new evaluated proposal.
func (record storedChangeCard) editableDesignBase(path string) *genhighbay.DesignTextOrigin {
	for i := len(record.designUpdates) - 1; i >= 0; i-- {
		update := record.designUpdates[i].Item
		edit, ok := update.Input.AsDocumentEdit()
		if !ok || edit.Path != path {
			continue
		}
		switch update.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
			return &genhighbay.DesignTextOrigin{
				From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: update.UpdateID}),
			}
		}
	}
	return designRevisionBase(record.latest().card.RequestRevision)
}

// watchEditableDesigns notices local saves during the server's life and on
// restart. It scans only changes with files in the private editable directory.
func (c *ControlPlane) watchEditableDesigns() {
	period := time.NewTicker(time.Second)
	defer period.Stop()
	c.scanEditableDesigns(c.serverCtx)
	notify := true
	for c.serverCtx.Err() == nil {
		if notify {
			notify = c.deliverDesignUpdates(c.serverCtx)
		}
		select {
		case <-c.serverCtx.Done():
			return
		case <-period.C:
			c.scanEditableDesigns(c.serverCtx)
		case <-c.designUpdateWake:
			notify = true
		}
	}
}

// scanEditableDesigns reads only the owner's saved editable paths. One unreadable
// file does not stop saves from other documents from reaching the queue.
func (c *ControlPlane) scanEditableDesigns(ctx context.Context) {
	owners, err := os.ReadDir(filepath.Join(c.cards.dir, editableDesignDirectory))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		c.recordEditableDesignFailure(ctx, err)
		return
	}
	for _, owner := range owners {
		if ctx.Err() != nil {
			return
		}
		if !owner.IsDir() || !isHexCardFilename(owner.Name()) {
			continue
		}
		name := owner.Name()
		c.mu.RLock()
		raw, err := readCardRegularFileNoFollow(filepath.Join(c.cards.dir, name))
		c.mu.RUnlock()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			c.recordEditableDesignFailure(ctx, err)
			continue
		}
		record, err := decodeCardBytes(name, name, false, raw)
		if err != nil {
			c.recordEditableDesignFailure(ctx, err)
			continue
		}
		for _, copyID := range slices.Sorted(maps.Keys(record.editableDocuments)) {
			if err := c.captureEditableDesign(ctx, record, copyID, record.editableDocuments[copyID]); err != nil && ctx.Err() == nil {
				c.recordEditableDesignFailure(ctx, err)
			}
		}
	}
}

// captureEditableDesign advances the outside file's base and accepts its save
// in one card write. A later file save remains untouched for the next scan.
func (c *ControlPlane) captureEditableDesign(
	ctx context.Context, record storedChangeCard, copyID string, copy editableDesignCopy,
) (retErr error) {
	root, err := os.OpenRoot(c.cards.dir)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	changeID := record.card.ChangeID
	data, err := designeval.ReadRegularFile(root, c.cards.editableDesignPath(changeID, copyID, copy.Path), maxLayoutFileBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return errors.New("editable design document is not valid UTF-8")
	}
	text := string(data)
	original, err := c.designUpdateMarkdown(ctx, record, copy.Base, copy.Path)
	if err != nil || text == original {
		return err
	}
	baseJSON, err := json.Marshal(copy.Base)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("outside-%x", sha256.Sum256([]byte(string(baseJSON)+"\x00"+copy.Path+"\x00"+text)))
	c.mu.Lock()
	defer c.mu.Unlock()
	latest, found, err := c.cards.load(changeID)
	if err != nil || !found {
		return err
	}
	if !reflect.DeepEqual(copy, latest.editableDocuments[copyID]) {
		return nil
	}
	row, _, err := c.addDesignUpdate(ctx, &latest, key, genhighbay.DesignUpdate{
		Source: "outside_file", Base: copy.Base,
		Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{Path: copy.Path, Markdown: text}),
	})
	if err != nil {
		return err
	}
	copy.Base = &genhighbay.DesignTextOrigin{
		From: genhighbay.NewDesignTextSourceUpdate(&genhighbay.DesignTextSourceBranchUpdate{UpdateID: row.UpdateID}),
	}
	latest.editableDocuments[copyID] = copy
	if err := c.cards.save(latest); err != nil {
		return err
	}
	c.signalDesignUpdate()
	return nil
}

// recordEditableDesignFailure records a failed outside-save read without
// sending document text through project messages.
func (c *ControlPlane) recordEditableDesignFailure(ctx context.Context, err error) {
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_editable_design")
	defer span.End()
	span.RecordError(err)
	span.SetStatus(codes.Error, "read editable design document")
}
