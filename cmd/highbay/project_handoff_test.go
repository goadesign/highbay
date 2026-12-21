// These tests cover the handoff of memory-only server state to the process
// that replaces a project server.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/modelsettings"
	"github.com/goadesign/highbay/internal/project"
)

// fixtureHandoff returns fixtureMemory encoded for the next server, and its
// model state.
func fixtureHandoff(t *testing.T) (serverHandoff, controlplane.ModelState) {
	t.Helper()
	memory := fixtureMemory(t)
	return newServerHandoff(memory), memory.Model
}

// fixtureMemory returns a server's memory with two sessions, the settings of
// both providers and a direct model choice.
func fixtureMemory(t *testing.T) project.Handoff {
	t.Helper()
	anthropic, err := modelsettings.New("anthropic", map[string]string{
		"ANTHROPIC_API_KEY": "sentinel-handoff-key", "ANTHROPIC_BASE_URL": "https://gateway.invalid/sentinel-handoff-path/",
	})
	require.NoError(t, err)
	openai, err := modelsettings.New("openai", map[string]string{"OPENAI_API_KEY": "sentinel-handoff-openai"})
	require.NoError(t, err)
	model := controlplane.ModelState{
		Settings:   []modelsettings.Settings{anthropic, openai},
		Connection: genhighbay.NewModelEndpointDirect(&genhighbay.ModelDirect{Provider: "openai", ModelName: "gpt-5.4-mini"}),
	}
	sessions := map[string]string{
		strings.Repeat("a", 64): "user-" + strings.Repeat("b", 64),
		strings.Repeat("c", 64): "user-" + strings.Repeat("d", 64),
	}
	return project.Handoff{Sessions: sessions, Model: model}
}

// assertModelState compares two model states by what they hold. The
// settings keep their values behind functions, which do not compare.
func assertModelState(t *testing.T, want, got controlplane.ModelState) {
	t.Helper()
	describe := func(state controlplane.ModelState) (map[string][]string, genhighbay.ModelEndpoint) {
		settings := map[string][]string{}
		for _, held := range state.Settings {
			settings[held.Provider()] = held.Environ()
		}
		return settings, state.Connection
	}
	wantSettings, wantConnection := describe(want)
	gotSettings, gotConnection := describe(got)
	assert.Equal(t, wantSettings, gotSettings)
	assert.Equal(t, wantConnection, gotConnection)
	assert.Len(t, got.Settings, len(want.Settings))
}

// takeOffered reads back, in this process, a handoff held in read. The
// reader owns the descriptor it is given, so it gets a duplicate and read
// is closed: one descriptor never has two owners in this process.
func takeOffered(t *testing.T, read *os.File) (serverHandoff, bool, error) {
	t.Helper()
	nameDescriptor(t, read)
	handoff, found, err := takeServerHandoff()
	_, declared := os.LookupEnv(handoffVariable)
	assert.False(t, declared, "the variable is removed whatever the outcome, so no program started later sees it")
	return handoff, found, err
}

// TestServerHandoffRoundTrip checks that what one server offers the next one
// reads: the sessions, each provider's settings and the model choice, and
// that a server with nothing in memory hands over nothing.
func TestServerHandoffRoundTrip(t *testing.T) {
	t.Run("sessions, settings and a model choice", func(t *testing.T) {
		offered, model := fixtureHandoff(t)
		read, err := offered.offer()
		require.NoError(t, err)
		taken, found, err := takeOffered(t, read)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, offered.Sessions, taken.Sessions)
		state, err := taken.modelState()
		require.NoError(t, err)
		assertModelState(t, model, state)
	})

	t.Run("nothing in memory", func(t *testing.T) {
		none := genhighbay.NewModelEndpointNone(&genhighbay.ModelNone{})
		offered := newServerHandoff(project.Handoff{Model: controlplane.ModelState{Connection: none}})
		read, err := offered.offer()
		require.NoError(t, err)
		taken, found, err := takeOffered(t, read)
		require.NoError(t, err)
		require.True(t, found)
		assert.Empty(t, taken.Sessions)
		state, err := taken.modelState()
		require.NoError(t, err)
		assert.Equal(t, controlplane.ModelState{}, state, "no choice is handed over as none, which a new control plane starts with")
	})

	t.Run("more sessions than v0.4.0 could hand over", func(t *testing.T) {
		sessions := manySessions(20000)
		read, err := newServerHandoff(project.Handoff{Sessions: sessions}).offer()
		require.NoError(t, err)
		taken, found, err := takeOffered(t, read)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, sessions, taken.Sessions, "a handoff larger than handoffPipeLimit arrives whole")
	})

	t.Run("a handoff v0.4.0 left in a pipe", func(t *testing.T) {
		offered, model := fixtureHandoff(t)
		raw, err := json.Marshal(offered)
		require.NoError(t, err)
		nameDescriptor(t, closedPipe(t, string(raw)))
		taken, found, err := takeServerHandoff()
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, offered.Sessions, taken.Sessions)
		state, err := taken.modelState()
		require.NoError(t, err)
		assertModelState(t, model, state)
	})

	t.Run("an ordinary start", func(t *testing.T) {
		require.NoError(t, os.Unsetenv(handoffVariable))
		_, found, err := takeServerHandoff()
		require.NoError(t, err)
		assert.False(t, found)
	})
}

// TestServerHandoffRefusals checks every handoff the next server refuses,
// that it refuses a descriptor it cannot prove finished before reading it,
// and that no refusal quotes what the handoff held.
func TestServerHandoffRefusals(t *testing.T) {
	// offerRaw holds raw as a server holds its handoff and names it in the
	// environment.
	offerRaw := func(t *testing.T, raw string) {
		t.Helper()
		held, err := holdHandoff([]byte(raw))
		require.NoError(t, err)
		nameDescriptor(t, held)
	}
	for _, test := range []struct {
		name  string
		offer func(*testing.T)
		want  string
	}{
		{name: "a name that is not a number", offer: func(t *testing.T) { t.Setenv(handoffVariable, "three") }, want: "does not name an inherited descriptor"},
		{name: "a standard stream", offer: func(t *testing.T) { t.Setenv(handoffVariable, "0") }, want: "does not name an inherited descriptor"},
		{name: "a descriptor that is not open", offer: func(t *testing.T) { t.Setenv(handoffVariable, "1000000") }, want: "read the server handoff"},
		{name: "not JSON", offer: func(t *testing.T) { offerRaw(t, "sentinel-handoff-key") }, want: "is not valid"},
		{name: "an unknown field", offer: func(t *testing.T) {
			offerRaw(t, `{"sessions":{},"model_settings":{},"herdr_env":["sentinel-handoff-key"]}`)
		}, want: "is not valid"},
		{name: "a second value", offer: func(t *testing.T) { offerRaw(t, `{"sessions":{},"model_settings":{}} {}`) }, want: "trailing data"},
		{name: "a pipe its writer still holds open", offer: func(t *testing.T) {
			read, write, err := os.Pipe()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, write.Close()) })
			_, err = write.WriteString(`{"sessions":{},"model_settings":{}}`)
			require.NoError(t, err)
			nameDescriptor(t, read)
		}, want: "writer had not finished it"},
		{name: "an ordinary file", offer: func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "handoff")
			require.NoError(t, os.WriteFile(path, []byte(`{"sessions":{},"model_settings":{}}`), 0o600))
			file, err := os.Open(path)
			require.NoError(t, err)
			nameDescriptor(t, file)
		}, want: ordinaryFileRefusal},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.offer(t)
			_, found, err := takeServerHandoff()
			require.ErrorContains(t, err, test.want)
			assert.False(t, found)
			assert.NotContains(t, err.Error(), "sentinel")
			_, declared := os.LookupEnv(handoffVariable)
			assert.False(t, declared)
		})
	}

	for _, test := range []struct {
		name    string
		handoff serverHandoff
		want    string
	}{
		{
			name:    "settings of an unknown provider",
			handoff: serverHandoff{ModelSettings: map[string]map[string]string{"other": {"OTHER_API_KEY": "sentinel-handoff-key"}}},
			want:    "unknown model provider",
		},
		{
			name:    "settings a hand-over would refuse",
			handoff: serverHandoff{ModelSettings: map[string]map[string]string{"anthropic": {"ANTHROPIC_BASE_URL": "sentinel-handoff-key"}}},
			want:    "anthropic settings are not valid",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.handoff.modelState()
			require.ErrorContains(t, err, test.want)
			assert.NotContains(t, err.Error(), "sentinel")
		})
	}
}

// nameDescriptor names, in the environment, a duplicate of file's
// descriptor, as an exec passes it on, and closes file: the next server owns
// the descriptor it is given, and one descriptor never has two owners in
// this process.
func nameDescriptor(t *testing.T, file *os.File) {
	t.Helper()
	inherited, err := unix.Dup(int(file.Fd()))
	require.NoError(t, err)
	require.NoError(t, file.Close())
	t.Setenv(handoffVariable, strconv.Itoa(inherited))
}

// closedPipe returns the read end of a pipe that holds raw and whose writer
// closed it, as v0.4.0 hands its handoff over. raw fits in the pipe.
func closedPipe(t *testing.T, raw string) *os.File {
	t.Helper()
	read, write, err := os.Pipe()
	require.NoError(t, err)
	_, err = write.WriteString(raw)
	require.NoError(t, err)
	require.NoError(t, write.Close())
	return read
}

// manySessions returns count sessions with distinct credentials and ids, as
// a server issues them.
func manySessions(count int) map[string]string {
	sessions := make(map[string]string, count)
	for i := range count {
		suffix := strconv.FormatInt(int64(i+0x10000000), 16)
		sessions[strings.Repeat("a", 56)+suffix] = "user-" + strings.Repeat("b", 56) + suffix
	}
	return sessions
}
