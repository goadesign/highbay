// This file owns server-lifetime check_project execution so MCP client timeouts
// never kill an in-flight container check. Callers wait boundedly, receive
// state="running" when a check outlasts the wait, and reattach on retry.
package controlplane

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/traceview"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type (
	// activeProjectCheck tracks one server-owned check_project run for a single
	// Builder slot so slow checks survive MCP client disconnects and retries
	// reattach to the exact in-flight or unconsumed result.
	activeProjectCheck struct {
		opID       string
		slot       int
		owner      string
		callerID   string
		buildStart time.Time
		baseGen    int
		serviceKey string
		done       chan struct{}

		mu             sync.Mutex
		copyDir        string
		copyDigest     string
		result         *genhighbay.CheckProjectResult
		err            error
		failureSummary string
		detached       bool
		consumed       bool
	}
)

// defaultCheckWait bounds one check_project call below standard 60-second MCP
// client tool timeouts while keeping the check helper running on the server.
const defaultCheckWait = 40 * time.Second

// CheckProject copies the open build's builder working files into a protected
// per-operation copy and runs go test ./... for every Go module in it in
// Linux containers (except the starter test module eval when the project has no
// stored verification settings, because those tests belong to the test writer),
// never changing the workspace. The work runs in a server-owned check helper
// process that finishes and records its verdict even if the caller disconnects
// or exceeds the bounded wait, in which case state="running" is returned and a
// follow-up check_project call waits on the same operation.
func (c *ControlPlane) CheckProject(ctx context.Context) (res *genhighbay.CheckProjectResult, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := c.admitCheckOperation(); err != nil {
		return nil, err
	}
	defer c.work.finish(checkWork)
	id, err := c.resolveBuilderCallerSlot(principal)
	if err != nil {
		return nil, err
	}
	callCtx, callSpan := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_project")
	defer func() {
		if retErr == nil && res != nil {
			if completed, ok := res.Outcome.AsCompleted(); ok {
				callSpan.SetAttributes(attribute.Bool("highbay.check.passed", completed.Passed))
			}
		}
		endCheckRequestSpan(callSpan, retErr)
	}()
	deadline := time.Now().Add(cmp.Or(c.checkWait, defaultCheckWait))
	if existing, result, err, handled := c.reattachOrConsumeCheck(ctx, callSpan, id, principal); handled {
		return result, err
	} else if existing != nil {
		res, err, stale := c.waitForActiveCheck(ctx, callSpan, existing, id, true, deadline)
		if !stale {
			return res, err
		}
		id, err = c.resolveBuilderCallerSlot(principal)
		if err != nil {
			return nil, err
		}
	}
	return c.startServerOwnedCheck(ctx, callCtx, callSpan, principal, id, deadline)
}

// reattachOrConsumeCheck inspects any in-flight or detached completed check
// owned by the same Builder slot, build generation, and slice. Working-copy
// fingerprinting runs outside activeChecksMu and active.mu so one Builder's
// retry never stalls sibling slots.
func (c *ControlPlane) reattachOrConsumeCheck(
	ctx context.Context, callSpan trace.Span, id builderCheckIdentity, principal Principal,
) (*activeProjectCheck, *genhighbay.CheckProjectResult, error, bool) {
	c.activeChecksMu.Lock()
	active := c.activeChecks[id.slot]
	if active == nil || active.owner != principal.ID || active.callerID != principal.CallerID {
		c.activeChecksMu.Unlock()
		return nil, nil, nil, false
	}
	select {
	case <-active.done:
		active.mu.Lock()
		eligible := active.detached && !active.consumed && active.matchesIdentityLocked(id)
		copyDir := active.copyDir
		copyDigest := active.copyDigest
		active.mu.Unlock()
		if !eligible || copyDir == "" || copyDigest == "" {
			delete(c.activeChecks, id.slot)
			c.activeChecksMu.Unlock()
			return nil, nil, nil, false
		}
		// Release both locks before running git/filesystem fingerprinting.
		c.activeChecksMu.Unlock()
		currentDigest := fingerprintCheckCopy(ctx, copyDir)

		c.activeChecksMu.Lock()
		active.mu.Lock()
		canDeliver := c.activeChecks[id.slot] == active &&
			active.detached && !active.consumed &&
			active.matchesIdentityAndDigestLocked(id, currentDigest)
		var res *genhighbay.CheckProjectResult
		var err error
		var summary string
		if canDeliver {
			active.consumed = true
			res, err, summary = active.result, active.err, active.failureSummary
		}
		active.mu.Unlock()
		if c.activeChecks[id.slot] == active {
			delete(c.activeChecks, id.slot)
		}
		c.activeChecksMu.Unlock()
		if canDeliver {
			recordCheckCallSummary(ctx, callSpan, summary)
			return nil, res, err, true
		}
		return nil, nil, nil, false
	default:
		active.markDetached()
		c.activeChecksMu.Unlock()
		return active, nil, nil, false
	}
}

// startServerOwnedCheck starts one check operation on the server lifetime
// (under the caller's already-admitted checkWork lease) and waits until deadline
// for its result.
func (c *ControlPlane) startServerOwnedCheck(
	ctx, callCtx context.Context, callSpan trace.Span, principal Principal,
	id builderCheckIdentity, deadline time.Time,
) (*genhighbay.CheckProjectResult, error) {
	for {
		opID := newOperationID()
		active := &activeProjectCheck{
			opID:       opID,
			slot:       id.slot,
			owner:      principal.ID,
			callerID:   principal.CallerID,
			buildStart: id.buildStart,
			baseGen:    id.baseGen,
			serviceKey: id.serviceKey,
			done:       make(chan struct{}),
		}
		c.activeChecksMu.Lock()
		if c.activeChecks == nil {
			c.activeChecks = make(map[int]*activeProjectCheck)
		}
		if prev := c.activeChecks[id.slot]; prev != nil {
			select {
			case <-prev.done:
				delete(c.activeChecks, id.slot)
			default:
				if prev.owner == principal.ID && prev.callerID == principal.CallerID {
					prev.markDetached()
					c.activeChecksMu.Unlock()
					res, err, stale := c.waitForActiveCheck(ctx, callSpan, prev, id, true, deadline)
					if !stale {
						return res, err
					}
					id, err = c.resolveBuilderCallerSlot(principal)
					if err != nil {
						return nil, err
					}
					continue
				}
				c.activeChecksMu.Unlock()
				busyErr := genhighbay.MakeWorkingCopyBusy(errors.New(
					"The builder's working copy is in use; call check_project again when the current operation finishes.",
				))
				recordCheckCallSummary(ctx, callSpan, checkFailureSummary(ctx, busyErr, c.checkTimeout))
				return nil, busyErr
			}
		}
		c.activeChecks[id.slot] = active
		c.activeChecksMu.Unlock()

		runCtx, cancel := c.checkDeadline(context.WithoutCancel(callCtx))
		// Caller holds checkWork >= 1 throughout startServerOwnedCheck, so admitting
		// the background helper via work.start cannot race Close or StopWhileIdle.
		c.work.start(checkWork, func() {
			defer cancel()
			defer close(active.done)
			result, err := c.runCheckHelperWithOpID(runCtx, checkToolProject, opID, func(dir string) {
				active.recordCopyDir(runCtx, dir)
			})
			var out *genhighbay.CheckProjectResult
			if err == nil && result.Check != nil {
				out = &genhighbay.CheckProjectResult{
					OpID:    opID,
					Outcome: genhighbay.NewProjectCheckOutcomeCompleted(result.Check),
				}
			}
			summary := checkFailureSummary(runCtx, err, c.checkTimeout)
			active.finish(out, err, summary)
		})

		res, err, _ := c.waitForActiveCheck(ctx, callSpan, active, id, false, deadline)
		return res, err
	}
}

// waitForActiveCheck waits until deadline for active to complete. If the check
// is still running at deadline it returns state="running" without canceling
// the server-owned check. If the caller disconnects, active remains detached
// and finishes in the background while both caller spans record why the caller
// wait ended. When reattached is true, a completion whose build or working copy
// no longer matches the caller returns stale=true so the caller runs fresh.
func (c *ControlPlane) waitForActiveCheck(
	ctx context.Context, callSpan trace.Span, active *activeProjectCheck,
	id builderCheckIdentity, reattached bool, deadline time.Time,
) (*genhighbay.CheckProjectResult, error, bool) {
	wait := max(time.Until(deadline), 0)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-active.done:
		return c.consumeFinishedCheck(ctx, callSpan, active, id, reattached)
	case <-timer.C:
		active.markDetached()
		select {
		case <-active.done:
			return c.consumeFinishedCheck(ctx, callSpan, active, id, reattached)
		default:
		}
		callSpan.SetAttributes(attribute.String("highbay.check.state", "running"))
		return &genhighbay.CheckProjectResult{
			OpID: active.opID,
			Outcome: genhighbay.NewProjectCheckOutcomeRunning(&genhighbay.ProjectCheckRunning{
				NextActions: []genhighbay.BuilderNextAction{"check_project"},
				Message: fmt.Sprintf(
					"check_project is still running on the server (op_id: %s). Highbay will finish it and record its verdict even while you wait. Call check_project again to wait for its result.",
					active.opID,
				),
			}),
		}, nil, false
	case <-ctx.Done():
		active.markDetached()
		err := ctx.Err()
		recordCheckCallSummary(ctx, callSpan, checkFailureSummary(ctx, err, c.checkTimeout))
		return nil, err, false
	}
}

// consumeFinishedCheck validates that a completed check still matches the
// caller's build and working copy on reattached calls (fingerprinting outside
// all locks), clears its slot entry, and delivers the result to every active
// waiter on the matching run while preventing later post-completion reattaches.
func (c *ControlPlane) consumeFinishedCheck(
	ctx context.Context, callSpan trace.Span, active *activeProjectCheck,
	id builderCheckIdentity, reattached bool,
) (*genhighbay.CheckProjectResult, error, bool) {
	var currentDigest string
	if reattached {
		active.mu.Lock()
		eligible := active.matchesIdentityLocked(id)
		copyDir := active.copyDir
		copyDigest := active.copyDigest
		active.mu.Unlock()
		if eligible && copyDir != "" && copyDigest != "" {
			currentDigest = fingerprintCheckCopy(ctx, copyDir)
		}
	}
	active.mu.Lock()
	deliverable := !reattached || active.matchesIdentityAndDigestLocked(id, currentDigest)
	var res *genhighbay.CheckProjectResult
	var err error
	var summary string
	if deliverable {
		active.consumed = true
		res, err, summary = active.result, active.err, active.failureSummary
	}
	active.mu.Unlock()
	c.activeChecksMu.Lock()
	if c.activeChecks[active.slot] == active {
		delete(c.activeChecks, active.slot)
	}
	c.activeChecksMu.Unlock()
	if !deliverable {
		return nil, nil, true
	}
	recordCheckCallSummary(ctx, callSpan, summary)
	return res, err, false
}

// clearUnconsumedCheck drops any completed detached check for slot before a
// slot-mutating operation (such as generate_code or update_dependencies) runs.
func (c *ControlPlane) clearUnconsumedCheck(slot int) {
	c.activeChecksMu.Lock()
	defer c.activeChecksMu.Unlock()
	active := c.activeChecks[slot]
	if active == nil {
		return
	}
	select {
	case <-active.done:
		delete(c.activeChecks, slot)
	default:
	}
}

// clearAllUnconsumedChecks drops every completed detached check when a build
// target or base generation advances.
func (c *ControlPlane) clearAllUnconsumedChecks() {
	c.activeChecksMu.Lock()
	defer c.activeChecksMu.Unlock()
	for slot, active := range c.activeChecks {
		if active == nil {
			continue
		}
		select {
		case <-active.done:
			delete(c.activeChecks, slot)
		default:
		}
	}
}

// recordCheckCallSummary attaches a code-authored check summary to both the
// controlplane call span and its enclosing request span on the caller goroutine.
func recordCheckCallSummary(ctx context.Context, callSpan trace.Span, summary string) {
	if summary == "" {
		return
	}
	callSpan.SetAttributes(attribute.String(traceview.SummaryAttribute, summary))
	applyCheckRequestSummary(trace.SpanFromContext(ctx), "check_project", summary)
}

// applyCheckRequestSummary attaches a code-authored check failure sentence to
// the caller's request span when still active on the caller's goroutine.
func applyCheckRequestSummary(request trace.Span, name, summary string) {
	if summary == "" {
		return
	}
	if named, ok := request.(interface{ Name() string }); ok && named.Name() == "highbay.request."+name {
		request.SetAttributes(attribute.String(traceview.SummaryAttribute, summary))
	}
}

// fingerprintCheckCopy computes a fail-closed digest of dir combining Git worktree
// state (HEAD, branch, index/status) and non-.git file metadata so commits,
// branch switches, and working-tree edits all invalidate a detached verdict.
func fingerprintCheckCopy(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	probe, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	var buf []byte
	head, err := runGitRead(probe, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ""
	}
	buf = append(buf, head...)
	buf = append(buf, 0)
	if branch, branchErr := runGitRead(probe, dir, "symbolic-ref", "--short", "-q", "HEAD"); branchErr == nil {
		buf = append(buf, branch...)
	}
	buf = append(buf, 0)
	status, err := runGitRead(probe, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return ""
	}
	buf = append(buf, status...)
	buf = append(buf, 0)
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		buf = append(buf, filepath.ToSlash(rel)...)
		buf = append(buf, 0)
		buf = strconv.AppendInt(buf, info.Size(), 10)
		buf = append(buf, 0)
		buf = strconv.AppendInt(buf, info.ModTime().UnixNano(), 10)
		buf = append(buf, 0)
		return nil
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

// recordCopyDir snapshots the builder folder Git and working-tree digest before
// running the check.
func (a *activeProjectCheck) recordCopyDir(ctx context.Context, dir string) {
	digest := fingerprintCheckCopy(ctx, dir)
	a.mu.Lock()
	a.copyDir = dir
	a.copyDigest = digest
	a.mu.Unlock()
}

// markDetached records that a caller stopped waiting before completion so the
// completed outcome stays deliverable once on the caller's follow-up call.
func (a *activeProjectCheck) markDetached() {
	a.mu.Lock()
	a.detached = true
	a.mu.Unlock()
}

// matchesIdentityLocked reports whether this check still belongs to id's
// build, base generation, and service slice. Callers must hold a.mu.
func (a *activeProjectCheck) matchesIdentityLocked(id builderCheckIdentity) bool {
	return a.buildStart.Equal(id.buildStart) && a.baseGen == id.baseGen && a.serviceKey == id.serviceKey
}

// matchesIdentityAndDigestLocked reports whether this completed check still
// belongs to id's build, generation, slice, and working-copy digest computed
// outside activeChecksMu and a.mu. Callers must hold a.mu.
func (a *activeProjectCheck) matchesIdentityAndDigestLocked(id builderCheckIdentity, currentDigest string) bool {
	if !a.matchesIdentityLocked(id) {
		return false
	}
	if a.copyDir == "" || a.copyDigest == "" || currentDigest == "" {
		return false
	}
	return currentDigest == a.copyDigest
}

// finish stores the completed outcome before closing done.
func (a *activeProjectCheck) finish(result *genhighbay.CheckProjectResult, err error, failureSummary string) {
	a.mu.Lock()
	a.result = result
	a.err = err
	a.failureSummary = failureSummary
	a.mu.Unlock()
}
