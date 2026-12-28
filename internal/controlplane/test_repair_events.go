// This file classifies structured Go test output before the raw log is clipped.
package controlplane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// goTestEvent contains the fields needed to distinguish package and test failures.
	goTestEvent struct {
		Action      string
		Package     string
		Test        string
		FailedBuild string
		Output      *string
		OutputType  string
	}

	// repairTestPackage tracks the package verdict and its failed test names.
	repairTestPackage struct {
		state string
		tests map[string]struct{}
	}

	// repairTestEvents receives the Go test stream as the container writes it.
	// It retains only the unfinished JSON line and the eventual typed verdict.
	repairTestEvents struct {
		mu        sync.Mutex
		line      []byte
		packages  map[string]*repairTestPackage
		nameBytes int
		invalid   bool
		// progress tracks the package verdicts Go has published so far.
		progress goTestProgress
		// report receives the latest package observation when a verdict changes.
		report func(goTestProgress)
	}

	// repairTestOutcome includes the discovered packages for checking that the
	// original test suite still runs in the hybrid snapshot.
	repairTestOutcome struct {
		Check    genhighbay.RepairCheck `json:"check"`
		Packages []string               `json:"packages"`
	}
)

const (
	// maxGoTestEventLine bounds parser scratch independently of log retention.
	maxGoTestEventLine = 1 << 20
	// maxRepairTestNameBytes bounds names sent through the check helper result.
	maxRepairTestNameBytes = 128 << 10
)

// Write records complete JSON events and continues draining even when a stream
// is incomplete. The operator's raw log remains available for diagnosis.
func (events *repairTestEvents) Write(p []byte) (int, error) {
	events.mu.Lock()
	defer events.mu.Unlock()
	written := len(p)
	for len(p) > 0 && !events.invalid {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			i = len(p)
		}
		if len(events.line)+i > maxGoTestEventLine {
			events.invalid = true
			break
		}
		events.line = append(events.line, p[:i]...)
		if i == len(p) {
			break
		}
		events.record(events.line)
		events.line = events.line[:0]
		p = p[i+1:]
	}
	return written, nil
}

// record keeps package events and failed test names. Go build diagnostics and
// ordinary output frames remain in the captured log.
func (events *repairTestEvents) record(line []byte) {
	var event goTestEvent
	if err := json.Unmarshal(line, &event); err != nil {
		events.invalid = true
		return
	}
	switch event.Action {
	case "output", "run", "pause", "cont", "bench", "build-output", "build-fail":
		return
	case "start", "pass", "fail", "skip":
	default:
		events.invalid = true
		return
	}
	if event.Package == "" {
		events.invalid = true
		return
	}
	if event.Test != "" && event.Action != "fail" {
		return
	}
	pkg := events.packages[event.Package]
	if pkg == nil {
		events.nameBytes += len(event.Package) + 1
		if events.packages == nil {
			events.packages = make(map[string]*repairTestPackage)
		}
		pkg = &repairTestPackage{tests: make(map[string]struct{})}
		events.packages[event.Package] = pkg
	}
	if event.Test != "" {
		if _, seen := pkg.tests[event.Test]; !seen {
			events.nameBytes += len(event.Test) + 1
			pkg.tests[event.Test] = struct{}{}
		}
	} else if event.Action != "start" {
		before := pkg.state
		if pkg.state == "" {
			events.progress.Finished++
		}
		if pkg.state == "fail" || pkg.state == "build_failed" {
			events.progress.Failed--
		}
		if event.Action == "fail" {
			events.progress.Failed++
		}
		pkg.state = event.Action
		if event.Action == "fail" && event.FailedBuild != "" {
			pkg.state = "build_failed"
		}
		if events.report != nil && pkg.state != before {
			events.progress.LastCompleted = &goTestPackageResult{Package: event.Package, Action: event.Action}
			events.report(events.progress)
		}
	}
	events.invalid = events.nameBytes > maxRepairTestNameBytes
}

// outcome records confirmed package failures even when the test command was
// stopped. A verdict requires a complete stream consistent with the process exit.
func (events *repairTestEvents) outcome(opID string, passed bool, stopped error) repairTestOutcome {
	check := genhighbay.RepairCheck{
		OpID: opID, State: "passed", FailedPackages: []*genhighbay.TestPackageFailure{},
		BuildFailedPackages: []string{},
	}
	complete := !events.invalid && len(events.line) == 0 && len(events.packages) > 0
	packages := slices.Sorted(maps.Keys(events.packages))
	for _, name := range packages {
		pkg := events.packages[name]
		switch pkg.state {
		case "pass", "skip":
			complete = complete && len(pkg.tests) == 0
		case "fail":
			check.FailedPackages = append(check.FailedPackages, &genhighbay.TestPackageFailure{
				Package: name, FailedTests: slices.Sorted(maps.Keys(pkg.tests)),
			})
		case "build_failed":
			check.BuildFailedPackages = append(check.BuildFailedPackages, name)
		default:
			complete = false
		}
	}
	failed := len(check.FailedPackages) > 0 || len(check.BuildFailedPackages) > 0
	switch {
	case stopped != nil:
		check.State = "interrupted"
		check.Message = new("The check stopped before Go reported a complete test verdict. Read the saved output.")
	case !complete || failed == passed:
		check.State = "setup_failed"
		check.Message = new("Go did not report a complete test verdict. Read the check output and run the check again.")
	case len(check.BuildFailedPackages) > 0:
		check.State = "build_failed"
		check.Message = new(fmt.Sprintf("%d test package(s) could not build.", len(check.BuildFailedPackages)))
	case len(check.FailedPackages) > 0:
		check.State = "failed"
		check.Message = new(fmt.Sprintf("Tests failed in %d package(s).", len(check.FailedPackages)))
	default:
		check.Message = new("All discovered packages passed go test ./... with GOWORK=off.")
	}
	return repairTestOutcome{Check: check, Packages: packages}
}
