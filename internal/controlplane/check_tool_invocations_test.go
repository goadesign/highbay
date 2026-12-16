package controlplane

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckRequiredInvocations proves that any of the supported sources can
// corroborate a selected test's command. An optional or unselected command
// cannot use a package declaration to trigger installation.
func TestCheckRequiredInvocations(t *testing.T) {
	const tests = `package checktools
import ("testing"; "os/exec")
func TestRequired(t *testing.T) {
    note(t, "running the required script")
    requireScript(t, "testdata/required.sh")
}
func TestOptional(t *testing.T) { optionalScript(t) }
func TestOptionalGuard(t *testing.T) { optionalGuard(t) }
func TestOptionalHelper(t *testing.T) {
    skipWithoutTool(t, "curl")
    if err := exec.Command("sh", "testdata/optional.sh").Run(); err != nil { t.Fatal(err) }
}
`
	const helpers = `package checktools
import ("testing"; "os/exec")
func note(t *testing.T, text string) {
    t.Helper()
    t.Log(text)
}
func requireScript(t *testing.T, script string) {
    if err := exec.Command("sh", script).Run(); err != nil { t.Fatal(err) }
}
func optionalScript(t *testing.T) {
    if err := exec.Command("sh", "testdata/optional.sh").Run(); err != nil { t.Skip(err) }
}
func optionalGuard(t *testing.T) {
    if _, err := exec.LookPath("curl"); err != nil { t.Skip(err) }
    if err := exec.Command("sh", "testdata/optional.sh").Run(); err != nil { t.Fatal(err) }
}
func skipWithoutTool(t *testing.T, command string) {
    if _, err := exec.LookPath(command); err != nil { t.Skip(err) }
}
`
	const excluded = `package checktools
import ("testing"; "os/exec")
func TestOtherPlatform(t *testing.T) {
    if err := exec.Command("shellcheck", "--version").Run(); err != nil { t.Fatal(err) }
}
`
	files := fstest.MapFS{
		"pkg/example_test.go":      {Data: []byte(tests)},
		"pkg/helpers_test.go":      {Data: []byte(helpers)},
		"pkg/platform_test.go":     {Data: []byte(excluded)},
		"pkg/testdata/required.sh": {Data: []byte("set -eu\nexec jq --version\n")},
		"pkg/testdata/optional.sh": {Data: []byte("exec curl --version\n")},
	}
	for _, test := range []struct {
		name, source string
	}{
		{"scripts/setup-test.sh", "apt-get update && sudo apt-get install -y jq curl shellcheck\n"},
		{"Makefile", "prepare-test:\n\t@sudo apt-get install --no-install-recommends -y jq curl shellcheck\n"},
		{".github/workflows/test.yml", `jobs:
  checks:
    steps:
      - run: sudo apt-get install -y jq curl shellcheck
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			setup := make(map[string]checkToolSource)
			collectCheckSetupPackages(setup, test.name, []byte(test.source))
			require.Len(t, setup, 3)
			assert.Equal(t, test.name, setup["jq"].File)
			needs, err := checkRequiredInvocations(files, "pkg", []string{"example_test.go", "helpers_test.go"}, setup)
			require.NoError(t, err)
			assert.Equal(t, []checkToolRequirement{{command: "jq", file: "pkg/testdata/required.sh", line: 2}}, needs)
		})
	}
}
