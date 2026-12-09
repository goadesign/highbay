// This file exercises Studio check_project compatibility with pre-existing
// relative in-root symbolic links (same-directory service fixtures and dotfile
// skill links) while keeping protection against out-of-root links, symlinked
// Go inputs, and Builder-introduced symbolic links.
package controlplane

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestStudioSlicePreexistingSymlinksAndGoInputProtection verifies that:
//   - relative in-root fixture links inside services/<svc>/ and dotfile skill
//     directory links committed before StartBuild pass both working-tree and
//     clean-commit check_project and allow sealing;
//   - the copied check snapshot preserves the relative link so tests reading it
//     observe the same-directory target bytes;
//   - out-of-root non-Go links, in-root .go links, and in-root directory links
//     exposing Go packages fail preflight before any container launches; and
//   - Builder-introduced in-root non-Go links still fail slice ownership.
func TestStudioSlicePreexistingSymlinksAndGoInputProtection(t *testing.T) {
	installFakeDocker(t)
	var observedFixture string
	daemon := newFakeDockerDaemon(t)
	daemon.onStart = func(container *recordedContainer) (string, string, int) {
		if len(container.Args) > 0 && container.Args[0] == "test" {
			for _, mount := range container.Mounts {
				if mount.Target == containerModCache {
					continue
				}
				if raw, err := os.ReadFile(filepath.Join(mount.Source, "services", "alpha", "testdata", "fixture_link.txt")); err == nil {
					observedFixture = string(raw)
				}
			}
		}
		return "", "", 0
	}
	t.Setenv("DOCKER_HOST", daemon.hostURI)

	repo, _, cp := newStudioBuildHarness(t)
	// Commit a pre-existing relative same-directory fixture link under
	// services/alpha/testdata/ and a dotfile skill directory link before StartBuild.
	writeTree(t, repo, map[string]string{
		"services/alpha/testdata/fixture_target.txt": "inherited-fixture-payload\n",
		".agents/skills/example/SKILL.md":            "# Example skill\n",
	})
	require.NoError(t, os.Symlink(
		"fixture_target.txt",
		filepath.Join(repo, "services", "alpha", "testdata", "fixture_link.txt"),
	))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".claude", "skills"), 0o750))
	require.NoError(t, os.Symlink(
		"../../.agents/skills/example",
		filepath.Join(repo, ".claude", "skills", "example"),
	))
	productionBuildGit(t, repo, "add",
		"services/alpha/testdata/fixture_target.txt",
		"services/alpha/testdata/fixture_link.txt",
		".agents/skills/example/SKILL.md",
		".claude/skills/example",
	)
	productionBuildGit(t, repo, "commit", "-m", "Add pre-existing relative fixture and skill symlinks")
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	files, eval, deps, goMod := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-symlink-compat", head, files, goMod, deps, eval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	_, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	assign, err := cp.GetBuilderAssignment(builderCtx, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, assign.ServiceKey)
	require.Equal(t, "alpha", *assign.ServiceKey)

	// Author a service test that reads the pre-existing same-directory fixture link.
	testFile := filepath.Join(assign.WorkingFolder, "services", "alpha", "fixture_test.go")
	require.NoError(t, os.WriteFile(testFile, []byte(`package alpha

import (
	"os"
	"testing"
)

func TestInheritedFixtureLink(t *testing.T) {
	got, err := os.ReadFile("testdata/fixture_link.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "inherited-fixture-payload\n" {
		t.Fatalf("unexpected fixture %q", string(got))
	}
}
`), 0o600))

	// 1. Working-tree check_project passes with pre-existing relative links.
	wtChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	wtChkDone := requireCheckCompleted(t, wtChk)
	assert.True(t, wtChkDone.Passed, "working-tree check_project must allow inherited in-root links: %s", wtChkDone.Message)
	assert.Equal(t, "inherited-fixture-payload\n", observedFixture)

	// 2. Security checks still fail preflight before launching any container:
	// out-of-root non-Go link, in-root .go link, and in-root Go-dir link.
	containerCount := func() int {
		daemon.mu.Lock()
		defer daemon.mu.Unlock()
		return len(daemon.containers)
	}
	outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(outsideSecret, []byte("HOST_SECRET_STAY_OUT\n"), 0o600))

	relOutside, err := filepath.Rel(filepath.Join(assign.WorkingFolder, "services", "alpha"), outsideSecret)
	require.NoError(t, err)
	escapeLink := filepath.Join(assign.WorkingFolder, "services", "alpha", "escape.txt")
	require.NoError(t, os.Symlink(relOutside, escapeLink))
	before := containerCount()
	escapeChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	escapeChkDone := requireCheckCompleted(t, escapeChk)
	assert.False(t, escapeChkDone.Passed)
	assert.Equal(t, before, containerCount(), "out-of-root non-Go symlink must fail preflight with zero containers")
	assert.NotContains(t, escapeChkDone.Message, "HOST_SECRET_STAY_OUT")
	require.NoError(t, os.Remove(escapeLink))

	inRootGoLink := filepath.Join(assign.WorkingFolder, "services", "alpha", "aliased.go")
	require.NoError(t, os.Symlink("fixture_test.go", inRootGoLink))
	inRootGoChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, inRootGoChk).Passed)
	assert.Equal(t, before, containerCount(), "in-root .go symlink must fail preflight with zero containers")
	require.NoError(t, os.Remove(inRootGoLink))

	betaAlias := filepath.Join(assign.WorkingFolder, "services", "alpha", "beta_alias")
	require.NoError(t, os.Symlink("../beta", betaAlias))
	betaAliasChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, betaAliasChk).Passed)
	assert.Equal(t, before, containerCount(), "in-root directory symlink exposing Go packages must fail preflight with zero containers")
	require.NoError(t, os.Remove(betaAlias))

	// 3. Builder-introduced in-root non-Go link is rejected by slice ownership.
	builderLink := filepath.Join(assign.WorkingFolder, "services", "alpha", "testdata", "builder_link.txt")
	require.NoError(t, os.Symlink("fixture_target.txt", builderLink))
	builderLinkChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	builderLinkDone := requireCheckCompleted(t, builderLinkChk)
	assert.False(t, builderLinkDone.Passed)
	assert.Contains(t, builderLinkDone.Message, "Slice ownership check failed")
	require.NoError(t, os.Remove(builderLink))

	// 4. Clean commit with inherited links passes check_project and seals alpha.
	observedFixture = ""
	productionBuildGit(t, assign.WorkingFolder, "add", "services/alpha/fixture_test.go")
	productionBuildGit(t, assign.WorkingFolder, "commit", "-m", "Add test reading inherited fixture link")
	cleanChk, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	cleanChkDone := requireCheckCompleted(t, cleanChk)
	assert.True(t, cleanChkDone.Passed, "clean-commit check_project must seal slice with inherited links: %s", cleanChkDone.Message)
	assert.Equal(t, "inherited-fixture-payload\n", observedFixture)

	nextAssign, err := cp.GetBuilderAssignment(builderCtx, &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, nextAssign.ServiceKey)
	assert.Equal(t, "beta", *nextAssign.ServiceKey, "alpha must seal and advance to beta")
}
