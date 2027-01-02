// This file owns the way on from saved state Highbay could not read: a saved
// request or the project's build history. The workspace, the change list, a
// refused design check and a refused build start all ask recovery, so the page
// never names another step than the refusal does.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"syscall"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
	// designNeedsReset and designNotOpened tell the Architect why a design
	// check or a draft update did not start. The name of what could not be read
	// fills the blank. Several tools return them, so they name none.
	designNeedsReset = "Highbay can't read %s, so it can't work on this design. " +
		"An older version of Highbay may have saved it. Do not repeat this call until the project is reset. " +
		"Tell the person to run highbay reset in the project folder. " +
		"It removes everything Highbay saved for this project, including requests that still open. " +
		"Project files, branches and commits stay."
	designNotOpened = "Highbay couldn't open %s, so it couldn't work on this design. Repeat this call. " +
		"If it still fails, tell the person to check disk access and file permissions for Highbay's saved project files."

	// buildStartNeedsReset and buildStartNotOpened tell the project owner why a
	// build did not start.
	buildStartNeedsReset = "Highbay can’t read this project’s build history, so it can’t start this build. " +
		"To reset, run highbay reset in the project folder. " +
		"It removes everything Highbay saved for this project, including requests that still open. " +
		"Your project files, branches and commits stay."
	buildStartNotOpened = "Highbay couldn’t open this project’s build history, so it didn’t start this build. " +
		"Nothing was removed. If retrying keeps failing, check disk access and file permissions for Highbay’s saved project files."
)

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
	subject := "a saved request"
	brief, found, err := c.cards.loadBriefDirectory(strings.TrimSuffix(named.name, ".json"))
	if err == nil && found && brief.Owner == c.team.Owner {
		subject = fmt.Sprintf("the saved request %q (%s)", briefSummary(brief.Brief), brief.ChangeID)
	}
	return named.refuse(ctx, fmt.Sprintf(designNeedsReset, subject), fmt.Sprintf(designNotOpened, subject))
}

// refuseDesignWithoutHistory returns the Architect's refusal for a design
// check or a draft update that could not read the project's build history.
func refuseDesignWithoutHistory(ctx context.Context, err error) error {
	const subject = "this project's build history"
	return unreadableChangeFile{name: openBuildRecordFile, err: err}.refuse(
		ctx, fmt.Sprintf(designNeedsReset, subject), fmt.Sprintf(designNotOpened, subject),
	)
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
	span := trace.SpanFromContext(ctx)
	span.RecordError(f.err)
	span.SetStatus(codes.Error, "read saved state")
	if f.recovery() == recoveryRetry {
		return genhighbay.MakeUnavailable(errors.New(notOpened))
	}
	return genhighbay.MakeConflict(errors.New(needsReset))
}

// couldNotOpen reports whether the system refused to open or read a saved file
// this time, as when the disk is away, too many files are open or permissions
// changed. A file that is missing or is not a regular file is damaged state
// instead: reading it again returns the same result.
func couldNotOpen(err error) bool {
	if errors.Is(err, fs.ErrPermission) {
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
