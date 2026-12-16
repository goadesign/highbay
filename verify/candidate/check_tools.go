// This file prepares source-free Docker containers for Linux test tools.
package candidate

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// CheckToolsWork holds the names and private scratch directory of a single
// operation's source-free tool preparation. The caller owns both containers.
type CheckToolsWork struct {
	// Name is the caller-owned container name recorded before create.
	Name string
	// Operation labels the containers for the caller's recovery scan.
	Operation string
	// Directory is a private host folder for the provider's index and archives.
	Directory string
	// User is the host uid:gid that owns Directory and its downloaded files.
	User string
}

const (
	// checkToolsLabel binds a local prepared image to its base and inputs.
	checkToolsLabel = "highbay.check.tools"
	// checkToolsHashesLabel contains the archive filenames and verified hashes.
	checkToolsHashesLabel = "highbay.check.packages"
	// installCheckTools applies only the verified files in provider scratch.
	installCheckTools = `
set -eu
cd /work/archives
sha256sum -c SHA256SUMS
PATH=/usr/sbin:/usr/bin:/sbin:/bin dpkg -i ./*.deb
sha256sum -c /work/go.sha256
while IFS= read -r tool; do
    command -v "$tool" >/dev/null
done < /work/missing
`
)

// downloadCheckTools is Highbay's signed-package resolver. The caller gives it
// command names and a scratch volume, never project source or credentials.
//
//go:embed check_tools_download.sh
var downloadCheckTools string

// CheckToolsIdentity derives the local reference shared by checks requiring
// these sorted commands on this exact local copy of the pinned Go image.
func (e *Engine) CheckToolsIdentity(ctx context.Context, commands []string) (string, error) {
	var base bytes.Buffer
	if err := e.docker(ctx, &base, io.Discard, "image", "inspect", "--format", "{{.Id}}", CheckImage); err != nil {
		return "", fmt.Errorf("identify the pinned Go check image: %w", err)
	}
	id := strings.TrimSpace(base.String())
	if !validImageID(id) {
		return "", errors.New("Docker did not identify the pinned Go check image")
	}
	key := sha256.Sum256([]byte(strings.Join([]string{id, strings.Join(commands, "\n"), downloadCheckTools, installCheckTools}, "\x00")))
	return "highbay-check-tools:" + hex.EncodeToString(key[:]), nil
}

// FindCheckTools returns the exact existing local image for this identity. A
// missing image leaves preparation to the caller. A differently labeled image
// never qualifies for reuse.
func (e *Engine) FindCheckTools(ctx context.Context, identity string) (string, []byte) {
	var result bytes.Buffer
	format := `{{.Id}} {{index .Config.Labels "highbay.check.tools"}} {{index .Config.Labels "highbay.check.packages"}}`
	if err := e.docker(ctx, &result, io.Discard, "image", "inspect", "--format", format, identity); err != nil {
		return "", nil
	}
	fields := strings.Fields(result.String())
	if len(fields) != 3 || fields[1] != identity || !validImageID(fields[0]) {
		return "", nil
	}
	hashes, err := base64.RawStdEncoding.DecodeString(fields[2])
	if err != nil || len(hashes) == 0 {
		return "", nil
	}
	return fields[0], hashes
}

// CreateCheckToolsDownload creates an owned read-only resolver on the pinned
// Go image. Its only bind is operation scratch for authenticated artifacts.
func (e *Engine) CreateCheckToolsDownload(
	ctx context.Context, work CheckToolsWork, commands []string,
) error {
	args := []string{"--network", "bridge", "--user", work.User, "--read-only", "--cap-drop", "ALL", "--tmpfs", "/tmp"}
	return e.createCheckToolsProcess(ctx, work, args, false, downloadCheckTools, commands)
}

// CreateCheckToolsAssembly installs the verified delta offline into a fresh
// container based on the pinned Go image. It does not consume project data.
func (e *Engine) CreateCheckToolsAssembly(ctx context.Context, work CheckToolsWork) error {
	return e.createCheckToolsProcess(ctx, work, []string{"--network", "none", "--user", "0:0"}, true, installCheckTools, nil)
}

// CommitCheckTools records a completed offline assembly by immutable image
// ID and labels the local reference so other checks can reuse it.
func (e *Engine) CommitCheckTools(ctx context.Context, name, identity string, hashes []byte) (string, error) {
	var result, stderr bytes.Buffer
	label := "LABEL " + checkToolsLabel + "=" + identity
	manifest := "LABEL " + checkToolsHashesLabel + "=" + base64.RawStdEncoding.EncodeToString(hashes)
	if err := e.docker(ctx, &result, &stderr, "commit", "--change", label, "--change", manifest, name, identity); err != nil {
		return "", fmt.Errorf("record the prepared check tools: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	id := strings.TrimSpace(result.String())
	if !validImageID(id) {
		return "", errors.New("Docker did not identify the prepared check tools image")
	}
	return id, nil
}

// createCheckToolsProcess applies one fixed provider recipe to the pinned
// Go image with a private scratch mount and a server-owned container name.
func (e *Engine) createCheckToolsProcess(
	ctx context.Context, work CheckToolsWork, phase []string, readOnly bool, script string, inputs []string,
) error {
	bind, err := mountOption(Mount{Source: work.Directory, Target: "/work", ReadOnly: readOnly})
	if err != nil {
		return err
	}
	args := []string{
		"create", "--name", work.Name, "--label", checkLabel + "=" + work.Operation,
		"--security-opt", "no-new-privileges", "--pids-limit", pidsLimit, "--log-driver", "none",
		"--entrypoint", "/bin/bash", "--mount", bind,
		"--env", "PATH=/usr/local/go/bin:/usr/bin:/bin", "--env", "LC_ALL=C",
	}
	args = append(args, phase...)
	args = append(args, CheckImage, "-eo", "pipefail", "-c", script, "highbay-check-tools")
	return e.create(ctx, work.Name, append(args, inputs...), nil)
}

// validImageID accepts Docker's immutable SHA-256 image identifier.
func validImageID(id string) bool {
	value, ok := strings.CutPrefix(id, "sha256:")
	if !ok || len(value) != hex.EncodedLen(sha256.Size) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
