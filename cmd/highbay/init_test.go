package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/shquote"
)

// TestInitRefusesTheVersionFlagBeforeWriting includes an explicit empty
// value, which still asks to set the version for a default project.
func TestInitRefusesTheVersionFlagBeforeWriting(t *testing.T) {
	parent := t.TempDir()
	err := runInit([]string{"-dir", filepath.Join(parent, "shop"), "-module", "example.com/shop", "-highbay-version="}, io.Discard)
	require.ErrorContains(t, err, "-highbay-version applies only with -example")
	assert.ErrorContains(t, err, "the Highbay server chooses the Highbay version when it prepares eval/ for your first draft")
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// TestInitNextStepsGiveAWorkingFirstRunPath verifies the CLI handoff for the
// blank project and the worked example: the first line says which was
// created, the printed commands stage the entries the scaffold says that
// project has (the scaffold's tests hold that list to what Init writes),
// commit them and end by starting highbay in it, the operator tools are named
// only after that, and the text points to the documented change steps.
func TestInitNextStepsGiveAWorkingFirstRunPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		example bool
		created string
		first   string
		staged  string
	}{
		{name: "blank", created: initCreatedBlank,
			first:  "Created bakery with a system design,",
			staged: "git add .gitignore README.md go.mod go.sum design diagram docs gen"},
		{name: "worked example", example: true, created: initCreatedExample,
			first:  "Created the bakery service as Highbay's worked example:",
			staged: "git add .gitignore README.md AGENTS_QUICKSTART.md go.mod go.sum design diagram docs gen services eval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staged := strings.Join(scaffold.FirstCommitPaths(tc.example), " ")
			out := fmt.Sprintf(initNextSteps, shquote.Quote("/tmp/my shop"), "bakery", fmt.Sprintf(tc.created, "bakery"), staged)
			assert.True(t, strings.HasPrefix(out, tc.first), out)
			var commands []string
			for line := range strings.Lines(out) {
				if command, ok := strings.CutPrefix(line, "  "); ok {
					commands = append(commands, strings.TrimSuffix(command, "\n"))
				}
			}
			assert.Equal(t, []string{
				`cd '/tmp/my shop'`,
				"git init",
				tc.staged,
				`git commit -m "Start bakery from highbay init"`,
				"highbay",
			}, commands)
			_, after, ok := strings.Cut(out, "\n  highbay\n")
			require.True(t, ok)
			assert.Contains(t, after, "where you agree to designs and approve merges")
			assert.Contains(t, after, "highbay verify and highbay")
			assert.Contains(t, out, "check_project before committing")
			assert.Contains(t, out, "check the clean committed slice again")
			assert.Contains(t, out, "Highbay starts Studio verification")
			assert.Contains(t, out, "get_builder_assignment without arguments")
			assert.Contains(t, out, "highbay://golden-path")
			assert.Contains(t, out, "docs/REFERENCE.md#mcp-tools")
		})
	}
}

// TestRunVersionPrintsModuleVersionAndRejectsExtraArguments verifies `highbay
// version`, `highbay version -h`, `highbay help version`, and `highbay help`.
func TestRunVersionPrintsModuleVersionAndRejectsExtraArguments(t *testing.T) {
	var out bytes.Buffer
	want := buildVersion()
	if want == "" {
		want = "(devel)"
	}
	for _, command := range []string{"version", "-version", "--version", "-v"} {
		t.Run(command, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, run([]string{command}, &out))
			assert.Equal(t, want+"\n", out.String())
		})
	}

	out.Reset()
	require.NoError(t, run([]string{"version", "-h"}, &out))

	out.Reset()
	require.NoError(t, run([]string{"help", "version"}, &out))

	out.Reset()
	require.NoError(t, run([]string{"help"}, &out))
	assert.Contains(t, out.String(), "version         print the module version this highbay binary was built from")

	err := run([]string{"version", "extra"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unexpected arguments ["extra"]`)
}
