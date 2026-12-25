// This file reads saved run requests and preserves their identity on errors.
package verifyrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runIdentity contains the fields that attribute a damaged record to its
// owner, change, target, and build. decodeRequest reads them only when it
// cannot decode the saved request.
type runIdentity struct {
	RunID        string    `json:"run_id"`
	Owner        string    `json:"owner"`
	ChangeID     string    `json:"change_id"`
	AcceptedAt   time.Time `json:"accepted_at"`
	ReplaysRunID string    `json:"replays_run_id"`
	StoryContext struct {
		TargetID       string    `json:"target_id"`
		BuildNumber    int       `json:"build_number"`
		BuildStartedAt time.Time `json:"build_started_at"`
	} `json:"story_context"`
}

// ReadRequest reads the exact saved request without loading the run's result
// or report. Callers must check ownership and use the request as evidence
// only on success. A decode error can carry partial identity for diagnostics.
func ReadRequest(root, runID string) (Request, error) {
	if !runIDPattern.MatchString(runID) {
		return Request{}, fmt.Errorf("run ID %q is not 32 lowercase hex characters", runID)
	}
	return readRequest(filepath.Join(root, runID))
}

// readRequest decodes the run's request.json and validates its
// directory identity, owner, and acceptance time. Once Decode succeeds, req is
// returned alongside any validation error so callers can still check req.Owner
// before reporting read failures.
func readRequest(dir string) (Request, error) {
	raw, err := os.ReadFile(filepath.Join(dir, requestFile))
	if err != nil {
		return Request{}, fmt.Errorf("read run request: %w", err)
	}
	return decodeRequest(filepath.Base(dir), raw)
}

// decodeRequest reads a saved request, ignoring removed fields in its JSON
// envelope and checking its directory identity, owner, and acceptance time.
// Start applies the acceptance policy before saving the record. On a read
// error, the result carries any decoded identity so listings can report
// the damaged run to its owner.
func decodeRequest(wantRunID string, raw []byte) (Request, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var req Request
	// Require the stored context independently of its meaningful zero value.
	type requestFields Request
	file := struct {
		*requestFields
		StoryContext *StoryContext `json:"story_context"`
	}{requestFields: (*requestFields)(&req)}
	if err := dec.Decode(&file); err != nil {
		var identity runIdentity
		if idErr := json.Unmarshal(raw, &identity); idErr == nil {
			req = Request{
				RunID:        identity.RunID,
				Owner:        identity.Owner,
				ChangeID:     identity.ChangeID,
				AcceptedAt:   identity.AcceptedAt,
				ReplaysRunID: identity.ReplaysRunID,
				StoryContext: StoryContext{
					TargetID:       identity.StoryContext.TargetID,
					BuildNumber:    identity.StoryContext.BuildNumber,
					BuildStartedAt: identity.StoryContext.BuildStartedAt,
				},
			}
		}
		return req, fmt.Errorf("decode run request: %w", err)
	}
	if file.StoryContext != nil {
		req.StoryContext = *file.StoryContext
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return req, errors.New("decode run request: unexpected trailing data")
	}
	if !runIDPattern.MatchString(req.RunID) || req.RunID != wantRunID {
		return req, fmt.Errorf("decode run request: run_id %q does not match directory %q", req.RunID, wantRunID)
	}
	if strings.TrimSpace(req.Owner) == "" {
		req.Owner = ""
		return req, errors.New("decode run request: owner is required")
	}
	if req.AcceptedAt.IsZero() {
		return req, errors.New("decode run request: accepted_at is required")
	}
	if file.StoryContext == nil {
		return req, errors.New("decode run request: story_context is required")
	}
	return req, nil
}

// checkReplayIdentity requires a replay to name a separate accepted Story run.
func checkReplayIdentity(req Request) error {
	if req.ReplaysRunID != "" && (req.ReplaysRunID == req.RunID ||
		!runIDPattern.MatchString(req.ReplaysRunID) || req.StoryContext.State != StoryRecorded) {
		return errors.New("a replay must name a separate run and record its accepted Story")
	}
	return nil
}
