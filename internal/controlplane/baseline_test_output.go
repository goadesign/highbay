// This file keeps the original Go test output readable and records where its
// named failures appear in that same saved output.
package controlplane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	// baselineTestFailuresFile belongs to the original check operation.
	baselineTestFailuresFile = "baseline-test-failures.json"
	// baselineTestEvidenceBytes bounds this operation's evidence file on disk.
	baselineTestEvidenceBytes = 1 << 20
)

type (
	// baselineTestFailures describes the original Go command's named failures.
	// A partial stream can still contain a complete named failure.
	baselineTestFailures struct {
		Complete bool                  `json:"complete"`
		Failures []baselineTestFailure `json:"failures"`
	}

	// baselineTestFailure is one Go-reported failure and where its output
	// starts, when that output was retained in the original log.
	baselineTestFailure struct {
		Package  string            `json:"package"`
		Test     string            `json:"test"`
		Offset   *int64            `json:"output_offset,omitempty"`
		Reported *baselineTestSite `json:"reported_site,omitempty"`
	}

	// baselineTestSite records the module-relative path and line reported in
	// the original test's output. It does not authorize a file read by itself.
	baselineTestSite struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	}

	// baselineTestOutput follows the first retained offset and the one
	// distinct absolute location, when the test output reports only one.
	baselineTestOutput struct {
		offset    *int64
		reported  baselineTestSite
		ambiguous bool
	}

	// baselineTestCapture consumes only the original test command's stream.
	// It tracks retained offsets for tests in packages that have not finished.
	baselineTestCapture struct {
		mu            sync.Mutex
		output        *capWriter
		source        string
		line          []byte
		unframed      bool
		packages      map[string]map[string]baselineTestOutput
		finished      bool
		incomplete    bool
		evidenceBytes int
		failures      []baselineTestFailure
		// report receives the package counts as Go reports package
		// results; nil when the capture only reads saved output.
		report *checkProgressReporter
		// finishedPackages and failedPackages count package-level results.
		finishedPackages, failedPackages int
	}
)

// baselineLocationPattern recognizes the absolute file and line that Go
// prints with -fullpath. A basename or relative path has no source authority.
var baselineLocationPattern = regexp.MustCompile(`^[ ]+(/[^\r\n:]+\.go):([1-9][0-9]*): `)

// Write accepts partial and complete Go event lines without impeding capture.
// A line larger than parser scratch is preserved as text, with no named evidence.
func (capture *baselineTestCapture) Write(p []byte) (int, error) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	n := len(p)
	for len(p) != 0 {
		end := bytes.IndexByte(p, '\n')
		part := p
		if end >= 0 {
			part = p[:end+1]
		}
		if capture.unframed || len(capture.line)+len(part) > maxGoTestEventLine {
			if !capture.unframed {
				if _, err := capture.output.Write(capture.line); err != nil {
					return 0, err
				}
				capture.line = nil
				capture.incomplete = true
			}
			if _, err := capture.output.Write(part); err != nil {
				return 0, err
			}
			capture.unframed = end < 0
		} else {
			capture.line = append(capture.line, part...)
			if end >= 0 {
				if err := capture.record(capture.line); err != nil {
					return 0, err
				}
				capture.line = capture.line[:0]
			}
		}
		p = p[len(part):]
	}
	return n, nil
}

// record writes Go's Output text verbatim. Plain command diagnostics and
// unrecognized frames remain in the log without inventing test associations.
func (capture *baselineTestCapture) record(line []byte) error {
	var event goTestEvent
	if err := json.Unmarshal(line, &event); err != nil {
		capture.incomplete = true
		_, err = capture.output.Write(line)
		return err
	}
	tests := capture.packages[event.Package]
	switch event.Action {
	case "output", "build-output":
		if event.Output == nil {
			break
		}
		start := capture.output.size()
		if _, err := capture.output.Write([]byte(*event.Output)); err != nil {
			return err
		}
		if event.Action == "output" && tests != nil && event.Test != "" && *event.Output != "" {
			output := tests[event.Test]
			if capture.output.size()-start == int64(len(*event.Output)) {
				if output.offset == nil {
					output.offset = &start
				}
			} else {
				output.offset = nil
			}
			if event.OutputType == "error" {
				output.recordLocation(*event.Output)
			}
			tests[event.Test] = output
		}
		return nil
	case "start":
		if event.Package == "" || event.Test != "" {
			break
		}
		if capture.packages == nil {
			capture.packages = make(map[string]map[string]baselineTestOutput)
		}
		capture.packages[event.Package] = make(map[string]baselineTestOutput)
		return nil
	case "pass", "fail", "skip":
		if event.Package == "" {
			break
		}
		if event.Test == "" {
			delete(capture.packages, event.Package)
			capture.finished = true
			capture.finishedPackages++
			if event.Action == "fail" {
				capture.failedPackages++
			}
			capture.reportPackages()
			return nil
		}
		if tests == nil {
			break
		}
		if event.Action == "fail" && event.FailedBuild == "" {
			output := tests[event.Test]
			failure := baselineTestFailure{
				Package: event.Package, Test: event.Test, Offset: output.offset,
			}
			name, err := filepath.Rel(capture.source, output.reported.Path)
			if !output.ambiguous && err == nil && filepath.IsLocal(name) && name != "." && fs.ValidPath(name) && !strings.ContainsRune(name, 0) {
				failure.Reported = &baselineTestSite{Path: name, Line: output.reported.Line}
			}
			if err := capture.keepFailure(failure); err != nil {
				return err
			}
		}
		delete(tests, event.Test)
		return nil
	case "run", "pause", "cont", "bench", "build-fail":
		return nil
	}
	capture.incomplete = true
	_, err := capture.output.Write(line)
	return err
}

// reportPackages sends the package counts after a package finished. The
// caller holds mu.
func (capture *baselineTestCapture) reportPackages() {
	if capture.report != nil {
		capture.report.packages(goTestPackageCounts{Finished: capture.finishedPackages, Failed: capture.failedPackages})
	}
}

// recordLocation leaves matching repeated reports usable but refuses to pick
// a site when a test logs different absolute locations.
func (output *baselineTestOutput) recordLocation(text string) {
	if output.ambiguous {
		return
	}
	match := baselineLocationPattern.FindStringSubmatch(text)
	if match == nil {
		return
	}
	line, err := strconv.Atoi(match[2])
	if err != nil {
		output.ambiguous = true
		return
	}
	site := baselineTestSite{Path: strings.Clone(match[1]), Line: line}
	if output.reported.Path == "" {
		output.reported = site
	} else if output.reported != site {
		output.ambiguous = true
		output.reported = baselineTestSite{}
	}
}

// keepFailure accounts for the serialized entry before retaining it. Leave
// room for the enclosing record and mark any omitted entries explicitly.
func (capture *baselineTestCapture) keepFailure(failure baselineTestFailure) error {
	raw, err := json.Marshal(failure)
	if err != nil {
		return err
	}
	if capture.evidenceBytes+len(raw)+1 > baselineTestEvidenceBytes-128 {
		capture.incomplete = true
		return nil
	}
	capture.evidenceBytes += len(raw) + 1
	capture.failures = append(capture.failures, failure)
	return nil
}

// Flush keeps an unfinished line before the command's exit line in the log.
// An incomplete event cannot establish a failure or an output anchor.
func (capture *baselineTestCapture) Flush() error {
	if len(capture.line) != 0 {
		capture.incomplete = true
		_, err := capture.output.Write(capture.line)
		capture.line = nil
		return err
	}
	return nil
}

// save records failures beside the held log after the output stream settles.
func (capture *baselineTestCapture) save(exited bool) error {
	if !capture.finished && len(capture.packages) == 0 {
		return nil
	}
	record := baselineTestFailures{
		Complete: exited && capture.finished && !capture.incomplete && len(capture.packages) == 0,
		Failures: capture.failures,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode test evidence: %w", err)
	}
	return capture.output.evidence.WriteFile(baselineTestFailuresFile, raw, 0o600)
}
