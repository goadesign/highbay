package genpublish

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// generatedRecord lists the exact bytes in generatedFiles and no project files.
const generatedRecord = `{
  "generated_by": "highbay",
  "files": {
    "gen/goa.json": "5efcba2c7cb755e4e52296cbc1524b833d4a53737067ccd82ab62ad96255a351",
    "gen/orders/service.go": "4209f3ccea14ffd7bf2039fdb6490bef941bf1da9f6e0b0f4e76c82776adf9c4"
  }
}
`

// defaultNoReplace and defaultExchangeNames are the production rename calls
// the tests restore.
var (
	defaultNoReplace     = noReplace
	defaultExchangeNames = exchangeNames
)

// generatedFiles is a small generated set: one service package file and the
// version file.
var generatedFiles = map[string][]byte{
	"gen/orders/service.go": []byte("package orders\n"),
	"gen/goa.json":          []byte("{\"goa_version\": \"test\"}\n"),
}

// TestStagePublishesGeneratedFilesAndTheirDigests checks the exchanged tree.
func TestStagePublishesGeneratedFilesAndTheirDigests(t *testing.T) {
	const (
		stalePath    = "gen/stale/old.go"
		staleContent = "package stale\n"
	)
	digest, err := fileDigest(strings.NewReader(staleContent))
	require.NoError(t, err)
	previous, err := encodeOutputs(map[string]string{stalePath: digest})
	require.NoError(t, err)

	cases := []struct {
		name string
		// before lays out the module's gen/ before publishing.
		before map[string]string
		// want maps every file under gen/ afterwards to its content.
		want map[string]string
	}{
		{
			name: "no gen yet",
			want: map[string]string{"gen/orders/service.go": "package orders\n", "gen/goa.json": "{\"goa_version\": \"test\"}\n"},
		},
		{
			name: "stale subdirectory removed, top-level user file kept, goa.json rewritten",
			before: map[string]string{
				stalePath:      staleContent,
				OutputsPath:    string(previous),
				"gen/NOTES.md": "mine\n",
				"gen/goa.json": "old\n",
			},
			want: map[string]string{
				"gen/orders/service.go": "package orders\n",
				"gen/goa.json":          "{\"goa_version\": \"test\"}\n",
				"gen/NOTES.md":          "mine\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, root := moduleRoot(t)
			layout(t, dir, tc.before)
			stage, err := newStage(root)
			require.NoError(t, err)
			require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
			published, err := stage.exchange(root)
			require.True(t, published)
			require.NoError(t, err)
			require.NoError(t, stage.report(root, &Result{}))
			require.NoError(t, stage.cleanup(root))
			tc.want[OutputsPath] = generatedRecord
			assert.Equal(t, tc.want, files(t, dir, "gen"))
			assert.Empty(t, leftoverStages(root), "the staging directory is removed")
		})
	}
}

func TestStageFailureBeforeTheExchangeLeavesGenUntouched(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/orders/service.go": "old\n"})
	stage, err := newStage(root)
	require.NoError(t, err)
	require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
	exchangeNames = func(int, string, int, string) error { return syscall.EIO }
	t.Cleanup(func() { exchangeNames = defaultExchangeNames })

	published, err := stage.exchange(root)
	require.False(t, published)
	require.ErrorIs(t, err, syscall.EIO)
	require.NoError(t, stage.cleanup(root))
	assert.Equal(t, map[string]string{"gen/orders/service.go": "old\n"}, files(t, dir, "gen"))
	assert.Empty(t, leftoverStages(root))
}

func TestStageExclusiveExchangeLosesARaceWithoutTouchingGen(t *testing.T) {
	dir, root := moduleRoot(t)
	stage, err := newStage(root)
	require.NoError(t, err)
	require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
	// gen/ appears after staging decided there was none.
	noReplace = func(fromfd int, from string, tofd int, to string) error {
		layout(t, dir, map[string]string{"gen/theirs.go": "theirs\n"})
		return defaultNoReplace(fromfd, from, tofd, to)
	}
	t.Cleanup(func() { noReplace = defaultNoReplace })

	published, err := stage.exchange(root)
	require.False(t, published)
	require.Error(t, err)
	require.NoError(t, stage.cleanup(root))
	assert.Equal(t, map[string]string{"gen/theirs.go": "theirs\n"}, files(t, dir, "gen"))
}

// A different gen/ appeared after staging copied the project files.
func TestStageRefusesAReplacementTree(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{"gen/first": "first"})
	stage, err := newStage(root)
	require.NoError(t, err)
	require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
	require.NoError(t, root.Rename("gen", "moved"))
	layout(t, dir, map[string]string{"gen/second": "second"})
	published, err := stage.exchange(root)
	assert.False(t, published)
	assert.Error(t, err)
	require.NoError(t, stage.cleanup(root))
	assert.Equal(t, map[string]string{"gen/second": "second"}, files(t, dir, "gen"))
}

func TestGenThatIsNotADirectoryIsRefused(t *testing.T) {
	dir, root := moduleRoot(t)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "gen")))
	stage, err := newStage(root)
	require.NoError(t, err)
	require.ErrorContains(t, stage.write(root, generatedFiles, ownsOutput), "gen is not a directory")
	require.NoError(t, stage.cleanup(root))
}

func TestCleanupNeverDeletesAReplacementByName(t *testing.T) {
	cases := []struct {
		name string
		// replace puts something else at the staging directory's name after
		// the exchange.
		replace func(t *testing.T, dir, name string)
	}{
		{name: "another directory", replace: func(t *testing.T, dir, name string) {
			layout(t, dir, map[string]string{name + "/keep.txt": "keep\n"})
		}},
		{name: "a symbolic link", replace: func(t *testing.T, dir, name string) {
			outside := t.TempDir()
			layout(t, outside, map[string]string{"keep.txt": "keep\n"})
			require.NoError(t, os.Symlink(outside, filepath.Join(dir, name)))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, root := moduleRoot(t)
			layout(t, dir, map[string]string{"gen/orders/old.go": "old\n"})
			stage, err := newStage(root)
			require.NoError(t, err)
			require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
			published, err := stage.exchange(root)
			require.True(t, published)
			require.NoError(t, err)
			// A local process renames the staging directory A and puts
			// something else at its old name.
			require.NoError(t, os.Rename(filepath.Join(dir, stage.name), filepath.Join(dir, ".moved-A")))
			tc.replace(t, dir, stage.name)

			err = stage.cleanup(root)
			require.ErrorContains(t, err, "no longer names the staging directory")
			assert.Empty(t, files(t, dir, ".moved-A"), "the old tree inside the held directory is removed")
			keep, err := os.ReadFile(filepath.Join(dir, stage.name, "keep.txt"))
			require.NoError(t, err)
			assert.Equal(t, "keep\n", string(keep), "the replacement and its file survive")
			assert.Equal(t, "package orders\n", files(t, dir, "gen")["gen/orders/service.go"])
		})
	}
}

func TestAcquireRefusesAStagingDirectoryReplacedBeforeItWasOpened(t *testing.T) {
	cases := []struct {
		name string
		// replace puts something else at name between its creation and
		// acquisition.
		replace func(t *testing.T, dir, name string)
		// survivor is a file that must still exist afterwards, if any.
		survivor string
	}{
		{name: "public empty directory", replace: func(t *testing.T, dir, name string) {
			require.NoError(t, os.Chmod(filepath.Join(dir, name), 0o755))
		}},
		{name: "directory holding a foreign gen", replace: func(t *testing.T, dir, name string) {
			require.NoError(t, os.Remove(filepath.Join(dir, name)))
			layout(t, dir, map[string]string{name + "/gen/theirs.go": "theirs\n"})
			require.NoError(t, os.Chmod(filepath.Join(dir, name), 0o700))
		}, survivor: "gen/theirs.go"},
		{name: "symbolic link to a directory outside the module", replace: func(t *testing.T, dir, name string) {
			require.NoError(t, os.Remove(filepath.Join(dir, name)))
			outside := t.TempDir()
			layout(t, outside, map[string]string{"gen/theirs.go": "theirs\n"})
			require.NoError(t, os.Symlink(outside, filepath.Join(dir, name)))
		}, survivor: "gen/theirs.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, root := moduleRoot(t)
			const name = ".highbay-gen-test"
			require.NoError(t, root.Mkdir(name, 0o700))
			tc.replace(t, dir, name)

			stage, err := acquireStage(root, name)
			require.Error(t, err)
			assert.Nil(t, stage)
			if tc.survivor == "" {
				assert.ErrorContains(t, err, "not private")
				assert.NoDirExists(t, filepath.Join(dir, name, "gen"))
				return
			}
			got, err := os.ReadFile(filepath.Join(dir, name, tc.survivor))
			require.NoError(t, err, "nothing in the replacement is removed")
			assert.Equal(t, "theirs\n", string(got))
		})
	}
}

// A readable file can be private only because its parent is. Check every
// surviving parent in the stage and after the initial exchange and replay.
func TestKeptUserFilesKeepTheirPermissions(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{
		"gen/run.sh":                "#!/bin/sh\n",
		"gen/private.txt":           "secret\n",
		"gen/orders/private/labels": "secret labels",
		"gen/tools/go.mod":          "module example.com/tools\n",
		"gen/tools/data/labels":     "other labels",
	})
	modes := map[string]os.FileMode{
		"gen": 0o710, "gen/run.sh": 0o755, "gen/private.txt": 0o600,
		"gen/orders": 0o750, "gen/orders/private": 0o700, "gen/orders/private/labels": 0o644,
		"gen/tools": 0o755, "gen/tools/data": 0o700, "gen/tools/data/labels": 0o644,
	}
	for name, mode := range modes {
		require.NoError(t, root.Chmod(name, mode))
	}
	check := func(tree *os.Root) {
		t.Helper()
		for name, want := range modes {
			info, err := tree.Stat(name)
			require.NoError(t, err)
			assert.Equal(t, want, info.Mode().Perm(), name)
		}
	}
	for range 2 {
		stage, err := newStage(root)
		require.NoError(t, err)
		info, err := stage.dir.Stat(".")
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		require.NoError(t, stage.write(root, generatedFiles, ownsOutput))
		check(stage.dir)
		published, err := stage.exchange(root)
		require.True(t, published)
		require.NoError(t, err)
		check(root)
		require.NoError(t, stage.cleanup(root))
	}
}

func TestWriteSideFileReplacesTheGuide(t *testing.T) {
	dir, root := moduleRoot(t)
	layout(t, dir, map[string]string{quickstartGuide: "old\n"})
	require.NoError(t, writeSideFile(root, quickstartGuide, []byte("new\n")))
	got, err := os.ReadFile(filepath.Join(dir, quickstartGuide))
	require.NoError(t, err)
	assert.Equal(t, "new\n", string(got))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left")
}

// moduleRoot returns a temporary module directory and an os.Root on it.
func moduleRoot(t *testing.T) (string, *os.Root) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	return dir, root
}

// layout writes files, keyed by slash-separated path, under dir.
func layout(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
}

// files returns every regular file under dir/sub, keyed by its path relative
// to dir, with its content. A missing sub is empty.
func files(t *testing.T, dir, sub string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(filepath.Join(dir, sub), func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return filepath.SkipDir
		}
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			content, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = string(content)
		}
		return nil
	})
	require.NoError(t, err)
	return out
}
