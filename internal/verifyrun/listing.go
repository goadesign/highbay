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
	// and is always known. Owner and ChangeID come from the partially
	// decoded request when the damage allows and are empty when the
	// record tore before those fields; Err is the read failure.
	DamagedRun struct {
		RunID    string
		Owner    string
		ChangeID string
		Err      error
	}
)

// List returns the saved verification runs under root whose request.json names
// owner and changeID, ordered by AcceptedAt descending and tie-broken by RunID
// ascending. A missing root directory returns no runs because Start creates
// root on the first accepted run. A run directory without request.json has no
// published request in this enumeration snapshot and is skipped. A damaged
// published record never fails the listing: it is returned in damaged beside
// the readable runs, so callers contain it per change instead of refusing
// every change. Only matching (owner, changeID) runs have their lock,
// result.json, or report inspected; damaged records are attributed to this
// change when their partially decoded request names this owner and change,
// or names neither.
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
// targets, beside the owner's damaged records (build attribution of a torn
// record is unreliable, so damage is reported by owner). Only matching
// requests have their output inspected.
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
	return runs, damagedForOwner(damaged, owner), nil
}

// LatestTargetRequest returns the newest accepted request for the owner's
// exact target without opening any report or worker result. A damaged
// record that may belong to this target (its partially decoded request
// names this owner and target, or tears before naming either) fails the
// read: approval must not treat an older readable run as latest while a
// possibly newer one is unreadable.
func LatestTargetRequest(root, owner, targetID string) (Request, bool, error) {
	requests, damaged, err := publishedRequests(root, func(req Request) bool {
		return req.Owner == owner && req.StoryContext.TargetID == targetID
	})
	if err != nil {
		return Request{}, false, err
	}
	for _, d := range damaged {
		// A damaged record carries no recoverable target ID, so damage
		// that may be this owner's fails the read; foreign damage does not.
		if d.Owner == "" || d.Owner == owner {
			return Request{}, false, d.Err
		}
	}
	if len(requests) == 0 {
		return Request{}, false, nil
	}
	return slices.MinFunc(requests, newestFirst), true, nil
}

// LatestByChange returns, keyed by change ID, the newest saved run of each of
// owner's changes under root: the run List would return first for that
// change. It reads root once, however many changes owner has, so a caller
// listing every change does not scan root per change. Missing root and runs
// without request.json behave as in List. A change with an attributable
// damaged run is left out of the map and reported in damaged instead:
// which of its runs is newest cannot be trusted while one is unreadable.
// Only the returned runs have their lock, result.json, or report inspected.
func LatestByChange(root, owner string) (map[string]Run, []DamagedRun, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, nil, errors.New("run owner is required")
	}
	reqs, damaged, err := publishedRequests(root, func(req Request) bool { return req.Owner == owner })
	if err != nil {
		return nil, nil, err
	}
	damaged = damagedForOwner(damaged, owner)
	damagedChanges := make(map[string]bool)
	for _, d := range damaged {
		if d.ChangeID != "" {
			damagedChanges[d.ChangeID] = true
		}
	}
	newest := make(map[string]Request)
	for _, req := range reqs {
		if damagedChanges[req.ChangeID] {
			continue
		}
		if current, ok := newest[req.ChangeID]; !ok || newestFirst(req, current) < 0 {
			newest[req.ChangeID] = req
		}
	}
	latest := make(map[string]Run, len(newest))
	for changeID, req := range newest {
		state, err := readState(filepath.Join(root, req.RunID), req)
		if err != nil {
			damaged = append(damaged, DamagedRun{
				RunID: req.RunID, Owner: req.Owner, ChangeID: req.ChangeID, Err: err,
			})
			continue
		}
		latest[changeID] = Run{Request: req, State: state}
	}
	return latest, damaged, nil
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
			damaged = append(damaged, DamagedRun{
				RunID: req.RunID, Owner: req.Owner, ChangeID: req.ChangeID, Err: err,
			})
			continue
		}
		runs = append(runs, Run{Request: req, State: state})
	}
	return runs, damaged, nil
}

// damagedForOwner keeps damage that may belong to owner: a record decoded
// far enough to name another owner is foreign, while an unknown owner stays
// because the torn record may be the owner's.
func damagedForOwner(damaged []DamagedRun, owner string) []DamagedRun {
	return slices.DeleteFunc(slices.Clone(damaged), func(d DamagedRun) bool {
		return d.Owner != "" && d.Owner != owner
	})
}

// damagedForChange narrows one owner's damage to one change the same way.
func damagedForChange(damaged []DamagedRun, owner, changeID string) []DamagedRun {
	return slices.DeleteFunc(damagedForOwner(damaged, owner), func(d DamagedRun) bool {
		return d.ChangeID != "" && d.ChangeID != changeID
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
			damaged = append(damaged, DamagedRun{
				RunID: entry.Name(), Owner: req.Owner, ChangeID: req.ChangeID, Err: err,
			})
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
