// This file preserves the v0.4.0 generation record when explicit CLI
// generation replaces it. The archive is never consulted for ownership.
package genpublish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Publish writes the upgraded gen tree. It checks the older record under the
// normal publication lock and keeps its exact bytes in the same exchange.
func (upgrade ManifestUpgrade) Publish(
	ctx context.Context, root *os.Root, generated map[string][]byte,
) (Result, error) {
	return publish(ctx, root, generated, &upgrade)
}

// manifestBytes checks that no other publication changed the input to
// generation. It also checks the old tree after the exchange before cleanup.
func (upgrade ManifestUpgrade) manifestBytes(root *os.Root) ([]byte, error) {
	data, err := readSideFile(root, ManifestPath, maxManifestBytes+1)
	if err != nil {
		return nil, err
	}
	if sha256.Sum256(data) != upgrade.fingerprint {
		return nil, fmt.Errorf("%s changed during generation; run highbay gen again", ManifestPath)
	}
	return data, nil
}

// checkArchive refuses to discard an archive name already used for something
// else. Identical bytes are safe when retrying or upgrading a restored tree.
func checkArchive(root *os.Root, manifest []byte) (bool, error) {
	data, err := readSideFile(root, LegacyManifestArchivePath, maxManifestBytes+1)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read manifest archive %s: %w", LegacyManifestArchivePath, err)
	}
	if !bytes.Equal(manifest, data) {
		return false, fmt.Errorf("manifest archive %s has different contents; move it aside before running highbay gen again", LegacyManifestArchivePath)
	}
	return true, nil
}

// stageArchive adds the backup to the staged tree only. A failed exchange or
// validation leaves the published gen directory and its original file intact.
func (upgrade ManifestUpgrade) stageArchive(root *os.Root, stage *genStage) error {
	if _, err := root.Lstat(PendingManifestPath); err == nil {
		return fmt.Errorf("cannot upgrade %s while %s records an unfinished publication; finish generation with the earlier Highbay first", ManifestPath, PendingManifestPath)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	manifest, err := upgrade.manifestBytes(root)
	if err != nil {
		return err
	}
	if _, err := checkArchive(root, manifest); err != nil {
		return err
	}
	if present, err := checkArchive(stage.dir, manifest); present || err != nil {
		return err
	}
	return writeSynced(stage.dir, LegacyManifestArchivePath, manifest, 0o644)
}
