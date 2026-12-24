// These tests distinguish checked command requirements from optional calls
// before a project check requests any packages.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestCheckToolRequirements proves that a failing lookup in a selected test
// is evidence, including in a table-driven subtest. Mere uses of a command,
// optional lookups and unrelated error assertions provide no evidence.
func TestCheckToolRequirements(t *testing.T) {
	t.Parallel()
	const source = `package example
import (
	runner "os/exec"
	"testing"
	checks "github.com/stretchr/testify/require"
)

func TestRequired(t *testing.T) {
	for _, title := range []string{"first", "second"} {
		t.Run(title, func(sub *testing.T) {
//line generated.go:900
			resolved, err := runner.LookPath("probejson")
			checks.NoError(sub, err)
			checks.NotEmpty(sub, resolved)
		})
	}
}

func TestFatal(t *testing.T) {
	_, err := runner.LookPath("shellcheck")
	if err != nil {
		t.Fatalf("tool is required: %v", err)
	}
}

func TestOptional(t *testing.T) {
	_, err := runner.LookPath("optional")
	if err != nil {
		t.Skip(err)
	}
}

func TestDisabled(t *testing.T) {
	t.Skip("manual only")
	_, err := runner.LookPath("manual-tool")
	checks.NoError(t, err)
}

func TestAbsence(t *testing.T) {
	_, err := runner.LookPath("expected-missing")
	checks.Error(t, err)
	checks.Error(t, runner.Command("also-missing").Run())
}

func TestDifferentError(t *testing.T) {
	var prior error
	_, err := runner.LookPath("different-error")
	checks.NoError(t, prior)
	checks.Error(t, err)
}

func TestShadowing(t *testing.T) {
	runner := struct { LookPath func(string) (string, error) }{}
	_, err := runner.LookPath("fake")
	checks.NoError(t, err)
}

func TestUnrelatedCallback(t *testing.T) {
	do := func(callback func(*testing.T)) {}
	do(func(sub *testing.T) {
		_, err := runner.LookPath("unused-callback")
		checks.NoError(sub, err)
	})
}
`
	assert.Equal(t, []checkToolRequirement{
		{command: "probejson", file: "widget_test.go", line: 12},
		{command: "shellcheck", file: "widget_test.go", line: 20},
	}, checkToolRequirements("widget_test.go", []byte(source)))
}

// TestCheckToolHintRecognizesSplitLookup keeps discovery independent of the
// chunk sizes used to copy a selected source file.
func TestCheckToolHintRecognizesSplitLookup(t *testing.T) {
	t.Parallel()
	var hint checkToolHint
	for _, chunk := range []string{"exec.Lo", "ok", "Pa", "th(\"probe\")"} {
		n, err := hint.Write([]byte(chunk))
		assert.NoError(t, err)
		assert.Equal(t, len(chunk), n)
	}
	assert.True(t, hint.found)
}
