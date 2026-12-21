// This file resolves an owner's requested subject against the evaluated proposal.
package controlplane

import (
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// designChangeSubjectName holds the original subject and its enclosing Flow.
// The Flow title is present only for steps and Examples.
type designChangeSubjectName struct {
	title     string
	flowTitle *string
}

// designChangeSubject finds the name of one subject in the named revision.
// An empty title means the subject is absent or ambiguous.
func (record storedChangeCard) designChangeSubject(
	revision storedRevision, target genhighbay.DesignChangeTarget,
) (designChangeSubjectName, error) {
	workflow, err := record.revisionWorkflow(revision)
	if err != nil || workflow == nil {
		return designChangeSubjectName{}, err
	}
	if _, ok := target.AsScope(); ok {
		return designChangeSubjectName{title: "Whole proposal"}, nil
	}
	flow, isFlow := target.AsFlow()
	step, isStep := target.AsStep()
	example, isExample := target.AsExample()
	var flowKey string
	switch {
	case isFlow:
		flowKey = flow.FlowKey
	case isStep:
		flowKey = step.FlowKey
	case isExample:
		flowKey = example.FlowKey
	}
	var selected *genhighbay.StudioFlow
	for _, candidate := range workflow.Flows {
		if candidate == nil || candidate.Key != flowKey {
			continue
		}
		if selected != nil {
			return designChangeSubjectName{}, nil
		}
		selected = candidate
	}
	if selected == nil {
		return designChangeSubjectName{}, nil
	}
	flowTitle := strings.TrimSpace(selected.Title)
	if flowTitle == "" {
		flowTitle = selected.Story
	}
	if isFlow {
		return designChangeSubjectName{title: flowTitle}, nil
	}
	var title string
	if isStep {
		for i, candidate := range selected.Steps {
			if candidate != nil && candidate.Key == step.StepKey {
				if title != "" {
					return designChangeSubjectName{}, nil
				}
				title = strings.TrimSpace(candidate.Summary)
				if title == "" {
					title = fmt.Sprintf("Step %d", i+1)
				}
			}
		}
	} else if isExample {
		for i, candidate := range selected.Examples {
			if candidate != nil && candidate.Key == example.ExampleKey {
				if title != "" {
					return designChangeSubjectName{}, nil
				}
				title = strings.TrimSpace(candidate.Title)
				if title == "" {
					title = fmt.Sprintf("Example %d", i+1)
				}
			}
		}
	}
	return designChangeSubjectName{title: title, flowTitle: &flowTitle}, nil
}

// designChangeRequestAttention keeps a request open when its original subject
// is no longer identified by the current design. Only the owner can withdraw it.
func (record storedChangeCard) designChangeRequestAttention(
	revision storedRevision, target genhighbay.DesignChangeTarget,
) (*genhighbay.DesignUpdateObstacle, error) {
	subject, err := record.designChangeSubject(revision, target)
	if err != nil || subject.title != "" {
		return nil, err
	}
	attention := genhighbay.NewDesignUpdateObstacleCannotApply(
		&genhighbay.DesignUpdateObstacleBranchCannotApply{
			Reason: "The current design no longer identifies the requested part. Review the current design and withdraw this request if you want to replace it.",
		},
	)
	return &attention, nil
}
