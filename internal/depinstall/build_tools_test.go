// These tests exercise the installer without Internet access or system tools.
package depinstall

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMissingBuildToolConsent verifies neither a background request nor a
// declined prompt can install a build tool.
func TestMissingBuildToolConsent(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "tools")
		_, err := ResolveBuildTools(t.Context(), dir, Protobuf, Options{
			Input: strings.NewReader("n\n"), Output: io.Discard, Interactive: interactive,
		})
		require.ErrorContains(t, err, "highbay up -protobuf -yes")
		assert.NoDirExists(t, dir)
	}
}

// TestBuildToolPublication verifies that an unverified archive cannot publish
// and two installs of a valid release converge on one complete directory.
func TestBuildToolPublication(t *testing.T) {
	archive := makeArchive(t, "temporal", "test fixture")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(archive); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	releases := []buildRelease{{url: server.URL, checksum: strings.Repeat("0", 64), member: "temporal", filename: "temporal"}}
	const name, entry = "temporal-test", "bin/temporal"
	_, err := publishBuildTool(t.Context(), dir, name, entry, Temporal, releases, server.Client())
	require.ErrorContains(t, err, "SHA-256")
	assert.NoDirExists(t, filepath.Join(dir, name))

	releases[0].checksum = fmt.Sprintf("%x", sha256.Sum256(archive))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			path, err := publishBuildTool(ctx, dir, name, entry, Temporal, releases, server.Client())
			if err == nil && path != filepath.Join(dir, name, entry) {
				err = fmt.Errorf("published unexpected executable path %q", path)
			}
			results <- err
		}()
	}
	for range 2 {
		select {
		case err := <-results:
			require.NoError(t, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, name, entries[0].Name())
}

// TestUnpackProtocRefusesUnsafeMembers exercises the decoder's own boundary.
func TestUnpackProtocRefusesUnsafeMembers(t *testing.T) {
	for _, tc := range []struct {
		name, member string
		mode         os.FileMode
		oversized    bool
	}{
		{name: "traversal", member: "include/google/protobuf/../../../outside.proto", mode: 0o644},
		{name: "link", member: "include/google/protobuf/timestamp.proto", mode: os.ModeSymlink | 0o777},
		{name: "oversized", member: "include/google/protobuf/timestamp.proto", mode: 0o644, oversized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var content bytes.Buffer
			writer := zip.NewWriter(&content)
			header := &zip.FileHeader{Name: tc.member, Method: zip.Store}
			header.SetMode(tc.mode)
			if tc.oversized {
				header.UncompressedSize64 = maxBinary + 1
			}
			_, err := writer.CreateRaw(header)
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			archive := filepath.Join(t.TempDir(), "protoc.zip")
			require.NoError(t, os.WriteFile(archive, content.Bytes(), 0o600))
			require.ErrorContains(t, unpackProtoc(t.TempDir(), archive), "invalid protoc archive member")
		})
	}
}

// TestInstalledTemporalMustBeAnExecutableFile rejects a redirected install.
func TestInstalledTemporalMustBeAnExecutableFile(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o700))
	exe := filepath.Join(bin, "temporal")
	require.NoError(t, os.WriteFile(exe, []byte("test"), 0o600))
	_, err := checkedBuildTool(dir, Temporal, exe)
	require.ErrorContains(t, err, "invalid installed build tool")
	require.NoError(t, os.Remove(exe))
	require.NoError(t, os.Symlink("/bin/sh", exe))
	_, err = checkedBuildTool(dir, Temporal, exe)
	require.ErrorContains(t, err, "invalid installed build tool")
}

// TestResolveRedis selects a supported native server, allowing Valkey if a
// different Redis version is also installed.
func TestResolveRedis(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	_, err := resolveRedis(t.Context())
	require.ErrorIs(t, err, ErrRedisUnavailable)
	redis := filepath.Join(dir, "redis-server")
	valkey := filepath.Join(dir, "valkey-server")
	require.NoError(t, os.WriteFile(redis, []byte("#!/bin/sh\nprintf 'Redis server v=6.2.0\\n'\n"), 0o700))
	_, err = resolveRedis(t.Context())
	require.ErrorContains(t, err, "version must be 7 or later")
	require.NoError(t, os.WriteFile(valkey, []byte("#!/bin/sh\nprintf 'Valkey server v=7.2.0\\n'\n"), 0o700))
	got, err := resolveRedis(t.Context())
	require.NoError(t, err)
	assert.Equal(t, valkey, got)
	require.NoError(t, os.WriteFile(redis, []byte("#!/bin/sh\nprintf 'Redis server v=8.2.0\\n'\n"), 0o700))
	got, err = resolveRedis(t.Context())
	require.NoError(t, err)
	assert.Equal(t, redis, got)
}
