// This file owns Studio's diagram layouts. It validates ViewLayout JSON,
// saves per-view layouts to Change Cards, and writes the layout of a Current
// design view to diagram/layout.json while the commit and the file are the
// ones the user was shown.
package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/internal/gitread"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/renameat"
)

type (
	// diagramLayoutPoint is one finite 2D coordinate inside a C4 ViewLayout.
	diagramLayoutPoint struct {
		// X is the horizontal canvas coordinate.
		X *float64 `json:"x"`
		// Y is the vertical canvas coordinate.
		Y *float64 `json:"y"`
	}

	// diagramRoutePoint is one bend point inside an "e-<key>" relationship
	// route, carrying finite 2D coordinates plus optional ModelViewer label and
	// automatic-layout boolean flags.
	diagramRoutePoint struct {
		diagramLayoutPoint
		// Label holds the optional boolean flag marking a bend point that anchors
		// the relationship label.
		Label json.RawMessage `json:"label,omitempty"`
		// Auto holds the optional boolean flag marking an automatically generated
		// bend point.
		Auto json.RawMessage `json:"auto,omitempty"`
	}

	// expectedDiagramLayoutTarget is the diagram/layout.json the user was
	// shown, so publication refuses to overwrite a file that was changed or
	// replaced since.
	expectedDiagramLayoutTarget struct {
		// exists is true when the project folder has the file.
		exists bool
		// dev and ino identify the exact regular file that was read.
		dev uint64
		ino uint64
		// raw holds the exact expected byte content when exists is true.
		raw []byte
	}
)

const (
	// diagramLayoutPath is the committed C4 layout file inside the repository.
	diagramLayoutPath = "diagram/layout.json"
	// diagramLayoutTempPrefix prefixes per-operation atomic staging files in diagram/.
	diagramLayoutTempPrefix = ".highbay-layout-"
)

var (
	// errDiagramLayoutTooLarge reports a merged diagram/layout.json that no
	// reader would accept. Each caller adds what the user can do about it.
	errDiagramLayoutTooLarge = fmt.Errorf("diagram/layout.json would be larger than %d MiB, the most Highbay can read",
		maxLayoutFileBytes>>20)
	// errDiagramLayoutConflict reports that diagram/layout.json appeared or
	// changed after it was read for a save.
	errDiagramLayoutConflict = errors.New("diagram/layout.json changed in the working tree before publication")
	// errDiagramLayoutNotRestored reports that a refused save's arrangement
	// is still at diagram/layout.json, because the version it displaced could
	// not be swapped back.
	errDiagramLayoutNotRestored = errors.New("the displaced diagram/layout.json could not be restored")
	// errDiagramLayoutCommitChanged reports that the project moved to another
	// commit after the one a save was checked against.
	errDiagramLayoutCommitChanged = errors.New("the checked-out commit changed before publication")
	// testBeforePublishDiagramLayout is an optional test hook invoked after
	// every check of a save and before publishDiagramLayout.
	testBeforePublishDiagramLayout func()
	// testBeforeExchangeDiagramLayout is an optional test hook invoked inside
	// publishDiagramLayout immediately after the directory-FD pre-check
	// and before swapping an existing diagram/layout.json.
	testBeforeExchangeDiagramLayout func()
	// testAfterExchangeDiagramLayout is an optional test hook invoked inside
	// publishDiagramLayout immediately after that swap.
	testAfterExchangeDiagramLayout func()
	// testBeforeRollbackExchange is an optional test hook invoked inside
	// rollbackExchangedLayoutFile immediately before its restoration swap.
	testBeforeRollbackExchange func()
)

// SaveDiagramLayout saves the arrangement of p.ViewKey on the caller's Change
// Card and returns the project's layout with the card's arrangements over it.
// An empty arrangement removes the view from the card. The card's arrangements
// must fit alone in a file Highbay can read, so that a merge that is too large
// can always proceed once the project's own file is shorter. The merge itself
// checks the combined file.
func (c *ControlPlane) SaveDiagramLayout(
	ctx context.Context,
	p *genhighbay.SaveDiagramLayoutPayload,
) (*genhighbay.SaveDiagramLayoutResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := genhighbay.ValidateSaveDiagramLayoutPayloadValue(p); err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	viewKey, viewLayout, err := parseViewArrangement(p.ViewKey, p.ViewLayoutJSON)
	if err != nil {
		return nil, err
	}

	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.save_diagram_layout")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.view_key", viewKey),
		attribute.String("highbay.change_id", p.ChangeID),
	)

	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	var projectLayout map[string]json.RawMessage
	if c.initPhase.Load() == nil {
		repo, prefix, commit, commitErr := currentProjectCommit(ctx, wsDir)
		if commitErr != nil {
			return nil, commitErr
		}
		var layoutErr error
		projectLayout, _, layoutErr = readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
		if layoutErr != nil {
			return nil, layoutErr
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	record, exists, err := c.cards.load(p.ChangeID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load change card")
		return nil, err
	}
	if !exists {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", p.ChangeID))
	}
	if record.owner != principal.ID {
		return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, p.ChangeID))
	}
	layouts := maps.Clone(record.diagramLayouts)
	if layouts == nil {
		layouts = make(map[string]json.RawMessage, 1)
	}
	if string(viewLayout) == "{}" {
		delete(layouts, viewKey)
	} else {
		layouts[viewKey] = viewLayout
	}
	if _, err := marshalPrettyMergedLayout(nil, layouts); err != nil {
		if errors.Is(err, errDiagramLayoutTooLarge) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"The layout was not saved: with this change's arrangements alone, %w. "+
					"The change keeps the arrangements it had. Move fewer items in this diagram, or save {} for another diagram "+
					"of this change to use the project's positions there, then save this one.", err))
		}
		return nil, err
	}
	record.diagramLayouts = layouts
	if err := c.cards.save(record); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save change card layout")
		return nil, err
	}
	merged, err := marshalMergedLayout(projectLayout, record.diagramLayouts)
	if err != nil {
		return nil, err
	}
	return &genhighbay.SaveDiagramLayoutResult{LayoutJSON: merged}, nil
}

// SaveCurrentDesignLayout makes p.ViewLayoutJSON the whole arrangement of
// p.ViewKey in the project's diagram/layout.json and keeps the arrangements of
// other views. The viewer has no entry for a call it draws straight, so the
// save also removes what the request leaves out: a kept bend would come back.
//
// It writes nothing unless HEAD is p.HeadCommit and the file is the one
// p.LayoutDigest identifies, both when the save starts and just before the
// file is replaced. Git takes no part in that: a Git command can still move
// HEAD between the last check and the replacement, and the arrangement is then
// an uncommitted change in the new checkout. When another program changes the
// file during the replacement, the save is refused and no version of that
// program is deleted. A file larger than Highbay can read back is refused too.
func (c *ControlPlane) SaveCurrentDesignLayout(
	ctx context.Context,
	p *genhighbay.SaveCurrentDesignLayoutPayload,
) (_ *genhighbay.SaveCurrentDesignLayoutResult, retErr error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	viewKey, viewLayout, err := parseViewArrangement(p.ViewKey, p.ViewLayoutJSON)
	if err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.save_current_design_layout")
	defer span.End()
	span.SetAttributes(attribute.String("highbay.view_key", viewKey))

	// One Highbay operation at a time changes the project folder.
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("the control plane is shutting down"))
	}
	select {
	case c.workingCopyTurn <- struct{}{}:
	default:
		return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
			"The layout was not saved: Highbay is updating the project folder. Save it again when that finishes."))
	}
	defer func() { <-c.workingCopyTurn }()

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, commit, err := currentProjectCommit(work, c.activeWorkspaceDir)
	if err != nil {
		return nil, recordLayoutError(span, "read the checked-out commit", err)
	}
	if commit != string(p.HeadCommit) {
		return nil, layoutCommitConflict()
	}
	active, err := gitOperationActive(work, repo)
	if err != nil {
		return nil, recordLayoutError(span, "read Git operations in progress", err)
	}
	if active {
		return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
			"The layout was not saved: a merge, rebase or other Git operation is in progress. Finish or abort it, then save again."))
	}

	_, project, err := openModuleRootWithIdentity(c.activeWorkspaceDir, c.boundWorkspaceDev, c.boundWorkspaceIno)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	defer func() { retErr = errors.Join(retErr, project.Close()) }()
	shown, err := readDiagramLayoutTarget(project)
	if err != nil {
		return nil, layoutSaveError(err, "")
	}
	if err := checkLayoutPathInGit(work, repo, commit, prefix+diagramLayoutPath, shown.exists); err != nil {
		return nil, err
	}
	if diagramLayoutDigest(shown.raw) != p.LayoutDigest {
		return nil, layoutSaveError(errDiagramLayoutConflict, "")
	}
	var saved map[string]json.RawMessage
	if shown.exists {
		if saved, err = decodeStrictRawObject(shown.raw); err != nil {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("parse %s: %w", diagramLayoutPath, err))
		}
	}

	if hook := testBeforePublishDiagramLayout; hook != nil {
		hook()
	}
	sameCommit := func() error {
		_, _, now, err := currentProjectCommit(work, c.activeWorkspaceDir)
		if err != nil {
			return err
		}
		if now != commit {
			return errDiagramLayoutCommitChanged
		}
		return nil
	}
	views := make(map[string]json.RawMessage, len(saved)+1)
	maps.Copy(views, saved)
	views[viewKey] = viewLayout
	content, err := marshalProjectLayout(views)
	if errors.Is(err, errDiagramLayoutTooLarge) {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"The layout was not saved: %w. "+
				"The file and its other arrangements are unchanged. If it still lists diagrams that the project no longer has, "+
				"delete those entries, reload Current design to read the smaller file, then save.", err))
	}
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	preserved, err := publishDiagramLayout(project, shown, content, sameCommit)
	if err != nil {
		return nil, layoutSaveError(err, preserved)
	}
	digests, err := viewLayoutDigests(views)
	if err != nil {
		return nil, err
	}
	return &genhighbay.SaveCurrentDesignLayoutResult{ViewLayoutDigest: digests[viewKey]}, nil
}

// parseViewArrangement validates the arrangement of one view and returns its
// trimmed key and canonical JSON. An invalid one is unprocessable.
func parseViewArrangement(key, layout string) (string, json.RawMessage, error) {
	viewKey := strings.TrimSpace(key)
	if viewKey == "" {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("view_key must not be blank"))
	}
	canonical, err := validateAndCanonicalizeViewLayout([]byte(layout))
	if err != nil {
		return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid view_layout_json for view %q: %w", viewKey, err))
	}
	return viewKey, canonical, nil
}

// recordLayoutError records an unexpected failure of a layout save on span.
func recordLayoutError(span trace.Span, action string, err error) error {
	span.RecordError(err)
	span.SetStatus(codes.Error, action)
	return err
}

// layoutCommitConflict tells the user that the diagram belongs to another commit.
func layoutCommitConflict() error {
	return genhighbay.MakeConflict(errors.New(
		"The project moved to another commit after this diagram was drawn. Nothing was saved."))
}

// layoutSaveError maps a failure to read or replace diagram/layout.json to the
// save's declared errors. preserved is the path of another program's version
// that is no longer at diagram/layout.json.
func layoutSaveError(err error, preserved string) error {
	switch {
	case errors.Is(err, errDiagramLayoutCommitChanged):
		return layoutCommitConflict()
	case errors.Is(err, errDiagramLayoutNotRestored):
		return genhighbay.MakeConflict(fmt.Errorf(
			"diagram/layout.json changed while Highbay was saving, and Highbay could not put the other version back. "+
				"diagram/layout.json has your arrangement, and the other version is at %s.", preserved))
	case errors.Is(err, errDiagramLayoutConflict) && preserved != "":
		return genhighbay.MakeConflict(fmt.Errorf(
			"diagram/layout.json changed while Highbay was saving. Nothing was saved, and the other version is at %s.", preserved))
	case errors.Is(err, errDiagramLayoutConflict):
		return genhighbay.MakeConflict(errors.New(
			"diagram/layout.json changed after this diagram was drawn. Nothing was saved."))
	default:
		return genhighbay.MakeUnprocessable(err)
	}
}

// checkLayoutPathInGit refuses a save that would hide a pending deletion or
// that Git would never commit. A missing file is new only when neither the
// commit nor the index has one. path is relative to repo.
func checkLayoutPathInGit(ctx context.Context, repo, commit, path string, exists bool) error {
	if !exists {
		_, committed, err := readGitBlob(ctx, repo, commit, path)
		if err != nil {
			return genhighbay.MakeUnprocessable(err)
		}
		staged, err := runGitRead(ctx, repo, "ls-files", "--cached", "-z", "--", path)
		if err != nil {
			return genhighbay.MakeUnprocessable(err)
		}
		if committed || len(staged) != 0 {
			return genhighbay.MakeUnprocessable(errors.New(
				"The layout was not saved: diagram/layout.json is deleted in the project folder, but Git still has it. Restore the file, then save again."))
		}
	}
	ignored, err := gitIgnoresPath(ctx, repo, path)
	if err != nil {
		return genhighbay.MakeUnprocessable(err)
	}
	if ignored {
		return genhighbay.MakeUnprocessable(errors.New(
			"The layout was not saved: Git ignores diagram/layout.json, so it could not be committed. Remove it from .gitignore, then save again."))
	}
	return nil
}

// validateAndCanonicalizeViewLayout validates one ModelViewer ViewLayout JSON
// object (node {x, y} coordinates, "e-<key>" bend-point arrays with optional
// boolean label/auto flags, and "e-<key>-deleted" booleans) and returns its
// compact canonical JSON bytes. Entry kinds are selected by JSON value shape so
// nodes whose key starts with "e-" (such as "e-mail") do not collide with
// relationship routes.
func validateAndCanonicalizeViewLayout(raw []byte) (json.RawMessage, error) {
	entries, err := decodeStrictRawObject(raw)
	if err != nil {
		return nil, err
	}
	normalized := make(map[string]any, len(entries))
	for key, val := range entries {
		if strings.TrimSpace(key) == "" {
			return nil, errors.New("layout entry key must not be empty")
		}
		trimmed := bytes.TrimSpace(val)
		switch trimmed[0] {
		case '{':
			var pt diagramLayoutPoint
			if err := jsonv2.Unmarshal(trimmed, &pt, jsonv2.RejectUnknownMembers(true)); err != nil {
				return nil, fmt.Errorf("element %q must be an {x, y} object: %w", key, err)
			}
			if err := validateFinitePoint(pt); err != nil {
				return nil, fmt.Errorf("element %q: %w", key, err)
			}
			normalized[key] = pt
		case '[':
			if !isEdgeRouteKey(key) {
				return nil, fmt.Errorf("element %q must be an {x, y} object (only \"e-<key>\" routes accept bend-point arrays)", key)
			}
			var pts []diagramRoutePoint
			if err := jsonv2.Unmarshal(trimmed, &pts, jsonv2.RejectUnknownMembers(true)); err != nil {
				return nil, fmt.Errorf("route %q must be an array of {x, y, label?, auto?} bend points: %w", key, err)
			}
			for i, pt := range pts {
				if err := validateRoutePoint(pt); err != nil {
					return nil, fmt.Errorf("route %q[%d]: %w", key, i, err)
				}
			}
			normalized[key] = pts
		case 't', 'f':
			if !isDeletedEdgeKey(key) {
				return nil, fmt.Errorf("entry %q cannot be a boolean; only \"e-<key>-deleted\" keys accept deleted-route flags", key)
			}
			deleted, err := decodeStrictBool(trimmed)
			if err != nil {
				return nil, fmt.Errorf("entry %q must be a boolean: %w", key, err)
			}
			normalized[key] = deleted
		default:
			switch {
			case isDeletedEdgeKey(key):
				return nil, fmt.Errorf("entry %q must be a boolean, route array, or {x, y} object", key)
			case isEdgeRouteKey(key):
				return nil, fmt.Errorf("entry %q must be a route array or {x, y} object", key)
			default:
				return nil, fmt.Errorf("element %q must be an {x, y} object", key)
			}
		}
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

// decodeStrictRawObject strictly decodes raw as a top-level JSON object with no
// trailing tokens.
func decodeStrictRawObject(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var out map[string]json.RawMessage
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected trailing JSON data")
	}
	if out == nil {
		return nil, errors.New("expected a non-null JSON object")
	}
	return out, nil
}

// validateFinitePoint checks that pt specifies finite x and y coordinates.
func validateFinitePoint(pt diagramLayoutPoint) error {
	if pt.X == nil || pt.Y == nil {
		return errors.New("x and y coordinates are required")
	}
	if math.IsNaN(*pt.X) || math.IsInf(*pt.X, 0) || math.IsNaN(*pt.Y) || math.IsInf(*pt.Y, 0) {
		return errors.New("x and y coordinates must be finite numbers")
	}
	return nil
}

// validateRoutePoint checks that pt specifies finite coordinates and valid
// optional boolean label/auto flags (rejecting explicit null).
func validateRoutePoint(pt diagramRoutePoint) error {
	if err := validateFinitePoint(pt.diagramLayoutPoint); err != nil {
		return err
	}
	if len(pt.Label) > 0 {
		if _, err := decodeStrictBool(pt.Label); err != nil {
			return fmt.Errorf("field %q: %w", "label", err)
		}
	}
	if len(pt.Auto) > 0 {
		if _, err := decodeStrictBool(pt.Auto); err != nil {
			return fmt.Errorf("field %q: %w", "auto", err)
		}
	}
	return nil
}

// decodeStrictBool decodes one JSON boolean literal ("true" or "false"),
// rejecting null and non-boolean tokens.
func decodeStrictBool(raw []byte) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	switch {
	case bytes.Equal(trimmed, []byte("true")):
		return true, nil
	case bytes.Equal(trimmed, []byte("false")):
		return false, nil
	default:
		return false, errors.New("expected a boolean")
	}
}

// isEdgeRouteKey reports whether key names a relationship bend-point entry
// ("e-<edgeKey>" with a non-blank edgeKey).
func isEdgeRouteKey(key string) bool {
	rest, ok := strings.CutPrefix(key, "e-")
	return ok && strings.TrimSpace(rest) != ""
}

// isDeletedEdgeKey reports whether key names a deleted-route boolean entry
// ("e-<edgeKey>-deleted" with a non-blank edgeKey).
func isDeletedEdgeKey(key string) bool {
	rest, ok := strings.CutPrefix(key, "e-")
	if !ok {
		return false
	}
	edge, ok := strings.CutSuffix(rest, "-deleted")
	return ok && strings.TrimSpace(edge) != ""
}

// isJSONArray reports whether raw encodes a JSON array value.
func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

// marshalMergedLayout merges override view layouts over base per
// viewKey -> elementKey and returns a serialized JSON object string.
func marshalMergedLayout(base, override map[string]json.RawMessage) (string, error) {
	if len(base) == 0 && len(override) == 0 {
		return "{}", nil
	}
	merged, err := mergeDiagramViewLayouts(base, override)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return "", fmt.Errorf("encode diagram layout: %w", err)
	}
	return string(raw), nil
}

// marshalPrettyMergedLayout merges override view layouts over base per
// viewKey -> elementKey and encodes the result with marshalProjectLayout.
func marshalPrettyMergedLayout(base, override map[string]json.RawMessage) ([]byte, error) {
	merged, err := mergeDiagramViewLayouts(base, override)
	if err != nil {
		return nil, err
	}
	return marshalProjectLayout(merged)
}

// marshalProjectLayout encodes the arrangements of all views as the
// diagram/layout.json that every writer saves, indented and with a trailing
// newline. It returns errDiagramLayoutTooLarge when no reader would accept it.
func marshalProjectLayout(views map[string]json.RawMessage) ([]byte, error) {
	raw, err := json.MarshalIndent(views, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", diagramLayoutPath, err)
	}
	raw = append(raw, '\n')
	if len(raw) > maxLayoutFileBytes {
		return nil, errDiagramLayoutTooLarge
	}
	return raw, nil
}

// mergeDiagramViewLayouts merges override onto base key-by-key across both
// viewKey and nested elementKey / route entries so untouched elements inside an
// existing C4 view are preserved.
func mergeDiagramViewLayouts(
	base, override map[string]json.RawMessage,
) (map[string]json.RawMessage, error) {
	merged := make(map[string]json.RawMessage, len(base)+len(override))
	for viewKey, viewRaw := range base {
		merged[viewKey] = slices.Clone(viewRaw)
	}
	for viewKey, overRaw := range override {
		baseRaw, hasBase := merged[viewKey]
		if !hasBase {
			merged[viewKey] = slices.Clone(overRaw)
			continue
		}
		baseElems, err := decodeStrictRawObject(baseRaw)
		if err != nil {
			return nil, fmt.Errorf("parse base view %q: %w", viewKey, err)
		}
		overElems, err := decodeStrictRawObject(overRaw)
		if err != nil {
			return nil, fmt.Errorf("parse override view %q: %w", viewKey, err)
		}
		combined := make(map[string]json.RawMessage, len(baseElems)+len(overElems))
		for k, v := range baseElems {
			combined[k] = slices.Clone(v)
		}
		for elemKey, elemVal := range overElems {
			combined[elemKey] = slices.Clone(elemVal)
			switch {
			case isDeletedEdgeKey(elemKey) && bytes.Equal(bytes.TrimSpace(elemVal), []byte("true")):
				edgeKey := strings.TrimSuffix(elemKey, "-deleted")
				if _, hasRouteOverride := overElems[edgeKey]; !hasRouteOverride {
					if existing, ok := combined[edgeKey]; ok && isJSONArray(existing) {
						delete(combined, edgeKey)
					}
				}
			case isEdgeRouteKey(elemKey) && isJSONArray(elemVal):
				delKey := elemKey + "-deleted"
				if _, hasDelOverride := overElems[delKey]; !hasDelOverride {
					if existing, ok := combined[delKey]; ok {
						if _, boolErr := decodeStrictBool(existing); boolErr == nil {
							delete(combined, delKey)
						}
					}
				}
			}
		}
		encodedView, err := json.Marshal(combined)
		if err != nil {
			return nil, fmt.Errorf("encode merged view %q: %w", viewKey, err)
		}
		merged[viewKey] = encodedView
	}
	return merged, nil
}

// readDiagramLayoutTarget reads the diagram/layout.json a save would replace,
// without following symlinks. A missing file is a target that does not exist.
func readDiagramLayoutTarget(project *os.Root) (target expectedDiagramLayoutTarget, retErr error) {
	info, err := project.Lstat(diagramLayoutPath)
	if errors.Is(err, fs.ErrNotExist) {
		return expectedDiagramLayoutTarget{}, nil
	}
	if err != nil {
		return expectedDiagramLayoutTarget{}, fmt.Errorf("stat %s: %w", diagramLayoutPath, err)
	}
	if !info.Mode().IsRegular() {
		return expectedDiagramLayoutTarget{}, fmt.Errorf("%s must be a regular file, not %s", diagramLayoutPath, info.Mode().Type())
	}
	dirFD, closeDir, err := openDiagramDirFD(project)
	if err != nil {
		return expectedDiagramLayoutTarget{}, err
	}
	defer func() {
		retErr = errors.Join(retErr, closeDir())
	}()
	dev, ino, raw, err := readLayoutNamedFileFromDirFD(dirFD, "layout.json")
	if err != nil {
		return expectedDiagramLayoutTarget{}, err
	}
	return expectedDiagramLayoutTarget{exists: true, dev: dev, ino: ino, raw: raw}, nil
}

// diagramLayoutDigest identifies exact layout JSON. For the project's layout
// file, raw is nil when there is no file. An empty file has the same digest,
// but it is not valid JSON, so it is never shown and never replaced.
func diagramLayoutDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// viewLayoutDigests identifies the saved arrangement of each view in layout, so
// a page can tell whether one view changed in a file that holds them all. The
// file's indentation does not count. A view that is not in layout has none.
func viewLayoutDigests(layout map[string]json.RawMessage) (map[string]string, error) {
	digests := make(map[string]string, len(layout))
	for viewKey, view := range layout {
		var compact bytes.Buffer
		if err := json.Compact(&compact, view); err != nil {
			return nil, fmt.Errorf("compact the layout of view %q: %w", viewKey, err)
		}
		digests[viewKey] = diagramLayoutDigest(compact.Bytes())
	}
	return digests, nil
}

// openDiagramDirFD opens diagram/ inside project without following symlinks and
// returns its directory file descriptor and a combined close function.
func openDiagramDirFD(project *os.Root) (int, func() error, error) {
	dirRoot, err := openDraftFolder(project, "diagram")
	if err != nil {
		return 0, nil, err
	}
	dirFile, err := dirRoot.Open(".")
	if err != nil {
		return 0, nil, errors.Join(fmt.Errorf("open diagram directory: %w", err), dirRoot.Close())
	}
	return int(dirFile.Fd()), func() error {
		return errors.Join(dirFile.Close(), dirRoot.Close())
	}, nil
}

// readLayoutNamedFileFromDirFD opens name inside dirFD with O_NOFOLLOW,
// verifies it is a regular file within maxLayoutFileBytes, and returns its
// (dev, ino) identity and exact byte contents.
func readLayoutNamedFileFromDirFD(dirFD int, name string) (dev, ino uint64, raw []byte, retErr error) {
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
			return 0, 0, nil, errDiagramLayoutConflict
		}
		return 0, 0, nil, fmt.Errorf("open %s: %w", diagramLayoutPath, err)
	}
	f := os.NewFile(uintptr(fd), diagramLayoutPath)
	defer func() {
		retErr = errors.Join(retErr, f.Close())
	}()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return 0, 0, nil, fmt.Errorf("fstat %s: %w", diagramLayoutPath, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, 0, nil, errDiagramLayoutConflict
	}
	if st.Size > maxLayoutFileBytes {
		return 0, 0, nil, fmt.Errorf("%s exceeds %d bytes", diagramLayoutPath, maxLayoutFileBytes)
	}
	raw, err = io.ReadAll(io.LimitReader(f, maxLayoutFileBytes+1))
	if err != nil {
		return 0, 0, nil, fmt.Errorf("read %s: %w", diagramLayoutPath, err)
	}
	if len(raw) > maxLayoutFileBytes {
		return 0, 0, nil, fmt.Errorf("%s exceeds %d bytes", diagramLayoutPath, maxLayoutFileBytes)
	}
	return uint64(st.Dev), st.Ino, raw, nil
}

// publishDiagramLayout replaces diagram/layout.json inside project with content,
// using renameat.NoReplace when initially absent and renameat.Exchange when
// replacing an existing file so any concurrent edit in the pre-swap window is
// preserved intact. ready runs once the new file is staged; its error leaves
// the project's file as it was.
func publishDiagramLayout(
	project *os.Root, expected expectedDiagramLayoutTarget, content []byte, ready func() error,
) (preservedPath string, retErr error) {
	if info, statErr := project.Lstat("diagram"); statErr != nil {
		if !errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("stat diagram directory: %w", statErr)
		}
		if expected.exists {
			return "", errDiagramLayoutConflict
		}
		if mkErr := project.Mkdir("diagram", 0o755); mkErr != nil {
			return "", fmt.Errorf("create diagram directory: %w", mkErr)
		}
	} else if !info.IsDir() {
		return "", errors.New("diagram must be a regular directory, not a file or symbolic link")
	}

	dirFD, closeDir, err := openDiagramDirFD(project)
	if err != nil {
		return "", err
	}
	defer func() {
		retErr = errors.Join(retErr, closeDir())
	}()

	tmpName := diagramLayoutTempPrefix + newOperationID() + ".tmp"
	tmpFD, err := unix.Openat(dirFD, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return "", fmt.Errorf("stage %s: %w", diagramLayoutPath, err)
	}
	f := os.NewFile(uintptr(tmpFD), tmpName)
	_, writeErr := f.Write(content)
	syncErr := f.Sync()
	var stagedStat unix.Stat_t
	statStagedErr := unix.Fstat(int(f.Fd()), &stagedStat)
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, statStagedErr, closeErr); err != nil {
		return "", errors.Join(fmt.Errorf("write %s: %w", diagramLayoutPath, err), unlinkIfExistsAt(dirFD, tmpName))
	}
	staged := expectedDiagramLayoutTarget{exists: true, dev: uint64(stagedStat.Dev), ino: stagedStat.Ino, raw: content}

	if err := ready(); err != nil {
		return "", errors.Join(err, unlinkIfExistsAt(dirFD, tmpName))
	}
	if !expected.exists {
		if err := renameat.NoReplace(dirFD, tmpName, dirFD, "layout.json"); err != nil {
			cleanupErr := unlinkIfExistsAt(dirFD, tmpName)
			if errors.Is(err, fs.ErrExist) || errors.Is(err, unix.EEXIST) {
				return "", errors.Join(errDiagramLayoutConflict, cleanupErr)
			}
			return "", errors.Join(fmt.Errorf("publish %s: %w", diagramLayoutPath, err), cleanupErr)
		}
	} else {
		dev, ino, curRaw, checkErr := readLayoutNamedFileFromDirFD(dirFD, "layout.json")
		if checkErr != nil {
			return "", errors.Join(checkErr, unlinkIfExistsAt(dirFD, tmpName))
		}
		if dev != expected.dev || ino != expected.ino || !bytes.Equal(curRaw, expected.raw) {
			return "", errors.Join(errDiagramLayoutConflict, unlinkIfExistsAt(dirFD, tmpName))
		}
		if hook := testBeforeExchangeDiagramLayout; hook != nil {
			hook()
		}
		if err := renameat.Exchange(dirFD, tmpName, dirFD, "layout.json"); err != nil {
			cleanupErr := unlinkIfExistsAt(dirFD, tmpName)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
				return "", errors.Join(errDiagramLayoutConflict, cleanupErr)
			}
			return "", errors.Join(fmt.Errorf("publish %s: %w", diagramLayoutPath, err), cleanupErr)
		}
		if hook := testAfterExchangeDiagramLayout; hook != nil {
			hook()
		}
		if !layoutEntryMatches(dirFD, tmpName, expected) {
			preserved, rbErr := rollbackExchangedLayoutFile(dirFD, tmpName, staged)
			return preserved, errors.Join(errDiagramLayoutConflict, rbErr)
		}
		if err := unlinkIfExistsAt(dirFD, tmpName); err != nil {
			return "", fmt.Errorf("remove displaced %s: %w", diagramLayoutPath, err)
		}
	}
	if err := unix.Fsync(dirFD); err != nil {
		return "", fmt.Errorf("sync diagram directory: %w", err)
	}
	return "", nil
}

// rollbackExchangedLayoutFile undoes a swap that displaced a version of
// diagram/layout.json nobody had read, now at tmpName. It first checks that
// "layout.json" is still our staged file. If another program has replaced or
// deleted it, that stays, and the displaced version gets a visible name.
// Otherwise it tries one swap back. A version written between the check and
// the swap leaves "layout.json" for the visible name, although it is newer
// than the version put back. It returns the path of any version that is no
// longer at "layout.json". Only our own staged file is ever deleted.
func rollbackExchangedLayoutFile(dirFD int, tmpName string, staged expectedDiagramLayoutTarget) (string, error) {
	if !layoutEntryMatches(dirFD, "layout.json", staged) {
		return preserveDisplacedLayoutFile(dirFD, tmpName), nil
	}
	if hook := testBeforeRollbackExchange; hook != nil {
		hook()
	}
	if err := renameat.Exchange(dirFD, tmpName, dirFD, "layout.json"); err != nil {
		preserved := preserveDisplacedLayoutFile(dirFD, tmpName)
		if layoutEntryMatches(dirFD, "layout.json", staged) {
			return preserved, errors.Join(errDiagramLayoutNotRestored, err)
		}
		return preserved, nil
	}
	if layoutEntryMatches(dirFD, tmpName, staged) {
		return "", unlinkIfExistsAt(dirFD, tmpName)
	}
	return preserveDisplacedLayoutFile(dirFD, tmpName), nil
}

// preserveDisplacedLayoutFile renames tmpName inside dirFD to a visible
// recovery name without overwriting any entry. It returns the path that holds
// the file, which is still tmpName when the rename fails.
func preserveDisplacedLayoutFile(dirFD int, tmpName string) string {
	conflictName := "layout.json.conflict-" + newOperationID()[:12]
	if renameat.NoReplace(dirFD, tmpName, dirFD, conflictName) == nil {
		return "diagram/" + conflictName
	}
	return "diagram/" + tmpName
}

// layoutEntryMatches reports whether name in dirFD is still the regular file
// (want.dev, want.ino) with exact byte content want.raw.
func layoutEntryMatches(dirFD int, name string, want expectedDiagramLayoutTarget) bool {
	dev, ino, raw, err := readLayoutNamedFileFromDirFD(dirFD, name)
	return err == nil && dev == want.dev && ino == want.ino && bytes.Equal(raw, want.raw)
}

// unlinkIfExistsAt removes name in dirFD, ignoring ENOENT.
func unlinkIfExistsAt(dirFD int, name string) error {
	err := unix.Unlinkat(dirFD, name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// cloneRawMessageMap deep-copies a map of view_key to json.RawMessage.
func cloneRawMessageMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

// runGitPlumbingWithStdin executes a non-interactive Git plumbing command
// against indexFile with sanitized environment variables.
func runGitPlumbingWithStdin(ctx context.Context, repo, indexFile string, stdinBytes []byte, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch"}, args...)...)
	_, env := modelsettings.Split(gitread.Environment())
	cmd.Env = append(env,
		"GIT_INDEX_FILE="+indexFile,
		"GIT_AUTHOR_NAME=Highbay", "GIT_AUTHOR_EMAIL=highbay@example.com",
		"GIT_COMMITTER_NAME=Highbay", "GIT_COMMITTER_EMAIL=highbay@example.com",
	)
	cmd.WaitDelay = time.Second
	if len(stdinBytes) > 0 {
		cmd.Stdin = bytes.NewReader(stdinBytes)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// readProjectDiagramLayout prefers the layout in the bound workspace so a
// saved arrangement is visible before commit. It reads the captured Git
// commit if no layout file is present in the workspace. The digest identifies
// the workspace file those exact bytes came from, or that it is missing.
func readProjectDiagramLayout(
	ctx context.Context, wsDir string, wsDev, wsIno uint64, repo, prefix, commit string,
) (layout map[string]json.RawMessage, digest string, retErr error) {
	if wsDir != "" {
		_, project, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
		if err != nil {
			return nil, "", err
		}
		raw, readErr := designeval.ReadRegularFile(project, diagramLayoutPath, maxLayoutFileBytes)
		closeErr := project.Close()
		switch {
		case errors.Is(readErr, fs.ErrNotExist) && closeErr == nil:
			// The commit's layout is shown instead.
		case readErr != nil || closeErr != nil:
			return nil, "", errors.Join(readErr, closeErr)
		default:
			parsed, err := decodeStrictRawObject(raw)
			if err != nil {
				return nil, "", fmt.Errorf("parse %s: %w", diagramLayoutPath, err)
			}
			return parsed, diagramLayoutDigest(raw), nil
		}
	}
	missing := diagramLayoutDigest(nil)
	if commit == "" {
		return nil, missing, nil
	}
	raw, found, err := readGitBlob(ctx, repo, commit, prefix+diagramLayoutPath)
	if err != nil || !found {
		return nil, missing, err
	}
	parsed, err := decodeStrictRawObject(raw)
	if err != nil {
		return nil, "", fmt.Errorf("parse committed %s: %w", diagramLayoutPath, err)
	}
	return parsed, missing, nil
}
