// Command testcheck forwards go test -json output and rejects an invocation
// that selected no named tests, omitted a name supplied as an argument, or
// emitted any test, package, or build failure event.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
)

// testEvent contains only the fields that establish actual test selection and
// test, package, or build failure outcomes. Output text alone never establishes
// selection or failure.
type testEvent struct {
	Action string
	Test   string
}

// main forwards all JSON output bytes and exits non-zero when go test reports a
// build, package, or test failure, malformed JSON, or incomplete selection.
// Checking failure events keeps them fatal even when the caller omits pipefail.
func main() {
	if err := check(os.Stdin, os.Stdout, os.Args[1:]...); err != nil {
		log.New(os.Stderr, "testcheck: ", 0).Fatal(err)
	}
}

// check preserves original output bytes while inspecting one JSON event at a
// time. Each required name must have its own selection event. A selected test
// may skip. On malformed input, check forwards the unread remainder before
// returning failure.
func check(input io.Reader, output io.Writer, required ...string) error {
	reader := bufio.NewReader(input)
	missing := make(map[string]struct{}, len(required))
	for _, name := range required {
		missing[name] = struct{}{}
	}
	selected := false
	failed := false
	buildFailed := false
	for {
		record, readErr := reader.ReadBytes('\n')
		if len(record) > 0 {
			n, err := output.Write(record)
			if err != nil {
				return fmt.Errorf("forward test output: %w", err)
			}
			if n != len(record) {
				return fmt.Errorf("forward test output: %w", io.ErrShortWrite)
			}
			if len(bytes.TrimSpace(record)) > 0 {
				var event testEvent
				if err := json.Unmarshal(record, &event); err != nil {
					// Diagnostics after the bad record remain visible to CI.
					_, drainErr := io.Copy(output, reader)
					return errors.Join(
						fmt.Errorf("decode go test JSON event: %w", err),
						readFailure(readErr),
						forwardFailure(drainErr),
					)
				}
				switch event.Action {
				case "build-fail":
					buildFailed = true
				case "fail":
					failed = true
				}
				if event.Test != "" {
					switch event.Action {
					case "run", "pass", "skip", "fail":
						selected = true
						delete(missing, event.Test)
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readFailure(readErr)
		}
	}
	if buildFailed {
		return errors.New("go test reported a build failure")
	}
	if failed {
		return errors.New("go test reported a test or package failure")
	}
	if len(missing) > 0 {
		names := slices.Sorted(maps.Keys(missing))
		return fmt.Errorf("go test did not select required tests: %s", strings.Join(names, ", "))
	}
	if !selected {
		return errors.New("go test selected no named tests, examples, or fuzz tests")
	}
	return nil
}

// readFailure distinguishes a clean stream end from lost input.
func readFailure(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("read test output: %w", err)
}

// forwardFailure reports a failed drain without hiding the original parse error.
func forwardFailure(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("forward remaining test output: %w", err)
}
