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
func (c *ControlPlane) CheckProject(ctx context.Context) (*genhighbay.CheckProjectResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if err := c.requireCheckConfigured(); err != nil {
		return nil, err
	}
	slot, buildStart, err := c.resolveBuilderCallerSlot(principal)
	if err != nil {
		return nil, err
	}
	if existing, result, err, handled := c.reattachOrConsumeCheck(ctx, slot, principal, buildStart); handled {
		return result, err
	} else if existing != nil {
		return c.waitForActiveCheck(ctx, existing)
	}
	return c.startServerOwnedCheck(ctx, principal, slot, buildStart)
}

// requireCheckConfigured verifies check_project is enabled before looking up or
// starting a server-owned check.
func (c *ControlPlane) requireCheckConfigured() error {
	if c.checker == nil || c.checkWorkDir == "" {
		return genhighbay.MakeNotImplemented(errors.New("check_project is not configured on this server"))
	}
	return nil
}

// reattachOrConsumeCheck inspects any in-flight or detached completed check
// owned by the same Builder slot and build.
func (c *ControlPlane) reattachOrConsumeCheck(
	ctx context.Context, slot int, principal Principal, buildStart time.Time,
) (*activeProjectCheck, *genhighbay.CheckProjectResult, error, bool) {
	c.activeChecksMu.Lock()
	active := c.activeChecks[slot]
	if active == nil {
		c.activeChecksMu.Unlock()
		return nil, nil, nil, false
	}
	if active.owner != principal.ID || active.callerID != principal.CallerID {
		c.activeChecksMu.Unlock()
		return nil, nil, nil, false
	}
	select {
	case <-active.done:
		active.mu.Lock()
		sameBuild := active.buildStart.Equal(buildStart)
		canDeliver := sameBuild && active.detached && !active.consumed
		copyDir, copyDigest := active.copyDir, active.copyDigest
		var res *genhighbay.CheckProjectResult
		var err error
		var summary string
		if canDeliver && (copyDir == "" || fingerprintCheckDir(copyDir) == copyDigest) {
			active.consumed = true
			res, err, summary = active.result, active.err, active.failureSummary
		} else {
			canDeliver = false
		}
		active.mu.Unlock()
		delete(c.activeChecks, slot)
		c.activeChecksMu.Unlock()
		if canDeliver {
			applyCheckRequestSummary(trace.SpanFromContext(ctx), "check_project", summary)
			return nil, res, err, true
		}
		return nil, nil, nil, false
	default:
		active.markDetached()
		c.activeChecksMu.Unlock()
		return active, nil, nil, false
	}
}

// startServerOwnedCheck admits one check operation on the server lifetime and
// waits boundedly for its result.
func (c *ControlPlane) startServerOwnedCheck(
	ctx context.Context, principal Principal, slot int, buildStart time.Time,
) (*genhighbay.CheckProjectResult, error) {
	if err := c.admitCheckOperation(); err != nil {
		return nil, err
	}
	runBase := context.WithoutCancel(ctx)
	runCtx, span := c.tracer("highbay/controlplane").Start(runBase, "highbay.controlplane.check_project")
	runCtx, cancel := c.checkDeadline(runCtx)
	opID := newOperationID()
	active := &activeProjectCheck{
		opID:       opID,
		slot:       slot,
		owner:      principal.ID,
		callerID:   principal.CallerID,
		buildStart: buildStart,
		done:       make(chan struct{}),
	}
	c.activeChecksMu.Lock()
	if c.activeChecks == nil {
		c.activeChecks = make(map[int]*activeProjectCheck)
	}
	if prev := c.activeChecks[slot]; prev != nil {
		select {
		case <-prev.done:
			delete(c.activeChecks, slot)
		default:
			if prev.owner == principal.ID && prev.callerID == principal.CallerID {
				prev.markDetached()
				c.activeChecksMu.Unlock()
				cancel()
				span.End()
				c.checkOps.Done()
				return c.waitForActiveCheck(ctx, prev)
			}
			c.activeChecksMu.Unlock()
			cancel()
			span.End()
			c.checkOps.Done()
			return nil, genhighbay.MakeWorkingCopyBusy(errors.New(
				"The builder's working copy is in use; call check_project again when the current operation finishes.",
			))
		}
	}
	c.activeChecks[slot] = active
	c.activeChecksMu.Unlock()

	go func() {
		defer c.checkOps.Done()
		defer cancel()
		defer close(active.done)
		result, err := c.runCheckHelperWithOpID(runCtx, checkToolProject, opID, active.recordCopyDir)
		var out *genhighbay.CheckProjectResult
		if err == nil && result.Check != nil {
			out = result.Check
			span.SetAttributes(attribute.Bool("highbay.check.passed", out.Passed))
		}
		summary := checkFailureSummary(runCtx, err, c.checkTimeout)
		if summary != "" {
			span.SetAttributes(attribute.String(traceview.SummaryAttribute, summary))
		}
		endCheckRequestSpan(span, err)
		active.finish(out, err, summary)
	}()

	return c.waitForActiveCheck(ctx, active)
}

// waitForActiveCheck waits up to checkWait for active to complete. If the check
// is still running at checkWait it returns state="running" without canceling
// the server-owned check. If the caller disconnects, active remains detached
// and finishes in the background.
func (c *ControlPlane) waitForActiveCheck(
	ctx context.Context, active *activeProjectCheck,
) (*genhighbay.CheckProjectResult, error) {
	wait := cmp.Or(c.checkWait, defaultCheckWait)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-active.done:
		return c.consumeFinishedCheck(ctx, active)
	case <-timer.C:
		active.markDetached()
		select {
		case <-active.done:
			return c.consumeFinishedCheck(ctx, active)
		default:
		}
		return &genhighbay.CheckProjectResult{
			OpID:  active.opID,
			State: "running",
			Message: fmt.Sprintf(
				"check_project is still running on the server (op_id: %s). Highbay will finish it and record its verdict even while you wait. Call check_project again to wait for its result.",
				active.opID,
			),
		}, nil
	case <-ctx.Done():
		active.markDetached()
		return nil, ctx.Err()
	}
}

// consumeFinishedCheck marks a completed check delivered and clears its slot entry.
func (c *ControlPlane) consumeFinishedCheck(
	ctx context.Context, active *activeProjectCheck,
) (*genhighbay.CheckProjectResult, error) {
	active.mu.Lock()
	active.consumed = true
	res, err, summary := active.result, active.err, active.failureSummary
	active.mu.Unlock()
	c.activeChecksMu.Lock()
	if c.activeChecks[active.slot] == active {
		delete(c.activeChecks, active.slot)
	}
	c.activeChecksMu.Unlock()
	applyCheckRequestSummary(trace.SpanFromContext(ctx), "check_project", summary)
	return res, err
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

// fingerprintCheckDir computes a fast metadata digest of dir (excluding .git)
// so a detached completed check is never re-delivered after the Builder edited
// files in its working copy.
func fingerprintCheckDir(dir string) string {
	var buf []byte
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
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

// recordCopyDir snapshots the builder folder metadata before running the check.
func (a *activeProjectCheck) recordCopyDir(dir string) {
	digest := fingerprintCheckDir(dir)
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

// finish stores the completed outcome before closing done.
func (a *activeProjectCheck) finish(result *genhighbay.CheckProjectResult, err error, failureSummary string) {
	a.mu.Lock()
	a.result = result
	a.err = err
	a.failureSummary = failureSummary
	a.mu.Unlock()
}
