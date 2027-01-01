// This file lists the saved verification runs under a root: the
// enumeration readers, beside the damaged records they report.
package verifyrun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type (
	// DamagedRun is one saved run a listing reader could not decode or
	// whose state could not be read, reported beside the readable runs
	// instead of failing the whole read. RunID is the run's directory name
	// and is always known. Owner, ChangeID, AcceptedAt, TargetID, and the
	// build identity come from the lenient identity read of the damaged
	// record (see runIdentity): a record that is still JSON names its
	// owner, change, target, and build even when its shape no longer
	// decodes strictly. All are empty/zero only when the file is not valid
	// JSON at all; such a record is unattributable and holds nothing.
	// Err is the read failure.
	DamagedRun struct {
		RunID          string
		Owner          string
		ChangeID       string
		AcceptedAt     time.Time
		TargetID       string
		BuildNumber    int
		BuildStartedAt time.Time
		Err            error
	}
)

// ErrTargetLatestDamaged reports that a target has a damaged verification run
// newer than its newest readable run (or no readable run remains), so
// LatestTargetRequest cannot determine whether the target's latest check
// passed. Callers test for it with errors.Is to distinguish per-target run
// damage from failures reading the runs directory itself.
var ErrTargetLatestDamaged = errors.New("target latest verification run is damaged")

// List returns the saved verification runs under root whose request.json names
// owner and changeID, ordered by AcceptedAt descending and tie-broken by RunID
// ascending. A missing root directory returns no runs because Start creates
// root on the first accepted run. A run directory without request.json has no
// published request in this enumeration snapshot and is skipped. A damaged
// published record never fails the listing: it is returned in damaged beside
// the readable runs, so callers contain it per change instead of refusing
// every change. Only matching (owner, changeID) runs have their lock,
// result.json, or report inspected. Damaged records are attributed by the
// identity fields above: a record naming another owner or another change is
// left out, while one naming this owner and change — or naming nothing
// because it is not valid JSON — is reported here.
func List(root, owner, changeID string) ([]Run, []DamagedRun, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, nil, errors.New("run owner is required")
	}
	if strings.TrimSpace(changeID) == "" {
		return nil, nil, errors.New("change_id is required")
	}
	runs, damaged, err := matchingRuns(root, func(req Request) bool {
		return req.Owner == owner && req.ChangeID == changeID
	})
	if err != nil {
		return nil, nil, err
	}
	return runs, damagedForChange(damaged, owner, changeID), nil
}

// ListBuild returns the saved runs for one exact numbered build across all its
// targets, beside the owner's damaged records naming that exact build.
// Only matching requests have their output inspected.
func ListBuild(root, owner string, number int, startedAt time.Time) ([]Run, []DamagedRun, error) {
	if owner == "" || number < 1 || startedAt.IsZero() {
		return nil, nil, errors.New("a build owner, number and start time are required")
	}
	runs, damaged, err := matchingRuns(root, func(req Request) bool {
		return req.Owner == owner && req.StoryContext.BuildNumber == number &&
			req.StoryContext.BuildStartedAt.Equal(startedAt) && !req.AcceptedAt.Before(startedAt)
	})
	if err != nil {
		return nil, nil, err
	}
	return runs, damagedForBuild(damaged, owner, number, startedAt), nil
}

// LatestTargetRequest returns the newest readable run's request for this owner
// and target. It returns an error matching ErrTargetLatestDamaged when a
// damaged request or result could be newer than that run, leaving runs
// directory read failures distinct. Only the newest readable request needs its
// result inspected.
func LatestTargetRequest(root, owner, targetID string) (Request, bool, error) {
	requests, damaged, err := publishedRequests(root, func(req Request) bool {
		return req.Owner == owner && req.StoryContext.TargetID == targetID
	})
	if err != nil {
		return Request{}, false, err
	}
	damaged = slices.DeleteFunc(damaged, func(run DamagedRun) bool { return run.Owner != owner })
	var runs []Run
	if len(requests) > 0 {
		req := slices.MinFunc(requests, newestFirst)
		state, err := readState(filepath.Join(root, req.RunID), req)
		if err != nil {
			damaged = append(damaged, damagedRunOf(req, err))
		} else {
			runs = []Run{{Request: req, State: state}}
		}
	}
	if damage := targetLatestDamage(runs, damaged, targetID); damage != nil {
		return Request{}, false, fmt.Errorf("%w: %w", ErrTargetLatestDamaged, damage.Err)
	}
	if len(runs) == 0 {
		return Request{}, false, nil
	}
	return runs[0].Request, true, nil
}

// HoldsOver reports whether this damaged run is newer than a readable run
// accepted at newestAccepted with run ID newestRunID (ties break by run ID
// the same way listings order: the smaller run ID is newer). It is the one
// hold predicate LatestByChange, LatestTargetRequest, and build-history
// reads apply. Running verification again clears a hold because the new
// readable run becomes the newest.
func (d DamagedRun) HoldsOver(newestAccepted time.Time, newestRunID string) bool {
	if d.AcceptedAt.After(newestAccepted) {
		return true
	}
	return d.AcceptedAt.Equal(newestAccepted) && strings.Compare(d.RunID, newestRunID) < 0
}

// TargetLatestUnknown reports whether the target's latest result is
// unknown: a damaged run naming this target is newer than the target's
// newest readable run (or no readable run of the target remains). It is
// the same hold LatestTargetRequest applies, derived from one build
// listing's runs and damaged records instead of a second scan. Damage
// naming another target, or no target, never makes this target unknown.
func TargetLatestUnknown(runs []Run, damaged []DamagedRun, targetID string) bool {
	return targetLatestDamage(runs, damaged, targetID) != nil
}

// targetLatestDamage returns the damaging record when the target's latest result
// is unknown. Approval and build projections use this same decision.
func targetLatestDamage(runs []Run, damaged []DamagedRun, targetID string) *DamagedRun {
	var newest *Run
	for i := range runs {
		if runs[i].Request.StoryContext.TargetID != targetID {
			continue
		}
		if newest == nil || newestFirst(runs[i].Request, newest.Request) < 0 {
			newest = &runs[i]
		}
	}
	for i := range damaged {
		d := &damaged[i]
		if d.TargetID != targetID {
			continue
		}
		if newest == nil || d.HoldsOver(newest.Request.AcceptedAt, newest.Request.RunID) {
			return d
		}
	}
	return nil
}

// LatestByChange returns, keyed by change ID, the newest saved run of each of
// owner's changes under root: the run List would return first for that
// change. It reads root once, however many changes owner has, so a caller
// listing every change does not scan root per change. Missing root and runs
// without request.json behave as in List. A change is left out of the map and
// reported in damaged only while a damaged run holds it: the damage names
// the change and is newer than the change's newest readable run (see
// the hold predicate), so which run is newest cannot be trusted. Running
// verification again clears the hold. The returned damaged slice holds
// exactly those holding records (plus newest runs whose state cannot be
// read); older or unattributable damage is not reported here. Only the
// returned runs have their lock, result.json, or report inspected.
func LatestByChange(root, owner string) (map[string]Run, []DamagedRun, error) {
	latest, _, damaged, err := LatestByChangeWithRequests(root, owner, nil)
	return latest, damaged, err
}

// LatestByChangeWithRequests also retains the validated requests for the
// owner's named run IDs from the same directory read. It does not inspect
// those requests' results beyond what LatestByChange already reads.
func LatestByChangeWithRequests(
	root, owner string, runIDs map[string]struct{},
) (map[string]Run, map[string]Request, []DamagedRun, error) {
	return latestByChange(root, owner, runIDs, func(string) bool { return true })
}

// LatestForChange applies the list's ordering and unreadable-run rule to one
// change without opening any other change's state, lock, or report.
func LatestForChange(root, owner, changeID string) (Run, bool, error) {
	if strings.TrimSpace(changeID) == "" {
		return Run{}, false, errors.New("change_id is required")
	}
	latest, _, damaged, err := latestByChange(root, owner, nil, func(id string) bool {
		return id == changeID
	})
	if err != nil {
		return Run{}, false, err
	}
	if len(damaged) != 0 {
		return Run{}, false, damaged[0].Err
	}
	run, found := latest[changeID]
	return run, found, nil
}

// latestByChange selects the newest trustworthy request for each included
// change before reading any result. Damage outside the selection stays local.
func latestByChange(
	root, owner string, runIDs map[string]struct{}, include func(string) bool,
) (map[string]Run, map[string]Request, []DamagedRun, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, nil, nil, errors.New("run owner is required")
	}
	reqs, damaged, err := publishedRequests(root, func(req Request) bool {
		return req.Owner == owner && include(req.ChangeID)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	newest := make(map[string]Request)
	requests := make(map[string]Request, len(runIDs))
	for _, req := range reqs {
		if _, wanted := runIDs[req.RunID]; wanted {
			requests[req.RunID] = req
		}
		if current, ok := newest[req.ChangeID]; !ok || newestFirst(req, current) < 0 {
			newest[req.ChangeID] = req
		}
	}
	held := make(map[string]bool)
	holding := make([]DamagedRun, 0, len(damaged))
	for _, d := range damaged {
		if d.Owner != owner || d.ChangeID == "" || !include(d.ChangeID) {
			continue
		}
		current, ok := newest[d.ChangeID]
		if !ok || d.HoldsOver(current.AcceptedAt, current.RunID) {
			held[d.ChangeID] = true
			holding = append(holding, d)
		}
	}
	latest := make(map[string]Run, len(newest))
	for changeID, req := range newest {
		if held[changeID] {
			continue
		}
		state, err := readState(filepath.Join(root, req.RunID), req)
		if err != nil {
			holding = append(holding, damagedRunOf(req, err))
			continue
		}
		latest[changeID] = Run{Request: req, State: state}
	}
	return latest, requests, holding, nil
}

// matchingRuns reads state only for the requests admitted by match. A
// matching run whose state cannot be read joins the damaged records instead
// of failing the listing.
func matchingRuns(root string, match func(Request) bool) ([]Run, []DamagedRun, error) {
	reqs, damaged, err := publishedRequests(root, match)
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(reqs, newestFirst)
	runs := make([]Run, 0, len(reqs))
	for _, req := range reqs {
		state, err := readState(filepath.Join(root, req.RunID), req)
		if err != nil {
			damaged = append(damaged, damagedRunOf(req, err))
			continue
		}
		runs = append(runs, Run{Request: req, State: state})
	}
	return runs, damaged, nil
}

// damagedRunOf attributes a damaged record from the request identity the
// read carried (strict when decoding succeeded, lenient when it did not).
func damagedRunOf(req Request, err error) DamagedRun {
	return DamagedRun{
		RunID: req.RunID, Owner: req.Owner, ChangeID: req.ChangeID,
		AcceptedAt: req.AcceptedAt, TargetID: req.StoryContext.TargetID,
		BuildNumber: req.StoryContext.BuildNumber, BuildStartedAt: req.StoryContext.BuildStartedAt,
		Err: err,
	}
}

// damagedForOwner keeps damage that may belong to owner: a record whose
// identity names another owner is foreign, while an unattributable record
// (not valid JSON, so no owner) stays.
func damagedForOwner(damaged []DamagedRun, owner string) []DamagedRun {
	return slices.DeleteFunc(slices.Clone(damaged), func(d DamagedRun) bool {
		return d.Owner != "" && d.Owner != owner
	})
}

// damagedForChange narrows one owner's damage to one change the same way: a
// record naming another change is left out; one naming this change or
// naming nothing stays.
func damagedForChange(damaged []DamagedRun, owner, changeID string) []DamagedRun {
	return slices.DeleteFunc(damagedForOwner(damaged, owner), func(d DamagedRun) bool {
		return d.ChangeID != "" && d.ChangeID != changeID
	})
}

// damagedForBuild keeps only damage whose identity names this exact build
// and owner. A record naming no build (a standalone run, or not valid JSON)
// is not reported on every build's history; unattributable records are
// still reported once by the owner's per-change lists.
func damagedForBuild(damaged []DamagedRun, owner string, number int, startedAt time.Time) []DamagedRun {
	return slices.DeleteFunc(slices.Clone(damaged), func(d DamagedRun) bool {
		return d.Owner != owner || d.BuildNumber != number || !d.BuildStartedAt.Equal(startedAt)
	})
}

// publishedRequests reads published build and standalone runs under root in one
// pass and returns those keep accepts. Replays are read by exact ID. A missing
// root returns nothing; a run directory without request.json is skipped as
// not yet published; any other unreadable or invalid request.json is
// returned as a DamagedRun (attributed from the partially decoded request
// when possible) instead of failing the enumeration.
func publishedRequests(root string, keep func(Request) bool) ([]Request, []DamagedRun, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read runs directory: %w", err)
	}
	var reqs []Request
	var damaged []DamagedRun
	for _, entry := range entries {
		if !entry.IsDir() || !runIDPattern.MatchString(entry.Name()) {
			continue
		}
		req, err := readRequest(filepath.Join(root, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			// A damaged replay is skipped like a readable one: replays
			// are never primary runs, so they hold nothing.
			if req.ReplaysRunID != "" {
				continue
			}
			// The directory name is the run's identity for listing even
			// when the record's own run_id disagrees with it.
			d := damagedRunOf(req, err)
			d.RunID = entry.Name()
			damaged = append(damaged, d)
			continue
		}
		if req.ReplaysRunID == "" && keep(req) {
			reqs = append(reqs, req)
		}
	}
	return reqs, damaged, nil
}

// newestFirst orders requests by AcceptedAt descending, tie-broken by RunID
// ascending.
func newestFirst(a, b Request) int {
	if byTime := b.AcceptedAt.Compare(a.AcceptedAt); byTime != 0 {
		return byTime
	}
	return strings.Compare(a.RunID, b.RunID)
}
