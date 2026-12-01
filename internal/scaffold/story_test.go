// This file checks that a starter ships its Story and requires the Story
// language at the version this Highbay evaluates.
package scaffold

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay"
)

// TestStarterRequiresAndShipsItsStory checks that newData copies the Story
// module version Highbay's go.mod requires, that the example's go.mod requires
// exactly that version, and that design/stories/prices.go, whose import of the Story
// language is what keeps the requirement through go mod tidy, reaches the
// generator with the other design files. It also checks that the starter
// holds the test its Story's finished flow requires and that its README names
// both. The Go command and the generator are stand-ins.
func TestStarterRequiresAndShipsItsStory(t *testing.T) {
	highbayMod, err := modfile.Parse("go.mod", []byte(highbay.GoMod()), nil)
	require.NoError(t, err)
	required := ""
	for _, r := range highbayMod.Require {
		if r.Mod.Path == storyModule {
			required = r.Mod.Version
		}
	}
	require.NotEmpty(t, required, "Highbay's go.mod requires the Story module")
	d, err := newData(Options{Module: "example.com/shop", HighbayVersion: published})
	require.NoError(t, err)
	assert.Equal(t, required, d.StoryVersion)

	dir := filepath.Join(t.TempDir(), "shop")
	run := func(_ context.Context, moduleDir, _ string, args ...string) error { return fakeGo(moduleDir, args) }
	gen := &fakeGenerator{pkgs: []string{"shop"}, extra: map[string]string{quickstartGuide: "guide\n"}}
	_, err = Init(t.Context(), Options{
		Dir: dir, WorkDir: t.TempDir(), Module: "example.com/shop", HighbayVersion: published, Example: true,
	}, run, gen)
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	starterMod, err := modfile.Parse("go.mod", raw, nil)
	require.NoError(t, err)
	versions := map[string]string{}
	for _, r := range starterMod.Require {
		versions[r.Mod.Path] = r.Mod.Version
	}
	assert.Equal(t, required, versions[storyModule], "the starter requires the Story language Highbay evaluates")

	require.NotEmpty(t, gen.inputs)
	story := gen.inputs[0]["design/stories/prices.go"]
	assert.Contains(t, story, `import . "github.com/goadesign/highbay/story/dsl"`)
	assert.Contains(t, story, `Flow("prices-cookie", "Price a cookie"`, "one finished flow, apart from the hand-written tests")
	assert.NotContains(t, story, "[[", "every template field is rendered")
	shipped, err := os.ReadFile(filepath.Join(dir, "design", "stories", "prices.go"))
	require.NoError(t, err)
	assert.Equal(t, story, string(shipped), "the project holds the Story the generator saw")

	// A build requires the method PricesCookie for flow prices-cookie; the
	// starter's real suite test proves that pairing with the generator.
	hooks, err := os.ReadFile(filepath.Join(dir, "eval", "acceptance", "acceptance.go"))
	require.NoError(t, err)
	assert.Contains(t, string(hooks), "func (h *Hooks) PricesCookie(ctx context.Context) (eval.Result, error)",
		"the starter ships the test its Story's finished flow requires")
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	for _, named := range []string{"`design/stories/prices.go`", "`prices-cookie`", "`PricesCookie`", "`eval/design/story_tests.go`"} {
		assert.Contains(t, string(readme), named, "the README says where the Story and its test are")
	}
}
