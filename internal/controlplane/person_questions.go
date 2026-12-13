// This file accepts agent questions to the project owner: it derives the
// asking role, handle, and subject from the authenticated principal and the
// role's current assignment, then forwards the question to the project team
// owner, which saves and posts it.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/codes"
)

// AskPerson saves one agent question to the project owner through the team
// owner. The Architect (guide) supplies the subject, validated against a
// Change Card or brief this caller owns; every other role leaves subject
// absent and Highbay derives it from the role's current assignment — the
// open build's change for Builder and Tester, the oldest owed review's
// change for the Skeptic, and the project for roles whose assignment names
// no change. The result carries the saved question and the answers awaiting
// this agent.
func (c *ControlPlane) AskPerson(
	ctx context.Context, p *genhighbay.AskPersonPayload,
) (*genhighbay.AskPersonResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	subject, err := c.personQuestionSubject(principal, p.Subject)
	if err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.ask_person")
	defer span.End()
	result, err := team.AskPersonQuestion(
		ctx, string(principal.Kind), principal.CallerID, strings.TrimSpace(p.Question), subject)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "ask person")
		return nil, err
	}
	return result, nil
}

// WithdrawQuestion withdraws the calling agent's own open person question
// through the team owner and returns the agent's undelivered answers.
func (c *ControlPlane) WithdrawQuestion(
	ctx context.Context, p *genhighbay.WithdrawQuestionPayload,
) (*genhighbay.WithdrawQuestionResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.withdraw_question")
	defer span.End()
	result, err := team.WithdrawPersonQuestion(
		ctx, string(principal.Kind), principal.CallerID, p.QuestionID, strings.TrimSpace(p.Reason))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "withdraw question")
		return nil, err
	}
	return result, nil
}

// DismissPersonQuestion silently dismisses one open person question from
// Needs you through the team owner, without posting to Chorus or waking the
// asking agent. Only the project owner's browser session may call it.
func (c *ControlPlane) DismissPersonQuestion(ctx context.Context, p *genhighbay.DismissPersonQuestionPayload) error {
	if strings.TrimSpace(p.QuestionID) == "" {
		return genhighbay.MakeUnprocessable(errors.New("dismiss_person_question needs the question_id to dismiss"))
	}
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	return team.DismissPersonQuestion(ctx, p.QuestionID)
}

// personQuestionSubject resolves the subject ask_person records for one
// caller. The Architect supplies it and Highbay validates a named change
// against a card or brief this caller owns; every other role must omit it
// and Highbay derives the subject from the role's current assignment.
func (c *ControlPlane) personQuestionSubject(
	principal Principal, supplied *genhighbay.PersonQuestionSubject,
) (*genhighbay.PersonQuestionSubject, error) {
	if principal.Kind == CallerGuide {
		if supplied == nil {
			return nil, genhighbay.MakeUnprocessable(
				errors.New("ask_person from the Architect needs a subject: the change_id it is about, or the project"))
		}
		changeID, isChange := personQuestionChangeID(supplied)
		if !isChange {
			return supplied, nil
		}
		c.mu.RLock()
		defer c.mu.RUnlock()
		card, cardExists, err := c.cards.load(changeID)
		if err != nil {
			return nil, err
		}
		allowed := cardExists && card.owner == principal.ID
		if !allowed {
			brief, briefExists, briefErr := c.cards.loadBrief(changeID)
			if briefErr != nil {
				return nil, briefErr
			}
			allowed = briefExists && brief.Owner == principal.ID
		}
		if !allowed {
			return nil, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", changeID))
		}
		return supplied, nil
	}
	if supplied != nil {
		return nil, genhighbay.MakeUnprocessable(
			errors.New("do not supply subject; Highbay derives it from your assignment"))
	}
	switch principal.Kind {
	case CallerBuilder, CallerTestWriter:
		c.mu.RLock()
		defer c.mu.RUnlock()
		open, found, err := c.cards.loadOpenBuild()
		if err != nil {
			return nil, err
		}
		if found && open.ChangeID != "" {
			return personQuestionChangeSubject(open.ChangeID), nil
		}
		return personQuestionProjectSubject(), nil
	case CallerSkeptic:
		c.mu.RLock()
		defer c.mu.RUnlock()
		changeID, found, err := c.oldestOwedSkepticChange()
		if err != nil {
			return nil, err
		}
		if found {
			return personQuestionChangeSubject(changeID), nil
		}
		return personQuestionProjectSubject(), nil
	default:
		return personQuestionProjectSubject(), nil
	}
}

// oldestOwedSkepticChange returns the change of the Skeptic's oldest owed
// review: an unreported early-agreement review, or a complete Studio draft
// whose review is pending or running, ordered by the global draft sequence
// the same way assignmentGenerations orders its notices. The caller holds
// c.mu.
func (c *ControlPlane) oldestOwedSkepticChange() (string, bool, error) {
	cards, err := c.cards.all()
	if err != nil {
		return "", false, err
	}
	var best string
	var bestSeq uint64
	for _, rec := range cards {
		if rec.owner != c.team.Owner {
			continue
		}
		consider := func(changeID string, seq uint64) {
			if best == "" || seq < bestSeq {
				best, bestSeq = changeID, seq
			}
		}
		if waived := rec.earlyAgreementReview; waived.ProposalRevision != "" && waived.ReportDigest == "" {
			consider(rec.card.ChangeID, cmp.Or(rec.skepticPass.DraftSeq, rec.draftSeq))
		}
		if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
			continue
		}
		latest := rec.latest()
		if !isCompleteStudioDraft(latest.systemEval) {
			continue
		}
		if latest.skepticStatus == skepticStatusPending || latest.skepticStatus == skepticStatusRunning {
			consider(rec.card.ChangeID, cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq))
		}
	}
	return best, best != "", nil
}

// personQuestionChangeSubject builds the subject naming one saved change.
func personQuestionChangeSubject(changeID string) *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectChangeID(genhighbay.QuestionSubjectBranchChangeID(changeID)),
	}
}

// personQuestionProjectSubject builds the subject naming the whole project.
func personQuestionProjectSubject() *genhighbay.PersonQuestionSubject {
	return &genhighbay.PersonQuestionSubject{
		Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
	}
}

// personQuestionChangeID reads the change_id branch of a supplied subject.
// The second result is false only for the project branch.
func personQuestionChangeID(subject *genhighbay.PersonQuestionSubject) (string, bool) {
	changeID, ok := subject.Subject.AsChangeID()
	return string(changeID), ok
}
