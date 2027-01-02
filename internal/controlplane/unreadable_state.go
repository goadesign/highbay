// This file owns the way on from saved state Highbay could not read: a saved
// request or the project's build history. The workspace, the change list, a
// failed read of one request, a refused design check and a refused build start
// all ask recovery, so none of them names another step than the others do.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"syscall"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	// recoveryRetry reads the same file again. Nothing was lost.
	recoveryRetry genhighbay.UnreadableRecovery = "retry"
	// recoveryResetProject has the owner run highbay reset.
	recoveryResetProject genhighbay.UnreadableRecovery = "reset_project"
	// recoveryNewRequest has the owner send the lost request again.
	recoveryNewRequest genhighbay.UnreadableRecovery = "new_request"

	// unreadableRequest and unreadableBuildHistory name what could not be read.
	unreadableRequest      genhighbay.UnreadableSubject = "request"
	unreadableBuildHistory genhighbay.UnreadableSubject = "build_history"
)

const (
	// resetAdvice and retryAdvice tell an agent how to go on. Several tools
	// return them, so they name none.
	resetAdvice = "An older version of Highbay may have saved it, or its file is damaged. " +
		"Do not repeat this call until the project is reset. " +
		"Tell the person to run highbay reset in the project folder. " +
		"It removes everything Highbay saved for this project, including requests that still open. " +
		"Project files, branches and commits stay."
	retryAdvice = "Repeat this call once. " +
		"If it still fails, tell the person to check disk access and file permissions for Highbay's saved project files."

	// designNeedsReset and designNotOpened tell the Architect why a design
	// check or a draft update did not start. savedStateName fills the blank.
	designNeedsReset = "Highbay can't read %s, so it can't work on this design. " + resetAdvice
	designNotOpened  = "Highbay couldn't open %s, so it couldn't work on this design. " + retryAdvice

	// requestTextLost tells the project owner to send a request again.
	requestTextLost = "Highbay can't read the text submitted for this request. It is damaged or missing. " +
		"To go on with this work, start a new request."

	// buildStartNeedsReset and buildStartNotOpened tell the project owner why a
	// build did not start.
	buildStartNeedsReset = "Highbay can’t read this project’s build history, so it can’t start this build. " +
		"To reset, run highbay reset in the project folder. " +
		"It removes everything Highbay saved for this project, including requests that still open. " +
		"Your project files, branches and commits stay."
	buildStartNotOpened = "Highbay couldn’t open this project’s build history, so it didn’t start this build. " +
		"Nothing was removed. If retrying keeps failing, check disk access and file permissions for Highbay’s saved project files."
)

// unreadableCard names the card file of changeID, whose card or submitted text
// failed to load with err.
func unreadableCard(changeID string, err error) unreadableChangeFile {
	return unreadableChangeFile{name: records.CardFileName(changeID), changeID: changeID, err: err}
}

// recovery returns what the project owner can do about the record. A file the
// system refused to open may open later. Otherwise its contents are lost: only
// a request without a design can be sent again on its own, and everything else
// can stop later design checks and builds until the project is reset.
func (f unreadableChangeFile) recovery() genhighbay.UnreadableRecovery {
	switch {
	case couldNotOpen(f.err):
		return recoveryRetry
	case f.withoutDesign:
		return recoveryNewRequest
	default:
		return recoveryResetProject
	}
}

// refuseUnreadableDesign returns the Architect's refusal for a design check or
// a draft update that needs every saved design. Of several unreadable requests it names one
// that needs the reset, because retrying can't help while that one is there.
// The caller holds the card lock and passes at least one request.
func (c *ControlPlane) refuseUnreadableDesign(ctx context.Context, unreadable []unreadableChangeFile) error {
	named := unreadable[max(0, slices.IndexFunc(unreadable, func(file unreadableChangeFile) bool {
		return file.recovery() == recoveryResetProject
	}))]
	subject := savedStateName(named.state(c.cards.cardBrief(c.team.Owner, named.name)))
	return named.refuse(ctx, fmt.Sprintf(designNeedsReset, subject), fmt.Sprintf(designNotOpened, subject))
}

// refuseDesignWithoutHistory returns the Architect's refusal for a design
// check or a draft update that could not read the project's build history.
func refuseDesignWithoutHistory(ctx context.Context, err error) error {
	history := unreadableChangeFile{name: openBuildRecordFile, err: err}
	subject := savedStateName(history.state(briefRecord{}))
	return history.refuse(ctx, fmt.Sprintf(designNeedsReset, subject), fmt.Sprintf(designNotOpened, subject))
}

// refuseBuildWithoutHistory returns the owner's refusal for a build start that
// could not read the project's build history. Without the history Highbay can't
// tell which agreements are already built, so it starts nothing and leaves the
// file where it is.
func refuseBuildWithoutHistory(ctx context.Context, err error) error {
	return unreadableChangeFile{name: openBuildRecordFile, err: err}.refuse(ctx, buildStartNeedsReset, buildStartNotOpened)
}

// refuse returns needsReset as a conflict, which repeating the call can't
// clear, or notOpened as unavailable, which it can. The caller's span keeps
// the read failure, which neither message repeats.
func (f unreadableChangeFile) refuse(ctx context.Context, needsReset, notOpened string) error {
	f.recordFailure(ctx)
	if f.recovery() == recoveryRetry {
		return genhighbay.MakeUnavailable(errors.New(notOpened))
	}
	return genhighbay.MakeConflict(errors.New(needsReset))
}

// openOwnedCard returns the saved request for get_change. When its file can't
// be read, the error names it and the step that helps. The person's page opens
// the design next, so for the person a lost design file closes the request
// here as it does in the workspace. The caller holds the card lock.
func (c *ControlPlane) openOwnedCard(ctx context.Context, principal Principal, changeID string) (storedChangeCard, error) {
	record, err := c.ownedCardWorkflow(principal.ID, changeID)
	if err == nil && principal.Kind == CallerUser {
		err = c.cards.checkCurrentEvidence(record)
	}
	if err == nil || expectedRequestRefusal(err) {
		return record, err
	}
	file := unreadableCard(changeID, err)
	return storedChangeCard{}, file.readError(ctx, c.cards.cardBrief(principal.ID, file.name))
}

// readSubmittedText returns the text the owner submitted for changeID. When it
// can't be read, the error names the request and the step that helps, as the
// workspace does for the same request. Text that is missing from a request
// with a saved card or folder is lost. An ID with neither is not found, and so
// is a request whose text or card shows another owner.
func (c *ControlPlane) readSubmittedText(ctx context.Context, owner, changeID string) (briefRecord, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	notFound := genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	brief, found, err := c.cards.loadBrief(changeID)
	if found {
		if brief.Owner != owner {
			return briefRecord{}, notFound
		}
		return brief, nil
	}
	record, hasCard, cardErr := c.cards.loadWorkflow(changeID)
	if hasCard {
		if record.owner != owner {
			return briefRecord{}, notFound
		}
		cardErr = c.cards.checkCurrentEvidence(record)
	}
	file := unreadableCard(changeID, cardErr)
	switch {
	case cardErr != nil:
		// The card or its design failed to load too. That error decides the step.
	case hasCard:
		file.err, file.withoutDesign = cmp.Or(err, errNoOriginalBrief), record.withoutDesign()
	default:
		file.err, file.withoutDesign = cmp.Or(err, c.cards.missingBrief(changeID)), true
		if file.err == nil {
			return briefRecord{}, notFound
		}
	}
	return briefRecord{}, file.readError(ctx, briefRecord{})
}

// state returns what the workspace, the change list and a failed read say
// about the file. brief is the request's submitted text, when that reads.
func (f unreadableChangeFile) state(brief briefRecord) *genhighbay.UnreadableWorkspaceChange {
	state := &genhighbay.UnreadableWorkspaceChange{Subject: unreadableRequest, Recovery: f.recovery()}
	switch {
	case f.name == openBuildRecordFile:
		state.Subject = unreadableBuildHistory
	case brief.ChangeID != "":
		summary := briefSummary(brief.Brief)
		state.ChangeID, state.Summary = &brief.ChangeID, &summary
	case f.changeID != "":
		state.ChangeID = &f.changeID
	}
	return state
}

// readError returns the typed error of a read the file keeps closed. The
// caller's span keeps the read failure, which the message does not repeat.
func (f unreadableChangeFile) readError(ctx context.Context, brief briefRecord) error {
	f.recordFailure(ctx)
	state := f.state(brief)
	message := requestTextLost
	switch state.Recovery {
	case recoveryRetry:
		message = fmt.Sprintf("Highbay couldn't open %s. ", savedStateName(state)) + retryAdvice
	case recoveryResetProject:
		message = fmt.Sprintf("Highbay can't read %s. ", savedStateName(state)) + resetAdvice
	}
	return &genhighbay.UnreadableSavedState{Name: "saved_state_unreadable", Message: message, State: state}
}

// recordFailure keeps the read failure on the caller's span.
func (f unreadableChangeFile) recordFailure(ctx context.Context) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(f.err)
	span.SetStatus(codes.Error, "read saved state")
}

// savedStateName names the request or the build history in an agent's message.
func savedStateName(state *genhighbay.UnreadableWorkspaceChange) string {
	switch {
	case state.Subject == unreadableBuildHistory:
		return "this project's build history"
	case state.Summary != nil:
		return fmt.Sprintf("the saved request %q (%s)", *state.Summary, *state.ChangeID)
	default:
		return "a saved request"
	}
}

// couldNotOpen reports whether the system refused to open or read a saved file
// this time, as when the disk is away, too many files are open or permissions
// changed, or Highbay is closing and read nothing. A file that is missing or is
// not a regular file is damaged state instead: reading it again returns the
// same result.
func couldNotOpen(err error) bool {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, records.ErrClosed) {
		return true
	}
	var refused syscall.Errno
	if !errors.As(err, &refused) {
		return false
	}
	switch refused {
	case syscall.ENOENT, syscall.ENOTDIR, syscall.EISDIR, syscall.ELOOP:
		return false
	default:
		return true
	}
}
