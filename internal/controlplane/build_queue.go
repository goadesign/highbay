// This file owns the project's build queue: the agreed changes waiting to
// build in the user's priority order, the user's pause of automatic starts,
// and the server-owned runner that starts the next queued change when no open
// build holds the queue.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// buildQueueFile is the saved build queue. An absent file is an empty,
	// unpaused queue. Callers hold c.mu to read or replace it.
	buildQueueFile struct {
		// Paused holds automatic starts; the open build is unaffected.
		Paused bool `json:"paused"`
		// Entries are the queued changes in the user's priority order.
		Entries []queuedBuild `json:"entries"`
	}

	// queuedBuild pins one agreed change to the revision the user agreed to.
	queuedBuild struct {
		// ChangeID and RequestRevision name the change and its agreed revision.
		ChangeID        string `json:"change_id"`
		RequestRevision string `json:"request_revision"`
		// LastError is the user-facing reason the last automatic start was
		// refused; the runner skips the entry while it is set.
		LastError string `json:"last_error,omitempty"`
	}
)

var (
	// errQueueTurnChanged means the user paused, removed or reordered the
	// queue, or moved the project to another commit, after the runner chose the
	// entry it was starting, so the start saved nothing.
	errQueueTurnChanged = errors.New("the build queue changed before the start was saved")
	// errQueueHeld means the start's own read found an open build that holds
	// the queue, so the start saved nothing; its merge or drop wakes the runner.
	errQueueHeld = errors.New("an open build holds the build queue")
)

const (
	// buildQueueRecordFile is excluded from the card store's hashed-card enumeration.
	buildQueueRecordFile = "build_queue.json"
	// buildQueueStagingFile is not shared with any other saved record.
	buildQueueStagingFile = "pending-build-queue"
	// buildQueueRetry is how long the runner first waits after a pass met a
	// state that clears without any user action: busy working copies, a
	// stopping or slow start, or a fault reading or starting. Each further
	// such pass doubles the wait up to buildQueueRetryMax, for the server's
	// lifetime.
	buildQueueRetry    = 10 * time.Second
	buildQueueRetryMax = 5 * time.Minute
	// buildQueueCaller names the runner as the caller of the starts it makes
	// for the project owner, who authorized them by confirming each change.
	buildQueueCaller = "build-queue"
)

// SetBuildQueue replaces the queue's order with the user's. Each listed change
// must be the caller's confirmed change; it is pinned to its agreed revision
// and its last_error is cleared so the runner tries it again. A queued change
// left out leaves the queue and stays agreed. It wakes the runner and returns
// the change list.
func (c *ControlPlane) SetBuildQueue(ctx context.Context, p *genhighbay.SetBuildQueuePayload) (*genhighbay.ChangeList, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx) // ownedTeam established the owner.
	entries := make([]queuedBuild, 0, len(p.ChangeIds))
	for _, changeID := range p.ChangeIds {
		if slices.ContainsFunc(entries, func(e queuedBuild) bool { return e.ChangeID == changeID }) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("change_id %q appears more than once", changeID))
		}
		entries = append(entries, queuedBuild{ChangeID: changeID})
	}
	c.mu.Lock()
	err := func() error {
		for i, entry := range entries {
			record, err := c.ownedCard(principal, entry.ChangeID)
			if err != nil {
				return err
			}
			agreed := record.agreedRevision()
			if agreed == "" {
				return genhighbay.MakeConflict(fmt.Errorf("change %s is not agreed yet, so there is nothing to build; agree to it first", entry.ChangeID))
			}
			entries[i].RequestRevision = agreed
		}
		queue, err := c.cards.loadBuildQueue()
		if err != nil {
			return err
		}
		queue.Entries = entries
		return c.cards.saveBuildQueue(queue)
	}()
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c.wakeBuildQueue()
	return c.ListChanges(ctx)
}

// SetBuildPaused holds or resumes automatic starts. Pausing never touches the
// open build or its agents. Resuming wakes the runner, which starts the next
// queued change at once when no open build holds the queue.
func (c *ControlPlane) SetBuildPaused(ctx context.Context, p *genhighbay.SetBuildPausedPayload) (*genhighbay.ChangeList, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	queue, err := c.cards.loadBuildQueue()
	if err == nil {
		queue.Paused = p.Paused
		err = c.cards.saveBuildQueue(queue)
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !p.Paused {
		c.wakeBuildQueue()
	}
	return c.ListChanges(ctx)
}

// enqueueAgreed adds record's agreed revision to the end of the queue, or
// re-pins it in place and clears its last_error when it is already queued, so
// confirming means "build this when its turn comes". A revision the open
// build already built, or is building, is not queued again. Callers hold c.mu
// and wake the runner after releasing it.
func (c *ControlPlane) enqueueAgreed(record storedChangeCard) error {
	agreed := record.agreedRevision()
	if agreed == "" || record.owner != c.team.Owner {
		return nil
	}
	open, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return err
	}
	if found && open.ChangeID == record.card.ChangeID && open.RequestRevision == agreed {
		provenance, hasProvenance, err := c.cards.loadMadeFrom()
		if err != nil {
			return err
		}
		if !hasProvenance || !buildDropped(provenance, open) {
			return nil
		}
	}
	queue, err := c.cards.loadBuildQueue()
	if err != nil {
		return err
	}
	entry := queuedBuild{ChangeID: record.card.ChangeID, RequestRevision: agreed}
	if i := slices.IndexFunc(queue.Entries, func(e queuedBuild) bool { return e.ChangeID == entry.ChangeID }); i >= 0 {
		queue.Entries[i] = entry
	} else {
		queue.Entries = append(queue.Entries, entry)
	}
	return c.cards.saveBuildQueue(queue)
}

// dequeueStarted removes changeID from the queue once its build started.
// Callers hold c.mu.
func (c *ControlPlane) dequeueStarted(changeID string) error {
	queue, err := c.cards.loadBuildQueue()
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(queue.Entries), func(e queuedBuild) bool { return e.ChangeID == changeID })
	if len(kept) == len(queue.Entries) {
		return nil
	}
	queue.Entries = kept
	return c.cards.saveBuildQueue(queue)
}

// wakeBuildQueue asks the runner for one more pass without waiting for it.
func (c *ControlPlane) wakeBuildQueue() {
	select {
	case c.buildQueueWake <- struct{}{}:
	default:
	}
}

// runBuildQueue starts queued changes for the server's lifetime: once when
// the server starts, then whenever a confirm, reorder, resume, merge or drop
// wakes it, and again after buildQueueRetry when a start found the working
// copies busy. A build merged outside Highbay is noticed at the next of these.
func (c *ControlPlane) runBuildQueue() {
	retry := time.NewTimer(0)
	defer retry.Stop()
	delay := buildQueueRetry
	for {
		select {
		case <-c.serverCtx.Done():
			return
		case <-c.buildQueueWake:
		case <-retry.C:
		}
		if !c.startNextQueued(c.serverCtx) {
			delay = buildQueueRetry
			continue
		}
		retry.Reset(delay)
		delay = min(2*delay, buildQueueRetryMax)
	}
}

// startNextQueued makes one pass over the queue and reports whether to try
// again after buildQueueRetry. While the queue is paused, has no entry without
// a last_error, or an open build holds it, nothing starts and the pass records
// nothing. An open build of a queued change holds the queue too: its passed
// result may still be merged, so only the user's merge or drop releases it. Otherwise it starts the first entry without a
// last_error through StartBuild, as the owner, under its own span; a refusal
// the user must resolve becomes that entry's last_error and the pass moves to
// the next entry. Entries the open build already started are removed first,
// so a start whose queue update failed is never repeated.
func (c *ControlPlane) startNextQueued(ctx context.Context) bool {
	queue, holder, err := c.readBuildQueueTurn(ctx)
	if err != nil {
		_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.build_queue")
		span.RecordError(err)
		span.SetStatus(codes.Error, "read the build queue")
		span.End()
		return ctx.Err() == nil
	}
	eligible := slices.DeleteFunc(slices.Clone(queue.Entries), func(e queuedBuild) bool { return e.LastError != "" })
	if queue.Paused || len(eligible) == 0 || holder != nil {
		return false
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.build_queue")
	defer span.End()
	owner := WithPrincipal(ctx, Principal{ID: c.team.Owner, CallerID: buildQueueCaller, Kind: CallerUser})
	for _, entry := range eligible {
		started, err := c.startBuild(owner, &genhighbay.StartBuildPayload{ChangeID: entry.ChangeID, RequestRevision: entry.RequestRevision}, &entry)
		if err == nil {
			span.SetAttributes(attribute.String("highbay.change_id", entry.ChangeID))
			// The saved build holds the queue whatever its team did; the page
			// derives a missing copy, role or worker from get_build and get_team.
			if unavailable, ok := started.Team.AsUnavailable(); ok {
				span.AddEvent("queued_start_team_unavailable", trace.WithAttributes(
					attribute.String("highbay.team.step", string(unavailable.Step)),
				))
			}
			return false
		}
		if errors.Is(err, errQueueTurnChanged) {
			// The user paused, removed or reordered meanwhile: take a fresh turn.
			c.wakeBuildQueue()
			return false
		}
		if errors.Is(err, errQueueHeld) {
			return false
		}
		var open *genhighbay.OpenBuildRefusal
		if errors.As(err, &open) && open.Name == "previous_change_open" {
			// Another change's build opened meanwhile; its merge or drop wakes the runner.
			return false
		}
		var refusal *goa.ServiceError
		isRefusal := errors.As(err, &refusal) && !refusal.Fault
		if !isRefusal && !errors.As(err, &open) || isRefusal && (refusal.Name == "working_copy_busy" || refusal.Name == "unavailable") {
			// Busy copies, a stopping or slow start, or a fault: nothing the
			// user must resolve, so the entry stays as it is and the runner
			// tries again later while the server runs.
			if !isRefusal {
				span.RecordError(err)
				span.SetStatus(codes.Error, "start a queued build")
			}
			return ctx.Err() == nil
		}
		span.AddEvent("queued_start_refused", trace.WithAttributes(attribute.String("highbay.change_id", entry.ChangeID)))
		recorded, err := c.recordQueueRefusal(entry, err)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "record a refused queued start")
			return ctx.Err() == nil
		}
		if !recorded {
			// The user paused, removed or reordered meanwhile: take a fresh turn.
			c.wakeBuildQueue()
			return false
		}
	}
	return false
}

// checkQueueTurn returns errQueueTurnChanged unless the queue is not paused
// and turn is still its first entry without a last_error, at the same pinned
// revision. Callers hold c.mu.
func (c *ControlPlane) checkQueueTurn(turn queuedBuild) error {
	queue, err := c.cards.loadBuildQueue()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(queue.Entries, func(e queuedBuild) bool { return e.LastError == "" })
	if queue.Paused || i < 0 || queue.Entries[i] != turn {
		return errQueueTurnChanged
	}
	return nil
}

// readBuildQueueTurn returns the queue after removing entries the open build
// already started, and the open build when it holds the queue: started and
// neither merged nor dropped.
func (c *ControlPlane) readBuildQueueTurn(ctx context.Context) (buildQueueFile, *buildFile, error) {
	c.mu.Lock()
	queue, err := c.cards.loadBuildQueue()
	var (
		open       buildFile
		found      bool
		record     storedChangeCard
		provenance madeFromRecord
		hasRecord  bool
		hasHistory bool
	)
	if err == nil {
		open, found, err = c.cards.loadOpenBuild()
	}
	if err == nil && found {
		record, hasRecord, err = c.cards.load(open.ChangeID)
	}
	if err == nil && found {
		provenance, hasHistory, err = c.cards.loadMadeFrom()
	}
	dropped := found && hasHistory && buildDropped(provenance, open)
	if err == nil && found && !dropped {
		started := slices.DeleteFunc(slices.Clone(queue.Entries), func(e queuedBuild) bool {
			return e.ChangeID == open.ChangeID && e.RequestRevision == open.RequestRevision
		})
		if len(started) != len(queue.Entries) {
			queue.Entries = started
			err = c.cards.saveBuildQueue(queue)
		}
	}
	c.mu.Unlock()
	waiting := slices.ContainsFunc(queue.Entries, func(e queuedBuild) bool { return e.LastError == "" })
	if err != nil || queue.Paused || !waiting || !found || dropped || !hasRecord || !c.usableBuild(open) {
		return queue, nil, err
	}
	progress, err := c.startedBuild(ctx, record.owner, heldBuild{
		file: open, record: record, inForce: buildInForce(open, record), storedEvaluator: c.storedEvaluator(),
	})
	if err != nil {
		return buildQueueFile{}, nil, err
	}
	if kind := progress.Taking.Kind(); kind == genhighbay.BuildDispositionKindMerged || kind == genhighbay.BuildDispositionKindDropped {
		return queue, nil, nil
	}
	return queue, &open, nil
}

// recordQueueRefusal saves why entry's automatic start was refused, only
// while entry is still the queue's current turn (see checkQueueTurn): a
// refusal of a start the user paused, removed or reordered meanwhile belongs
// to no entry. It reports whether it saved the refusal.
func (c *ControlPlane) recordQueueRefusal(entry queuedBuild, refused error) (bool, error) {
	reason := "Highbay could not start this build. Open Diagnostics for the cause, then reorder the queue to try again."
	var service *goa.ServiceError
	var open *genhighbay.OpenBuildRefusal
	switch {
	case errors.As(refused, &open):
		reason = open.Message
	case errors.As(refused, &service) && !service.Fault:
		reason = service.Message
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.checkQueueTurn(entry); errors.Is(err, errQueueTurnChanged) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	queue, err := c.cards.loadBuildQueue()
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(queue.Entries, func(e queuedBuild) bool { return e == entry })
	queue.Entries[i].LastError = reason
	return true, c.cards.saveBuildQueue(queue)
}

// loadBuildQueue returns an empty, unpaused queue when none is saved;
// malformed or unreadable records fail.
func (s *cardStore) loadBuildQueue() (buildQueueFile, error) {
	if s.lock == nil {
		return buildQueueFile{}, errCardsClosed
	}
	f, err := os.OpenFile(filepath.Join(s.dir, buildQueueRecordFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return buildQueueFile{Entries: []queuedBuild{}}, nil
	}
	if err != nil {
		return buildQueueFile{}, fmt.Errorf("read build queue: %w", err)
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return buildQueueFile{}, errors.Join(errors.New("build queue is not a regular file"), statErr, f.Close())
	}
	data, readErr := io.ReadAll(f)
	if err := errors.Join(readErr, f.Close()); err != nil {
		return buildQueueFile{}, fmt.Errorf("read build queue: %w", err)
	}
	var queue buildQueueFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&queue); err != nil {
		return buildQueueFile{}, fmt.Errorf("decode build queue: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return buildQueueFile{}, errors.New("decode build queue: trailing data")
	}
	if err := validateBuildQueue(queue); err != nil {
		return buildQueueFile{}, err
	}
	return queue, nil
}

// saveBuildQueue atomically replaces the saved queue. Callers hold c.mu;
// errors before rename preserve the previous queue, and a directory-sync
// error reports that the queue was replaced but crash durability is unknown.
func (s *cardStore) saveBuildQueue(queue buildQueueFile) error {
	if s.lock == nil {
		return errCardsClosed
	}
	if err := validateBuildQueue(queue); err != nil {
		return err
	}
	if queue.Entries == nil {
		queue.Entries = []queuedBuild{}
	}
	data, err := json.Marshal(queue)
	if err != nil {
		return fmt.Errorf("encode build queue: %w", err)
	}
	staging := filepath.Join(s.dir, buildQueueStagingFile)
	f, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err == nil {
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		err = os.Rename(staging, filepath.Join(s.dir, buildQueueRecordFile))
	}
	if err != nil {
		return fmt.Errorf("save build queue: %w", err)
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("build queue is saved but may not survive a crash: %w", err)
	}
	return nil
}

// validateBuildQueue requires every entry to name a change and revision once.
func validateBuildQueue(queue buildQueueFile) error {
	for i, entry := range queue.Entries {
		if entry.ChangeID == "" || entry.RequestRevision == "" {
			return errors.New("build queue entry has no change or revision")
		}
		if slices.ContainsFunc(queue.Entries[:i], func(e queuedBuild) bool { return e.ChangeID == entry.ChangeID }) {
			return fmt.Errorf("build queue lists change %s twice", entry.ChangeID)
		}
	}
	return nil
}
