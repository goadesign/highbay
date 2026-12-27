// This file tests where the Architect's attach is committed when a state
// write fails partway.
package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestArchitectAttachIsCommittedWhenItsProgramIsSaved follows the
// Architect's attach through a failure of each kind of state write it makes.
// The attach is committed when its program is saved in
// managed-agent-sessions.json. A failure before that save, or a save that
// left the file as it was, attaches nothing: the answer is a refusal, memory
// matches the files, and the session's next attach after the repair
// completes. A save that replaced the file but could not sync the folder
// attached the program: the answer is a success, and the attach span records
// the sync failure.
//
// It is not parallel: it records spans through the global tracer provider.
func TestArchitectAttachIsCommittedWhenItsProgramIsSaved(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	state := testState(t)
	// failSync makes syncing the state folder fail after a file in it was
	// replaced. Other folders, such as the agents folder that holds
	// credentials, still sync.
	var failSync atomic.Bool
	state.syncFolder = func(dir string) error {
		if failSync.Load() && dir == state.Dir {
			return errors.New("input/output error")
		}
		return syncDirectory(dir)
	}
	fakes, dependencies := fixtureTeam(context.Background())
	server, err := NewServer(state, func() {}, dependencies)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	server.now = fakes.core.now
	attach := func(program string) (*genproject.AttachGuideResult, error) {
		return server.AttachGuide(teamContext(state), &genproject.AttachGuidePayload{ProgramID: program})
	}
	sessionsFile := filepath.Join(state.Dir, managedSessionsName)
	recordFile := filepath.Join(state.Dir, "project.json")
	// attached returns the program the sessions file and memory attach as handle.
	attached := func(handle string) (saved, held string) {
		t.Helper()
		var sessions map[string]managedAgentSession
		require.NoError(t, readJSON(sessionsFile, &sessions))
		state.mu.Lock()
		defer state.mu.Unlock()
		return sessions[handle].Program, state.sessions[handle].Program
	}
	first, second, third := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)

	// The first attach registers the Architect. Its record replaced
	// project.json, but the folder did not sync: the attach stopped before
	// the program was saved, so it is refused. Memory and the credential
	// keep the agent that project.json already names.
	failSync.Store(true)
	_, err = attach(first)
	failSync.Store(false)
	assert.Equal(t, "team_unavailable", errorName(err))
	saved, err := Discover(filepath.Dir(state.Dir), state.Record.Directory)
	require.NoError(t, err)
	handle, found := guideHandle(saved.Record)
	require.True(t, found, "the saved record names the Architect")
	state.mu.Lock()
	assert.Equal(t, saved.Record.Agents, state.Record.Agents, "memory matches the saved record")
	state.mu.Unlock()
	_, err = saved.AgentCredential(handle)
	require.NoError(t, err, "the agent the saved record names keeps its credential")
	// After the repair, the same session's next attach completes.
	result, err := attach(first)
	require.NoError(t, err)
	assert.Equal(t, handle, result.Handle)
	savedProgram, heldProgram := attached(handle)
	assert.Equal(t, first, savedProgram)
	assert.Equal(t, first, heldProgram)

	// A new program whose save cannot replace the sessions file attaches
	// nothing. The prior program stays attached and the pane keeps its labels.
	kept := hc.Terminal{
		Address: "kept", State: hc.StateLive, PID: 42, Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
		Labels: map[string]string{
			labelProject: state.Record.ID, labelRole: "guide", labelManaged: "true", "user.workspace": "planning",
		},
	}
	fakes.core.add(kept)
	sessions, err := os.ReadFile(sessionsFile)
	require.NoError(t, err)
	require.NoError(t, os.Remove(sessionsFile))
	require.NoError(t, os.Mkdir(sessionsFile, 0o700))
	_, err = attach(second)
	assert.Equal(t, "team_unavailable", errorName(err))
	remaining, found := fakes.core.record(kept.Address)
	require.True(t, found)
	assert.Equal(t, kept, remaining)
	state.mu.Lock()
	assert.Equal(t, first, state.sessions[handle].Program, "a save that replaced nothing attaches nothing")
	state.mu.Unlock()
	require.NoError(t, os.Remove(sessionsFile))
	require.NoError(t, os.WriteFile(sessionsFile, sessions, 0o600))
	_, err = attach(second)
	require.NoError(t, err)
	remaining, found = fakes.core.record(kept.Address)
	require.True(t, found)
	assert.Equal(t, map[string]string{"user.workspace": "planning"}, remaining.Labels)
	savedProgram, heldProgram = attached(handle)
	assert.Equal(t, second, savedProgram)
	assert.Equal(t, second, heldProgram)

	// A new program whose save replaced the sessions file but could not sync
	// the folder is attached: every reader already sees it, so the answer is
	// a success and never a refusal the session could follow by attaching
	// again. The save of the program is the only write the attach makes.
	record, err := os.ReadFile(recordFile)
	require.NoError(t, err)
	recorder.Reset()
	failSync.Store(true)
	_, err = attach(third)
	failSync.Store(false)
	require.NoError(t, err, "a program every reader already sees attached is never refused")
	savedProgram, heldProgram = attached(handle)
	assert.Equal(t, third, savedProgram)
	assert.Equal(t, third, heldProgram, "memory matches the replaced file")
	unchanged, err := os.ReadFile(recordFile)
	require.NoError(t, err)
	assert.Equal(t, record, unchanged, "the program's save is the attach's only write")
	var attachSpans []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "highbay.project.attach_guide" {
			attachSpans = append(attachSpans, span)
		}
	}
	require.Len(t, attachSpans, 1)
	assert.Equal(t, codes.Error, attachSpans[0].Status().Code, "the attach records the sync failure")
	var recorded []string
	for _, event := range attachSpans[0].Events() {
		for _, attribute := range event.Attributes {
			if attribute.Key == "exception.message" {
				recorded = append(recorded, attribute.Value.AsString())
			}
		}
	}
	assert.Equal(t, []string{"the file was replaced but its folder could not be synced: input/output error"}, recorded)
}

// guideHandle returns the handle of the guide record registers.
func guideHandle(record Record) (string, bool) {
	for handle, agent := range record.Agents {
		if agent.Role == "guide" {
			return handle, true
		}
	}
	return "", false
}
