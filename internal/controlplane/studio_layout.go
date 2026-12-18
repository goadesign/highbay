// This file owns C4 diagram layout persistence for System Studio: validating
// ModelViewer ViewLayout JSON objects, saving per-view layouts onto a Change
// Card or repository HEAD baseline_layout.json, writing baseline_layout.json
// to diagram/layout.json in a clean Git working tree, and committing Change
// Card diagram layouts into diagram/layout.json during MergeChange.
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
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/goadesign/highbay/internal/gitread"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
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

	// expectedDiagramLayoutTarget records the preflight state of
	// diagram/layout.json so publication refuses to overwrite any untracked,
	// gitignored, or concurrently modified/replaced file.
	expectedDiagramLayoutTarget struct {
		// exists is true when diagram/layout.json was present and clean at preflight.
		exists bool
		// dev and ino identify the exact regular file observed at preflight.
		dev uint64
		ino uint64
		// raw holds the exact expected byte content when exists is true.
		raw []byte
	}
)

const (
	// baselineLayoutFilename stores unwritten repository HEAD C4 view layouts
	// inside the private cards directory.
	baselineLayoutFilename = "baseline_layout.json"
	// baselineLayoutTempFilename stages atomic writes to baselineLayoutFilename.
	baselineLayoutTempFilename = "baseline_layout.json.tmp"
	// diagramLayoutPath is the committed C4 layout file inside the repository.
	diagramLayoutPath = "diagram/layout.json"
	// diagramLayoutTempPrefix prefixes per-operation atomic staging files in diagram/.
	diagramLayoutTempPrefix = ".highbay-layout-"
)

var (
	// errDiagramLayoutConflict reports that diagram/layout.json appeared or
	// changed between the clean preflight check and atomic publication.
	errDiagramLayoutConflict = errors.New("diagram/layout.json changed in the working tree before publication")
	// testBeforePublishBaselineLayout is an optional test hook invoked after
	// preflight checks and before writeMergedDiagramLayoutToRoot publishes.
	testBeforePublishBaselineLayout func()
	// testBeforeExchangeBaselineLayout is an optional test hook invoked inside
	// writeMergedDiagramLayoutToRoot immediately after the directory-FD pre-check
	// and before swapping an existing diagram/layout.json.
	testBeforeExchangeBaselineLayout func()
	// testBeforeRollbackExchange is an optional test hook invoked inside
	// rollbackExchangedLayoutFile immediately before its restoration swap.
	testBeforeRollbackExchange func()
)

// SaveDiagramLayout validates and persists a C4 ViewLayout JSON object for
// p.ViewKey onto an owned Change Card (when p.ChangeID is set) or into
// baseline_layout.json (when viewing repository HEAD).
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
	viewKey := strings.TrimSpace(p.ViewKey)
	if viewKey == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("view_key must not be blank"))
	}
	canonicalViewLayout, err := validateAndCanonicalizeViewLayout([]byte(p.ViewLayoutJSON))
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("invalid view_layout_json for view %q: %w", viewKey, err))
	}

	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.save_diagram_layout")
	defer span.End()
	span.SetAttributes(attribute.String("highbay.view_key", viewKey))

	wsDir, wsDev, wsIno := c.currentWorkspaceTarget()
	var committedLayout map[string]json.RawMessage
	if c.initPhase.Load() == nil {
		repo, prefix, commit, commitErr := currentProjectCommit(ctx, wsDir)
		if commitErr != nil {
			return nil, commitErr
		}
		var layoutErr error
		committedLayout, layoutErr = readProjectDiagramLayout(ctx, wsDir, wsDev, wsIno, repo, prefix, commit)
		if layoutErr != nil {
			return nil, layoutErr
		}
	}

	if p.ChangeID != nil {
		changeID := *p.ChangeID
		span.SetAttributes(attribute.String("highbay.change_id", changeID))

		c.mu.Lock()
		record, exists, loadErr := c.cards.load(changeID)
		if loadErr != nil {
			c.mu.Unlock()
			span.RecordError(loadErr)
			span.SetStatus(codes.Error, "load change card")
			return nil, loadErr
		}
		if !exists {
			c.mu.Unlock()
			return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", changeID))
		}
		if record.owner != principal.ID {
			c.mu.Unlock()
			return nil, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, changeID))
		}
		if record.diagramLayouts == nil {
			record.diagramLayouts = make(map[string]json.RawMessage, 1)
		}
		record.diagramLayouts[viewKey] = canonicalViewLayout
		if saveErr := c.cards.save(record); saveErr != nil {
			c.mu.Unlock()
			span.RecordError(saveErr)
			span.SetStatus(codes.Error, "save change card layout")
			return nil, saveErr
		}
		savedLayouts := cloneRawMessageMap(record.diagramLayouts)
		c.mu.Unlock()

		merged, marshalErr := marshalMergedLayout(committedLayout, savedLayouts)
		if marshalErr != nil {
			return nil, marshalErr
		}
		return &genhighbay.SaveDiagramLayoutResult{
			LayoutJSON:          merged,
			BaselineLayoutDirty: false,
		}, nil
	}

	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	baseline, err := c.loadBaselineLayoutMapLocked()
	if err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "load baseline layout")
		return nil, err
	}
	if baseline == nil {
		baseline = make(map[string]json.RawMessage, 1)
	}
	baseline[viewKey] = canonicalViewLayout
	if err := c.saveBaselineLayoutMapLocked(baseline); err != nil {
		c.mu.Unlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "save baseline layout")
		return nil, err
	}
	savedBaseline := cloneRawMessageMap(baseline)
	c.mu.Unlock()

	merged, err := marshalMergedLayout(committedLayout, savedBaseline)
	if err != nil {
		return nil, err
	}
	return &genhighbay.SaveDiagramLayoutResult{
		LayoutJSON:          merged,
		BaselineLayoutDirty: true,
	}, nil
}

// WriteBaselineLayout writes unwritten repository HEAD layouts from
// baseline_layout.json into diagram/layout.json when the Git worktree is clean.
func (c *ControlPlane) WriteBaselineLayout(ctx context.Context) (*genhighbay.WriteBaselineLayoutResult, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.write_baseline_layout")
	defer span.End()

	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	if c.serverCtx.Err() != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("the control plane is shutting down"))
	}
	select {
	case c.workingCopyTurn <- struct{}{}:
	default:
		return nil, genhighbay.MakeUnprocessable(errors.New("Highbay is currently updating the project working copy; try writing diagram/layout.json again when it finishes"))
	}
	defer func() { <-c.workingCopyTurn }()

	c.mu.RLock()
	initialBaseline, err := c.loadBaselineLayoutMapLocked()
	c.mu.RUnlock()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load baseline layout")
		return nil, err
	}
	if len(initialBaseline) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("no unwritten baseline diagram layout changes exist"))
	}

	wsDir := c.activeWorkspaceDir
	wsDev := c.boundWorkspaceDev
	wsIno := c.boundWorkspaceIno

	workCtx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, repoErr := resolveStarterRepo(workCtx, wsDir)
	hasRepo := false
	var committedRaw []byte
	committedFound := false
	switch {
	case errors.Is(repoErr, errNoRepository):
		// Workspace has no Git repository yet; proceed with os.Root write.
	case repoErr != nil:
		return nil, genhighbay.MakeUnprocessable(repoErr)
	default:
		hasRepo = true
		if err := checkBaselineLayoutWorktree(workCtx, repo); err != nil {
			return nil, err
		}
		headOut, headErr := runGitRead(workCtx, repo, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
		if headErr != nil {
			var exit *exec.ExitError
			if !errors.As(headErr, &exit) || exit.ExitCode() != 1 {
				return nil, genhighbay.MakeUnprocessable(headErr)
			}
		} else if headCommit := strings.TrimSpace(string(headOut)); headCommit != "" {
			raw, found, blobErr := readGitBlob(workCtx, repo, headCommit, prefix+diagramLayoutPath)
			if blobErr != nil {
				return nil, genhighbay.MakeUnprocessable(blobErr)
			}
			committedRaw = raw
			committedFound = found
		}
	}

	_, project, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	defer func() {
		if closeErr := project.Close(); closeErr != nil {
			span.RecordError(closeErr)
		}
	}()

	expectedTarget, existingLayout, err := captureExpectedDiagramLayoutTarget(project, hasRepo, committedFound, committedRaw)
	if errors.Is(err, errDiagramLayoutConflict) {
		return nil, genhighbay.MakeDirtyWorktree(errors.New(
			"diagram/layout.json has uncommitted, untracked, or ignored working-tree changes; commit, stash, or remove it before writing baseline layout",
		))
	}
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}

	if hook := testBeforePublishBaselineLayout; hook != nil {
		hook()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	baseline, err := c.loadBaselineLayoutMapLocked()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "reload baseline layout")
		return nil, err
	}
	if len(baseline) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("no unwritten baseline diagram layout changes exist"))
	}

	if preservedPath, err := writeMergedDiagramLayoutToRoot(project, expectedTarget, existingLayout, baseline); err != nil {
		if errors.Is(err, errDiagramLayoutConflict) {
			msg := "diagram/layout.json changed in the working tree while writing baseline layout; commit, stash, or remove working-tree edits and retry"
			if preservedPath != "" {
				msg = fmt.Sprintf("diagram/layout.json changed concurrently while writing baseline layout (concurrent edit preserved at %s); reconcile working-tree edits and retry", preservedPath)
			}
			return nil, genhighbay.MakeDirtyWorktree(errors.New(msg))
		}
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if err := c.clearBaselineLayoutLocked(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "remove baseline layout staging file")
		return nil, err
	}
	return &genhighbay.WriteBaselineLayoutResult{
		Path:                diagramLayoutPath,
		BaselineLayoutDirty: false,
	}, nil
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
// viewKey -> elementKey and formats with 2-space indentation and a trailing
// newline for committed diagram/layout.json files.
func marshalPrettyMergedLayout(base, override map[string]json.RawMessage) ([]byte, error) {
	merged, err := mergeDiagramViewLayouts(base, override)
	if err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", diagramLayoutPath, err)
	}
	return append(raw, '\n'), nil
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

// readDiagramLayoutFromRoot reads and parses diagram/layout.json inside project
// without following symlinks, returning nil when absent.
func readDiagramLayoutFromRoot(project *os.Root) (map[string]json.RawMessage, error) {
	data, err := designeval.ReadRegularFile(project, diagramLayoutPath, maxLayoutFileBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", diagramLayoutPath, err)
	}
	parsed, err := decodeStrictRawObject(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", diagramLayoutPath, err)
	}
	return parsed, nil
}

// captureExpectedDiagramLayoutTarget inspects diagram/layout.json inside
// project without following symlinks and verifies that it matches committedRaw
// when hasRepo is true.
func captureExpectedDiagramLayoutTarget(
	project *os.Root,
	hasRepo, committedFound bool,
	committedRaw []byte,
) (target expectedDiagramLayoutTarget, parsed map[string]json.RawMessage, retErr error) {
	info, statErr := project.Lstat(diagramLayoutPath)
	if errors.Is(statErr, fs.ErrNotExist) {
		if hasRepo && committedFound {
			return expectedDiagramLayoutTarget{}, nil, errDiagramLayoutConflict
		}
		return expectedDiagramLayoutTarget{exists: false}, nil, nil
	}
	if statErr != nil {
		return expectedDiagramLayoutTarget{}, nil, fmt.Errorf("stat %s: %w", diagramLayoutPath, statErr)
	}
	if !info.Mode().IsRegular() {
		return expectedDiagramLayoutTarget{}, nil, fmt.Errorf("%s must be a regular file, not %s", diagramLayoutPath, info.Mode().Type())
	}
	if hasRepo && !committedFound {
		return expectedDiagramLayoutTarget{}, nil, errDiagramLayoutConflict
	}

	dirFD, closeDir, err := openDiagramDirFD(project)
	if err != nil {
		return expectedDiagramLayoutTarget{}, nil, err
	}
	defer func() {
		retErr = errors.Join(retErr, closeDir())
	}()

	dev, ino, diskRaw, err := readLayoutNamedFileFromDirFD(dirFD, "layout.json")
	if err != nil {
		return expectedDiagramLayoutTarget{}, nil, err
	}
	if hasRepo && !bytes.Equal(diskRaw, committedRaw) {
		return expectedDiagramLayoutTarget{}, nil, errDiagramLayoutConflict
	}
	parsed, err = decodeStrictRawObject(diskRaw)
	if err != nil {
		return expectedDiagramLayoutTarget{}, nil, fmt.Errorf("parse %s: %w", diagramLayoutPath, err)
	}
	return expectedDiagramLayoutTarget{exists: true, dev: dev, ino: ino, raw: diskRaw}, parsed, nil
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

// writeMergedDiagramLayoutToRoot merges overrides over existing by view_key and
// publishes diagram/layout.json inside project, using renameat.NoReplace when
// initially absent and renameat.Exchange when replacing an existing tracked
// file so any concurrent edit in the pre-swap window is preserved intact.
func writeMergedDiagramLayoutToRoot(project *os.Root, expected expectedDiagramLayoutTarget, existing, overrides map[string]json.RawMessage) (preservedPath string, retErr error) {
	formatted, err := marshalPrettyMergedLayout(existing, overrides)
	if err != nil {
		return "", err
	}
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
	_, writeErr := f.Write(formatted)
	syncErr := f.Sync()
	var stagedStat unix.Stat_t
	statStagedErr := unix.Fstat(int(f.Fd()), &stagedStat)
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, statStagedErr, closeErr); err != nil {
		return "", errors.Join(fmt.Errorf("write %s: %w", diagramLayoutPath, err), unlinkIfExistsAt(dirFD, tmpName))
	}
	staged := expectedDiagramLayoutTarget{exists: true, dev: uint64(stagedStat.Dev), ino: stagedStat.Ino, raw: formatted}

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
		if hook := testBeforeExchangeBaselineLayout; hook != nil {
			hook()
		}
		if err := renameat.Exchange(dirFD, tmpName, dirFD, "layout.json"); err != nil {
			cleanupErr := unlinkIfExistsAt(dirFD, tmpName)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
				return "", errors.Join(errDiagramLayoutConflict, cleanupErr)
			}
			return "", errors.Join(fmt.Errorf("publish %s: %w", diagramLayoutPath, err), cleanupErr)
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

// rollbackExchangedLayoutFile attempts a single restoration swap when
// "layout.json" still holds our untouched staged file, unlinks tmpName only
// when it provably holds our staged file (or superseded pre-swap state), and
// otherwise renames tmpName to a visible diagram/layout.json.conflict-<id>
// path so concurrent editor bytes are never unlinked.
func rollbackExchangedLayoutFile(dirFD int, tmpName string, staged expectedDiagramLayoutTarget) (string, error) {
	if !layoutEntryMatches(dirFD, "layout.json", staged) {
		return "", unlinkIfExistsAt(dirFD, tmpName)
	}
	if hook := testBeforeRollbackExchange; hook != nil {
		hook()
	}
	if err := renameat.Exchange(dirFD, tmpName, dirFD, "layout.json"); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
			return "", unlinkIfExistsAt(dirFD, tmpName)
		}
		return preserveDisplacedLayoutFile(dirFD, tmpName), err
	}
	if layoutEntryMatches(dirFD, tmpName, staged) {
		return "", unlinkIfExistsAt(dirFD, tmpName)
	}
	return preserveDisplacedLayoutFile(dirFD, tmpName), nil
}

// preserveDisplacedLayoutFile renames tmpName inside dirFD to a non-hidden
// recoverable filename without overwriting any existing entry, returning its
// repository-relative path so no concurrent editor write is ever deleted.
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

// buildMergedProjectFiles applies layout and review evidence to a prepared
// integration commit using one temporary index. The project worktree is unchanged.
func buildMergedProjectFiles(
	ctx context.Context, repo, parentCommit, prefix, integrationBase, hooks, branch string,
	overrides map[string]json.RawMessage, evidence mergedDesignEvidence,
) (commitOID, designPath string, retErr error) {
	files := map[string][]byte{}
	if len(overrides) != 0 {
		raw, found, err := readGitBlob(ctx, repo, parentCommit, prefix+diagramLayoutPath)
		if err != nil {
			return "", "", err
		}
		var existing map[string]json.RawMessage
		if found {
			existing, err = decodeStrictRawObject(raw)
			if err != nil {
				return "", "", fmt.Errorf("parse %s at %s: %w", diagramLayoutPath, parentCommit, err)
			}
		}
		desired, err := marshalPrettyMergedLayout(existing, overrides)
		if err != nil {
			return "", "", err
		}
		if !bytes.Equal(raw, desired) {
			files[prefix+diagramLayoutPath] = desired
		}
	}
	designPath, design, err := mergedSystemDocument(ctx, repo, parentCommit, prefix)
	if err != nil {
		return "", "", err
	}
	if designPath != "" {
		who, err := runGitRead(ctx, repo, "var", "GIT_COMMITTER_IDENT")
		if err != nil {
			return "", "", err
		}
		name, _, _ := strings.Cut(string(who), " <")
		updated, err := renderMergedDesign(design, evidence, name, integrationBase)
		if err != nil {
			return "", "", err
		}
		if !bytes.Equal(design, updated) {
			files[designPath] = updated
		}
	}
	if len(files) == 0 {
		return parentCommit, designPath, nil
	}

	tmpDir, err := os.MkdirTemp("", "highbay-merged-index-*")
	if err != nil {
		return "", "", fmt.Errorf("create temporary Git index directory: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, os.RemoveAll(tmpDir))
	}()
	index := filepath.Join(tmpDir, "index")
	if _, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "read-tree", parentCommit); err != nil {
		return "", "", err
	}
	if err := writeDesignIndex(ctx, repo, index, slices.Sorted(maps.Keys(files)), func(file string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(files[file])), nil
	}); err != nil {
		return "", "", err
	}
	tree, err := runGitPlumbingWithStdin(ctx, repo, index, nil, "write-tree")
	if err != nil {
		return "", "", err
	}
	sign, err := runGitRead(ctx, repo, "config", "--type=bool", "--default=false", "--get", "commit.gpgsign")
	if err != nil {
		return "", "", err
	}
	args := []string{"commit-tree", tree, "-p", parentCommit, "-m", "Record build review and verification"}
	if strings.TrimSpace(string(sign)) == "true" {
		args = append(args, "-S")
	}
	commit, err := runMergeGit(ctx, repo, hooks, branch, args...)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(commit), designPath, nil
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

// baselineLayoutVersionDigest returns the SHA-256 hex digest of
// baseline_layout.json for ChangeList.Version, or "" when absent.
func (c *ControlPlane) baselineLayoutVersionDigest() (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, err := c.loadBaselineLayoutMapLocked()
	if err != nil || len(m) == 0 {
		return "", err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// currentDesignLayoutVersion observes the saved overlay and working-tree
// file without re-reading the diagram at each workspace poll. Publishing a
// layout replaces the file, so a read can detect the write even if it never
// saw the staged overlay.
func currentDesignLayoutVersion(dir string, dev, ino uint64, overlay string) (string, error) {
	_, project, err := openModuleRootWithIdentity(dir, dev, ino)
	if err != nil {
		return "", err
	}
	info, statErr := project.Lstat(diagramLayoutPath)
	if errors.Is(statErr, fs.ErrNotExist) {
		statErr = nil
	}
	if err := errors.Join(statErr, project.Close()); err != nil {
		return "", err
	}
	version := fmt.Sprintf("%d:%d:%s", dev, ino, overlay)
	if info != nil {
		stat := info.Sys().(*syscall.Stat_t)
		version += fmt.Sprintf(":%d:%d:%d:%d", stat.Ino, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	sum := sha256.Sum256([]byte(version))
	return hex.EncodeToString(sum[:]), nil
}

// loadBaselineLayoutMap loads <cards_dir>/baseline_layout.json under c.mu.RLock.
func (c *ControlPlane) loadBaselineLayoutMap() (map[string]json.RawMessage, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.loadBaselineLayoutMapLocked()
}

// loadBaselineLayoutMapLocked reads <cards_dir>/baseline_layout.json while the
// caller holds c.mu.
func (c *ControlPlane) loadBaselineLayoutMapLocked() (map[string]json.RawMessage, error) {
	if c.cards.lock == nil {
		return nil, errCardsClosed
	}
	path := filepath.Join(c.cards.dir, baselineLayoutFilename)
	raw, err := readCardRegularFileNoFollow(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", baselineLayoutFilename, err)
	}
	parsed, err := decodeStrictRawObject(raw)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", baselineLayoutFilename, err)
	}
	return parsed, nil
}

// saveBaselineLayoutMapLocked atomically writes baseline to
// <cards_dir>/baseline_layout.json while the caller holds c.mu.Lock.
func (c *ControlPlane) saveBaselineLayoutMapLocked(baseline map[string]json.RawMessage) error {
	if c.cards.lock == nil {
		return errCardsClosed
	}
	raw, err := json.Marshal(baseline)
	if err != nil {
		return fmt.Errorf("encode %s: %w", baselineLayoutFilename, err)
	}
	tmpPath := filepath.Join(c.cards.dir, baselineLayoutTempFilename)
	dstPath := filepath.Join(c.cards.dir, baselineLayoutFilename)
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open staging %s: %w", baselineLayoutFilename, err)
	}
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write %s: %w", baselineLayoutFilename, err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("publish %s: %w", baselineLayoutFilename, err)
	}
	return syncDir(c.cards.dir)
}

// clearBaselineLayoutLocked removes <cards_dir>/baseline_layout.json once
// written to diagram/layout.json while the caller holds c.mu.Lock.
func (c *ControlPlane) clearBaselineLayoutLocked() error {
	if c.cards.lock == nil {
		return errCardsClosed
	}
	err := os.Remove(filepath.Join(c.cards.dir, baselineLayoutFilename))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(c.cards.dir)
}

// readProjectDiagramLayout prefers the layout in the bound workspace so a
// saved arrangement is visible before commit. It reads the captured Git
// commit if no layout file is present in the workspace.
func readProjectDiagramLayout(
	ctx context.Context, wsDir string, wsDev, wsIno uint64, repo, prefix, commit string,
) (map[string]json.RawMessage, error) {
	if wsDir != "" {
		_, project, err := openModuleRootWithIdentity(wsDir, wsDev, wsIno)
		if err != nil {
			return nil, err
		}
		diskLayout, readErr := readDiagramLayoutFromRoot(project)
		if err := errors.Join(readErr, project.Close()); err != nil {
			return nil, err
		}
		if diskLayout != nil {
			return diskLayout, nil
		}
	}
	if commit == "" {
		return nil, nil
	}
	raw, found, err := readGitBlob(ctx, repo, commit, prefix+diagramLayoutPath)
	if err != nil || !found {
		return nil, err
	}
	parsed, err := decodeStrictRawObject(raw)
	if err != nil {
		return nil, fmt.Errorf("parse committed %s: %w", diagramLayoutPath, err)
	}
	return parsed, nil
}
