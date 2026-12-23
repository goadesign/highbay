// This file proves how the project server opens the state folder its launcher names.
package project

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/abspath"
)

// TestOpenServesOnlyTheNamedProjectState opens an initialized state folder exactly as
// Discover found it under a physical root, as the `highbay` command's operator root is,
// and refuses every folder that is not that project's private state.
func TestOpenServesOnlyTheNamedProjectState(t *testing.T) {
	root := physicalTempDir(t)
	state := initializedState(t, root, t.TempDir())
	record, err := os.ReadFile(filepath.Join(state.Dir, "project.json"))
	require.NoError(t, err)

	opened, err := Open(state.Dir)
	require.NoError(t, err)
	assert.Equal(t, state.Dir, opened.Dir)
	assert.Equal(t, state.Record, opened.Record)

	uninitialized, err := Discover(root, t.TempDir())
	require.NoError(t, err)
	lock, err := uninitialized.StartLock(context.Background())
	require.NoError(t, err)
	require.NoError(t, lock.Close())

	// A copied record in a folder named for another project folder belongs to no project.
	foreign := projectDirectory(root, t.TempDir())
	writeStateCopy(t, foreign, record)

	// A correctly named copy under a root inside the project folder is the project's own file tree.
	insideRoot := filepath.Join(state.Record.Directory, "operator")
	require.NoError(t, os.Mkdir(insideRoot, 0o700))
	inside := projectDirectory(insideRoot, state.Record.Directory)
	writeStateCopy(t, inside, record)

	// The same folder reached through a linked root is not the physical path highbay passes.
	alias := filepath.Join(physicalTempDir(t), "alias")
	require.NoError(t, os.Symlink(root, alias))

	shared := filepath.Join(root, "shared-state")
	require.NoError(t, os.Mkdir(shared, 0o700))
	require.NoError(t, os.Chmod(shared, 0o755))
	linked := filepath.Join(root, "linked-state")
	require.NoError(t, os.Symlink(state.Dir, linked))

	corrupt := projectDirectory(root, t.TempDir())
	writeStateCopy(t, corrupt, []byte(`{"id":"x"}`))

	relative, err := filepath.Rel(root, state.Dir)
	require.NoError(t, err)

	// A record must name its project folder by the path the volume stores for it. Each
	// copy below sits under the folder name derived from the spelling its record uses,
	// so only the comparison with the independently resolved path can refuse it.
	withDirectory := func(directory string) string {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(record, &fields))
		fields["directory"] = directory
		raw, err := json.Marshal(fields)
		require.NoError(t, err)
		copyDir := projectDirectory(root, directory)
		writeStateCopy(t, copyDir, raw)
		return copyDir
	}
	projectAlias := filepath.Join(physicalTempDir(t), "project-alias")
	require.NoError(t, os.Symlink(state.Record.Directory, projectAlias))
	throughLink := withDirectory(projectAlias)
	relativeProject := withDirectory("relative/project")
	goneProject := withDirectory(filepath.Join(physicalTempDir(t), "gone"))

	for _, tc := range []struct {
		name, dir, want string
	}{
		{name: "relative path", dir: relative, want: "is not an absolute path; start the project with highbay"},
		{name: "missing folder", dir: filepath.Join(root, "absent"), want: "no such file or directory"},
		{name: "folder other accounts can read", dir: shared, want: "must be private and owned by this account"},
		{name: "symbolic link to the state", dir: linked, want: "must be private and owned by this account"},
		{name: "folder reached through a linked root", dir: filepath.Join(alias, filepath.Base(state.Dir)), want: "is not its physical path " + state.Dir},
		{name: "folder never initialized", dir: uninitialized.Dir, want: "holds no project; start the project with highbay"},
		{name: "record of another project", dir: foreign, want: "does not belong to the project folder " + state.Record.Directory},
		{name: "invalid record", dir: corrupt, want: "invalid project record"},
		{name: "not the exact folder path", dir: state.Dir + string(filepath.Separator), want: "is not its physical path " + state.Dir},
		{name: "folder inside the project folder", dir: inside, want: "must lie outside the project folder " + state.Record.Directory},
		{name: "record names its project folder through a link", dir: throughLink, want: "which is not that folder's stored path " + state.Record.Directory},
		{name: "record names a relative project folder", dir: relativeProject, want: "invalid project record"},
		{name: "record names a project folder that is gone", dir: goneProject, want: "no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Open(tc.dir)
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// physicalTempDir returns a test-owned folder by its symlink-free path, because a
// temporary folder can be reached through a linked parent such as macOS's /var.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	return dir
}

// TestAgentCredentialReadsOnlyAPrivateCredential reads a registered agent's
// credential for `highbay stdio` and refuses missing, public or malformed files
// without returning their bytes.
func TestAgentCredentialReadsOnlyAPrivateCredential(t *testing.T) {
	state := initializedState(t, physicalTempDir(t), t.TempDir())
	const credential = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	require.NoError(t, os.MkdirAll(filepath.Dir(state.AgentFile("guide-1")), 0o700))

	_, err := state.AgentCredential("guide-1")
	assert.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, writePrivate(state.AgentFile("guide-1"), []byte(credential)))
	got, err := state.AgentCredential("guide-1")
	require.NoError(t, err)
	assert.Equal(t, credential, got)

	require.NoError(t, writePrivate(state.AgentFile("builder-1"), []byte("not-a-credential")))
	_, err = state.AgentCredential("builder-1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "not-a-credential")

	require.NoError(t, os.Chmod(state.AgentFile("guide-1"), 0o644))
	_, err = state.AgentCredential("guide-1")
	assert.ErrorIs(t, err, errNotPrivateFile)
}

// initializedState creates the project for directory under root as `highbay` does.
func initializedState(t *testing.T, root, directory string) *State {
	t.Helper()
	state, err := Discover(root, directory)
	require.NoError(t, err)
	lock, err := state.StartLock(context.Background())
	require.NoError(t, err)
	created, err := state.Initialize("uid:test")
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, lock.Close())
	return state
}

// writeStateCopy creates a private state folder at dir holding record as its project file.
func writeStateCopy(t *testing.T, dir string, record []byte) {
	t.Helper()
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "project.json"), record, 0o600))
}

// TestNewProjectAvoidsPortsOtherProjectsSaved keeps a new project off every port another
// project of this account saved, whether or not that project's server is running, so two
// projects never share an address. A free port the kernel offers is only a snapshot. A
// project that cannot open until its saved choice is repaired still keeps its port.
func TestNewProjectAvoidsPortsOtherProjectsSaved(t *testing.T) {
	for _, refused := range []string{"", choiceWithoutPermission, choiceWithDamagedPermission} {
		t.Run(fmt.Sprintf("other project's saved choice %s", refused), func(t *testing.T) {
			root := physicalTempDir(t)
			first := initializedState(t, root, t.TempDir())
			if refused != "" {
				saveGuideChoice(t, first, refused)
			}
			other := first.Record.Port + 1
			if other > 65535 {
				other = first.Record.Port - 1
			}
			second, err := Discover(root, t.TempDir())
			require.NoError(t, err)
			lock, err := second.StartLock(context.Background())
			require.NoError(t, err)
			offered := []int{first.Record.Port, other}
			calls := 0
			created, err := second.initialize("uid:test", func() (int, error) {
				port := offered[min(calls, len(offered)-1)]
				calls++
				return port, nil
			})
			require.NoError(t, err)
			require.NoError(t, lock.Close())
			assert.True(t, created)
			assert.Equal(t, other, second.Record.Port, "the port the first project saved is not taken again")
			assert.Equal(t, 2, calls)
		})
	}
}

// Saved Architect choices a project must refuse by role instead of reading
// as the project default, which starts the role unattended.
const (
	// choiceWithoutPermission has no permission at all.
	choiceWithoutPermission = `{"client":"codex","program":"/bin/codex","yolo":false}`
	// choiceWithDamagedPermission has a permission that does not decode.
	choiceWithDamagedPermission = `{"client":"codex","program":"/bin/codex","permission":{"type":"checks_on"}}`
	// choiceWithInvalidModel keeps prompts on for a client Highbay does not run.
	choiceWithInvalidModel = `{"client":"other","program":"/bin/other","permission":{"type":"checks_on","value":{}}}`
)

// saveGuideChoice replaces state's saved choices in project.json with one
// saved Architect choice, written as raw JSON.
func saveGuideChoice(t *testing.T, state *State, choice string) {
	t.Helper()
	saveRoleChoice(t, state, "guide", choice)
}

// saveRoleChoice replaces state's saved choices in project.json with one
// choice under the key role, written as raw JSON.
func saveRoleChoice(t *testing.T, state *State, role, choice string) {
	t.Helper()
	key, err := json.Marshal(role)
	require.NoError(t, err)
	rewriteRecord(t, state, func(record map[string]json.RawMessage) {
		record["saved_choices"] = json.RawMessage(`{` + string(key) + `:` + choice + `}`)
	})
}

// editSavedChoices makes a person's hand edit to the fields of each saved
// choice in project.json and leaves the rest of the record as it was.
func editSavedChoices(t *testing.T, state *State, edit func(map[string]map[string]json.RawMessage)) {
	t.Helper()
	rewriteRecord(t, state, func(record map[string]json.RawMessage) {
		var choices map[string]map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(record["saved_choices"], &choices))
		edit(choices)
		raw, err := json.Marshal(choices)
		require.NoError(t, err)
		record["saved_choices"] = raw
	})
}

// rewriteRecord changes the top-level fields of state's project.json.
func rewriteRecord(t *testing.T, state *State, change func(map[string]json.RawMessage)) {
	t.Helper()
	path := filepath.Join(state.Dir, "project.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var record map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &record))
	change(record)
	raw, err = json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// guideWithPrompts is the edit a refused permission names: permission
// prompts on in the Architect's entry, nothing else changed.
func guideWithPrompts(choices map[string]map[string]json.RawMessage) {
	choices["guide"]["permission"] = json.RawMessage(`{"type":"checks_on","value":{}}`)
}

// archtectRenamed is the edit a key that names no role asks for when no
// entry has the right key yet: the same entry moves to the Architect's key.
func archtectRenamed(choices map[string]map[string]json.RawMessage) {
	choices["guide"] = choices["archtect"]
	delete(choices, "archtect")
}

// TestBrokenStateNamesPathAndStep reports a state folder or record that discovery or the
// start lock cannot use with its path and a step the user can take. Discovery walks up
// through parent folders, so the path also says which project's state is broken. A
// folder this account cannot search hides the record inside it, so the folder, not the
// record, is named with its repair.
// TestProjectRecordIgnoresUnknownFields proves a project.json carrying a
// field a later build removed (the desktop launcher's window placement)
// still opens its project: the record is written only by the project
// server into its private state folder. Restoring DisallowUnknownFields
// in readJSON makes this fail.
func TestProjectRecordIgnoresUnknownFields(t *testing.T) {
	state := testState(t)
	path := filepath.Join(state.Dir, "project.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	withSpace := strings.Replace(string(raw), "{", `{"space":"space-1",`, 1)
	require.NotEqual(t, string(raw), withSpace)
	require.NoError(t, os.WriteFile(path, []byte(withSpace), 0o600))
	record, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
	require.NoError(t, err)
	assert.Equal(t, state.Record.ID, record.Record.ID)
}

func TestBrokenStateNamesPathAndStep(t *testing.T) {
	record := func(state *State) string { return filepath.Join(state.Dir, "project.json") }
	for _, tc := range []struct {
		name   string
		damage func(*testing.T, *State)
		want   func(*State) []string
		absent []string
		// keepsRecord asks that the refused open leave project.json unchanged.
		keepsRecord bool
		// repair is the hand edit the message names. After it, the project
		// opens with the Architect's model and permission prompts on.
		repair func(choices map[string]map[string]json.RawMessage)
	}{
		{
			name:   "record others can read",
			damage: func(t *testing.T, state *State) { require.NoError(t, os.Chmod(record(state), 0o644)) },
			want: func(state *State) []string {
				return []string{"Highbay project in " + state.Record.Directory, "chmod 600 " + record(state)}
			},
		},
		{
			name: "record that is not JSON",
			damage: func(t *testing.T, state *State) {
				require.NoError(t, os.WriteFile(record(state), []byte("{"), 0o600))
			},
			want: func(state *State) []string {
				return []string{
					"Highbay project in " + state.Record.Directory, record(state),
					"restore it from a backup and try again",
					"move the folder " + state.Dir, "start Highbay in " + state.Record.Directory + " again",
				}
			},
		},
		{
			name: "record with trailing data",
			damage: func(t *testing.T, state *State) {
				raw, err := os.ReadFile(record(state))
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(record(state), append(raw, []byte("{}")...), 0o600))
			},
			want: func(state *State) []string {
				return []string{"Highbay project in " + state.Record.Directory, record(state), "restore it from a backup"}
			},
		},
		{
			name: "invalid record",
			damage: func(t *testing.T, state *State) {
				require.NoError(t, os.WriteFile(record(state), []byte(`{"id":"short","directory":"/","owner":"","port":0,"agents":{}}`), 0o600))
			},
			want: func(state *State) []string {
				return []string{"Highbay project in " + state.Record.Directory, record(state), "restore it from a backup"}
			},
		},
		{
			name:   "record with a saved choice that has no permission",
			damage: func(t *testing.T, state *State) { saveGuideChoice(t, state, choiceWithoutPermission) },
			want: func(state *State) []string {
				return []string{
					"Highbay project in " + state.Record.Directory,
					`saved choice "guide" has no valid permission; in ` + record(state) +
						`, set "permission" in saved_choices."guide" to {"type":"checks_on","value":{}}, leaving the rest of the record as it is`,
					"the role keeps its model and starts with permission prompts on, and Models can change its permission once the project opens",
				}
			},
			absent: []string{"delete", "move the folder", "restore", "known-good"}, keepsRecord: true,
			repair: guideWithPrompts,
		},
		{
			name:   "record with a saved choice whose permission is damaged",
			damage: func(t *testing.T, state *State) { saveGuideChoice(t, state, choiceWithDamagedPermission) },
			want: func(state *State) []string {
				return []string{
					`saved choice "guide" has no valid permission; in ` + record(state) +
						`, set "permission" in saved_choices."guide" to {"type":"checks_on","value":{}}, leaving the rest of the record as it is`,
					"the role keeps its model and starts with permission prompts on, and Models can change its permission once the project opens",
				}
			},
			absent: []string{"delete", "move the folder", "restore", "known-good"}, keepsRecord: true,
			repair: guideWithPrompts,
		},
		{
			name:   "record with a saved choice whose model is invalid",
			damage: func(t *testing.T, state *State) { saveGuideChoice(t, state, choiceWithInvalidModel) },
			want: func(state *State) []string {
				return []string{
					`saved choice "guide" has no valid model; in ` + record(state) +
						`, copy saved_choices."guide" from a known-good copy of that file and set its "permission" to {"type":"checks_on","value":{}}, leaving the rest of the record as it is`,
					"the role starts with permission prompts on, and Models can change its permission once the project opens",
				}
			},
			absent: []string{"delete", "move the folder", "restore"}, keepsRecord: true,
		},
		{
			name: "record with a saved choice under a key that names no role",
			damage: func(t *testing.T, state *State) {
				saveRoleChoice(t, state, "archtect", `{"client":"codex","program":"/bin/codex","permission":{"type":"checks_on","value":{}}}`)
			},
			want: func(state *State) []string {
				return []string{
					`saved choice "archtect" names no Highbay role; in ` + record(state) +
						`, rename saved_choices."archtect" to the role key a known-good copy of that file uses for it, leaving the rest of the record as it is`,
					`If saved_choices already has an entry under that key, keep that entry as it is and remove saved_choices."archtect" instead`,
				}
			},
			absent: []string{"checks_on", "delete", "move the folder", "restore"}, keepsRecord: true,
			repair: archtectRenamed,
		},
		{
			name:   "folder others can open",
			damage: func(t *testing.T, state *State) { require.NoError(t, os.Chmod(state.Dir, 0o755)) },
			want:   func(state *State) []string { return []string{"chmod 700 " + state.Dir} },
		},
		{
			name:   "folder this account cannot open",
			damage: func(t *testing.T, state *State) { closeFolder(t, state.Dir, 0o000) },
			want:   func(state *State) []string { return []string{state.Dir, "chmod 700 " + state.Dir} },
			absent: []string{"chmod 600", "record of the Highbay project"},
		},
		{
			name:   "folder this account cannot search",
			damage: func(t *testing.T, state *State) { closeFolder(t, state.Dir, 0o600) },
			want:   func(state *State) []string { return []string{state.Dir, "chmod 700 " + state.Dir} },
			absent: []string{"chmod 600", "record of the Highbay project"},
		},
		{
			name:   "operator folder this account cannot open",
			damage: func(t *testing.T, state *State) { closeFolder(t, filepath.Dir(state.Dir), 0o000) },
			want: func(state *State) []string {
				return []string{"chmod 700 " + filepath.Dir(state.Dir)}
			},
			absent: []string{"chmod 600", "Highbay project in"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := physicalTempDir(t)
			project := physicalTempDir(t)
			state := initializedState(t, root, project)
			tc.damage(t, state)
			var saved []byte
			if tc.keepsRecord {
				var err error
				saved, err = os.ReadFile(record(state))
				require.NoError(t, err)
			}
			// Discovery from a folder inside the project reads the same record.
			inside := filepath.Join(project, "inside")
			require.NoError(t, os.Mkdir(inside, 0o755))
			found, err := Discover(root, inside)
			if err == nil {
				_, err = found.StartLock(context.Background())
			}
			require.Error(t, err)
			for _, want := range tc.want(state) {
				assert.Contains(t, err.Error(), want)
			}
			for _, absent := range tc.absent {
				assert.NotContains(t, err.Error(), absent)
			}
			if tc.keepsRecord {
				after, err := os.ReadFile(record(state))
				require.NoError(t, err)
				assert.True(t, bytes.Equal(saved, after), "the refused open leaves project.json as it was")
			}
			if tc.repair == nil {
				return
			}
			editSavedChoices(t, state, tc.repair)
			repaired, err := Discover(root, inside)
			require.NoError(t, err)
			lock, err := repaired.StartLock(context.Background())
			require.NoError(t, err)
			require.NoError(t, lock.Close())
			choice := repaired.Record.SavedChoices["guide"]
			assert.Len(t, repaired.Record.SavedChoices, 1)
			assert.Equal(t, "codex", choice.Client)
			assert.Equal(t, "/bin/codex", choice.Program)
			assert.Equal(t, genhighbay.RolePermissionKindChecksOn, choice.Permission.Kind())
		})
	}
}

// TestInitializeNamesClosedStateFolder reports a folder that this account cannot use
// when a new project is created, with that folder's repair: the state folder holds no
// record yet, so a step about the record would name a file that does not exist, and the
// operator folder must be listed to keep the new project off ports other projects saved.
func TestInitializeNamesClosedStateFolder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		folder func(*State) string
		mode   os.FileMode
	}{
		{name: "folder this account cannot open", folder: stateFolder, mode: 0o000},
		{name: "folder this account cannot search", folder: stateFolder, mode: 0o600},
		{name: "operator folder this account cannot list", folder: operatorFolder, mode: 0o300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := Discover(physicalTempDir(t), physicalTempDir(t))
			require.NoError(t, err)
			require.NoError(t, os.Mkdir(state.Dir, 0o700))
			closeFolder(t, tc.folder(state), tc.mode)
			_, err = state.Initialize("uid:test")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "chmod 700 "+tc.folder(state))
			assert.NotContains(t, err.Error(), "chmod 600")
			assert.NotContains(t, err.Error(), "record of the Highbay project")
		})
	}
}

// TestInspectProjectsAndTeamName verifies that InspectProjects returns valid
// projects alongside per-folder errors for non-private, unreadable, missing, or
// damaged records while skipping start.lock-only directories, and checks saved
// versus derived TeamName values.
func TestInspectProjectsAndTeamName(t *testing.T) {
	missingRoot := filepath.Join(physicalTempDir(t), "absent-operator")
	states, errs := InspectProjects(missingRoot)
	assert.Empty(t, states)
	assert.Empty(t, errs)

	root := physicalTempDir(t)
	projectDir := filepath.Join(physicalTempDir(t), "orders-service")
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	valid := initializedState(t, root, projectDir)
	assert.True(t, strings.HasPrefix(valid.TeamName(), "orders-service-"))
	valid.Record.Team = "custom-team"
	assert.Equal(t, "custom-team", valid.TeamName())

	// StartLock-only folder without project.json is skipped cleanly.
	uninit := filepath.Join(root, "project-0000000000000000000000000000000000000000000000000000000000000000")
	require.NoError(t, os.Mkdir(uninit, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(uninit, "start.lock"), nil, 0o600))

	// Folder with cards/ but missing project.json is reported.
	missingRecord := filepath.Join(root, "project-1111111111111111111111111111111111111111111111111111111111111111")
	require.NoError(t, os.MkdirAll(filepath.Join(missingRecord, "cards"), 0o700))

	// Folder with corrupt JSON in project.json is reported.
	corrupt := filepath.Join(root, "project-2222222222222222222222222222222222222222222222222222222222222222")
	require.NoError(t, os.Mkdir(corrupt, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(corrupt, "project.json"), []byte("{corrupt"), 0o600))

	// Folder whose project.json names a different directory than its hash is reported.
	mismatched := filepath.Join(root, "project-3333333333333333333333333333333333333333333333333333333333333333")
	require.NoError(t, os.Mkdir(mismatched, 0o700))
	rawValid, err := os.ReadFile(filepath.Join(valid.Dir, "project.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mismatched, "project.json"), rawValid, 0o600))

	states, errs = InspectProjects(root)
	require.Len(t, states, 1)
	assert.Equal(t, valid.Record.ID, states[0].Record.ID)
	require.Len(t, errs, 3)

	// Closed operator root reports its folder repair.
	closedRoot := physicalTempDir(t)
	closeFolder(t, closedRoot, 0o000)
	states, errs = InspectProjects(closedRoot)
	assert.Empty(t, states)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "chmod 700 "+closedRoot)
}

// stateFolder is the private state folder of state's project.
func stateFolder(state *State) string { return state.Dir }

// operatorFolder is the folder that holds the state folders of every project.
func operatorFolder(state *State) string { return filepath.Dir(state.Dir) }

// closeFolder gives dir mode for the rest of the test and restores 0700 when the test
// ends, so the test's temporary folders can still be removed. The superuser can open
// any folder, so the test is skipped when it runs as that account.
func closeFolder(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the superuser can open folders of any mode")
	}
	require.NoError(t, os.Chmod(dir, mode))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, 0o700)) })
}
