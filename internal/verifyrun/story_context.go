// This file owns immutable Story context on accepted verification requests.
package verifyrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// StoryContext records the agreement of the build accepted for a run.
	// Standalone CLI runs without a Change Card build record the zero value.
	StoryContext struct {
		// State distinguishes absent historical evidence from a recorded empty Story.
		State StoryContextState `json:"state"`
		// BuildNumber identifies the accepted numbered build when recorded.
		BuildNumber int `json:"build_number,omitempty"`
		// BuildStartedAt distinguishes later starts of the same agreement.
		BuildStartedAt time.Time `json:"build_started_at,omitzero"`
		// TargetID binds verification to the accepted target within a numbered build.
		TargetID string `json:"target_id,omitempty"`
		// BaseGeneration binds a Studio verification run to one base generation.
		BaseGeneration *int `json:"base_generation,omitempty"`
		// Stories is the immutable agreed Story; an empty recorded list is valid.
		Stories []designeval.StorySummary `json:"stories,omitempty"`
		// Agreements pins the ordered revisions and flow changes checked by this run.
		Agreements []AgreementEvidence `json:"agreements,omitempty"`
		// CheckedServices names the services whose existing checks passed for the candidate.
		CheckedServices []string `json:"checked_services,omitempty"`
		// ServiceLocations records where those services lived at acceptance.
		// Failure diagnostics refer to these paths even after the build moves.
		ServiceLocations map[string]importguard.ServiceLocation `json:"service_locations,omitempty"`
		// TestCoverage freezes the selected accepted writer report; operator-evaluator requests omit it rather than invent a statement.
		TestCoverage *TestCoverageSnapshot `json:"test_coverage,omitempty"`
	}

	// AgreementEvidence names the exact agreement and its changes to finished flows.
	AgreementEvidence struct {
		// ChangeID identifies the Change Card whose agreement contributed to the target.
		ChangeID string `json:"change_id"`
		// RequestRevision identifies the approved design revision.
		RequestRevision string `json:"request_revision"`
		// Summary is the title the owner agreed to at that revision.
		Summary string `json:"summary"`
		// FlowKeys includes added, modified and removed flow keys in design order.
		FlowKeys []string `json:"flow_keys"`
	}

	// StoryContextState is a closed persistence enum; zero has explicit meaning.
	StoryContextState uint8
)

const (
	// StoryNotRecorded means the run carries no Story snapshot.
	StoryNotRecorded StoryContextState = iota
	// StoryRecorded means the run carries the accepted build's Story snapshot.
	StoryRecorded
)

// MarshalJSON always writes the explicit state, including for a zero context.
func (s StoryContextState) MarshalJSON() ([]byte, error) {
	switch s {
	case StoryNotRecorded:
		return []byte(`"not_recorded"`), nil
	case StoryRecorded:
		return []byte(`"recorded"`), nil
	default:
		return nil, fmt.Errorf("unknown Story context state %d", s)
	}
}

// UnmarshalJSON rejects undeclared storage states rather than guessing evidence.
func (s *StoryContextState) UnmarshalJSON(raw []byte) error {
	var state string
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	switch state {
	case "not_recorded":
		*s = StoryNotRecorded
	case "recorded":
		*s = StoryRecorded
	default:
		return fmt.Errorf("unknown Story context state %q", state)
	}
	return nil
}

// MissingStoryTests compares a completed project suite's public declaration
// with the finished flows of the accepted Story. Unfinished runs and suites
// without a known mapping have no missing-test decision. A cleanup replay uses
// verification already authorized at landing. An invalid saved Story cannot
// establish coverage.
func (r Run) MissingStoryTests() ([]designeval.StoryScenario, error) {
	if r.State.Kind != StateCompleted || r.Request.Plan.Tests != verify.TestsWritten ||
		r.Request.StoryContext.State != StoryRecorded || r.Request.ReplaysRunID != "" {
		return nil, nil
	}
	required, _, err := designeval.StoryScenarios(r.Request.StoryContext.Stories)
	if err != nil || len(required) == 0 {
		return nil, err
	}
	declared := make(map[string]struct{}, len(r.State.Report.Suite.Scenarios))
	for _, scenario := range r.State.Report.Suite.Scenarios {
		if !scenario.Holdout {
			declared[scenario.ID] = struct{}{}
		}
	}
	return slices.DeleteFunc(required, func(test designeval.StoryScenario) bool {
		_, found := declared[test.Scenario]
		return found
	}), nil
}

// Passed reports whether the saved run's suite passed and its declaration
// covers the required public Story tests where the project has a mapping.
// The original report's verdict remains evidence about its own declaration.
func (r Run) Passed() bool {
	if r.State.Kind != StateCompleted || !r.State.Report.Passed {
		return false
	}
	missing, err := r.MissingStoryTests()
	return err == nil && len(missing) == 0
}

// UnmarshalJSON decodes explicitly present context at the storage boundary.
// It checks shape only: acceptance policy (check) runs in Start, so a saved
// record is never re-judged by rules that changed after it was accepted.
// The request reader requires this field in every saved request.
func (s *StoryContext) UnmarshalJSON(raw []byte) error {
	type plain StoryContext
	value := struct {
		*plain
		State *StoryContextState `json:"state"`
		// Keep presence until the snapshot's generated codec owns decoding;
		// a malformed explicit value is not missing historical evidence.
		TestCoverage json.RawMessage `json:"test_coverage"`
	}{plain: new(plain)}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("Story context has trailing data")
	}
	if value.State == nil {
		return errors.New("Story context state is required")
	}
	value.plain.State = *value.State
	if len(value.TestCoverage) > 0 {
		var coverage TestCoverageSnapshot
		if err := coverage.UnmarshalJSON(value.TestCoverage); err != nil {
			return fmt.Errorf("test coverage: %w", err)
		}
		value.plain.TestCoverage = &coverage
	}
	*s = StoryContext(*value.plain)
	return nil
}

// check enforces build binding, validates recorded coverage references
// against each scenario's candidate IDs from the recorded basis (a Studio
// build's candidates are its flows' own), and forbids evidence on a
// not-recorded context. Start calls it when a run is accepted; reading a
// saved request never does.
func (s StoryContext) check() error {
	switch s.State {
	case StoryNotRecorded:
		if s.BuildNumber != 0 || !s.BuildStartedAt.IsZero() || s.TargetID != "" || s.BaseGeneration != nil ||
			len(s.Stories) != 0 || s.TestCoverage != nil ||
			len(s.Agreements) != 0 || len(s.CheckedServices) != 0 || len(s.ServiceLocations) != 0 {
			return errors.New("not-recorded Story context must not carry build evidence")
		}
	case StoryRecorded:
		if s.BuildNumber < 1 || s.BuildStartedAt.IsZero() {
			return errors.New("recorded Story context requires its build number and start")
		}
		if s.BaseGeneration != nil && *s.BaseGeneration < 0 {
			return errors.New("recorded Story context base_generation must be non-negative")
		}
		if len(s.Agreements) != 0 && (s.TargetID == "" || s.BaseGeneration == nil) {
			return errors.New("recorded agreements require their target and base generation")
		}
		for service := range s.ServiceLocations {
			if !slices.Contains(s.CheckedServices, service) {
				return fmt.Errorf("recorded location for unchecked service %q", service)
			}
		}
		seen := make(map[string]bool, len(s.Agreements))
		for _, agreement := range s.Agreements {
			if agreement.ChangeID == "" || agreement.RequestRevision == "" || agreement.Summary == "" || seen[agreement.ChangeID] {
				return errors.New("recorded agreement requires a unique change, revision and summary")
			}
			seen[agreement.ChangeID] = true
		}
		scenarios, _, err := designeval.StoryScenarios(s.Stories)
		if err != nil {
			return fmt.Errorf("recorded Story context: %w", err)
		}
		if s.TestCoverage != nil {
			candidates := testwriter.CandidatesFor(scenarios, s.TestCoverage.Answers)
			if err := testwriter.ValidateCoverageReferences(
				s.TestCoverage.CoverageStatements, candidates,
			); err != nil {
				return fmt.Errorf("test coverage: %w", err)
			}
		}
	default:
		return fmt.Errorf("unknown Story context state %d", s.State)
	}
	return nil
}
