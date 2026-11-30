// This file collects mocks using the compiler's staged module, where Go can
// resolve the authored external clients and their SDK types accurately.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"

	"github.com/goadesign/highbay/internal/importguard"
)

// collectExternalMocks uses the exact generated package inventory. New client
// scaffolds are staged into the temporary module before the shared mock
// renderer checks their types. No writes reach the user's working tree here.
func collectExternalMocks(ctx context.Context, output programOutput, sources map[string][]byte) (retErr error) {
	rawInventory, present := sources[importguard.InventoryPath]
	if !present {
		return nil
	}
	inventory, err := importguard.ParseInventory(rawInventory)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(output.targetDir)
	if err != nil {
		return fmt.Errorf("open staged target for external mocks: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	for key, service := range inventory {
		for _, external := range service.ExternalClients {
			dir := path.Join("services", key, "clients", external)
			name := path.Join(dir, "client.go")
			source, scaffolded := sources[name]
			if !scaffolded {
				continue
			}
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
			file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
			_, writeErr := file.Write(source)
			if err := errors.Join(writeErr, file.Close()); err != nil {
				return fmt.Errorf("stage external client %s: %w", name, err)
			}
		}
	}
	mocks, err := importguard.ExternalMocks(ctx, output.targetDir, output.moduleEnv, inventory)
	if err != nil {
		return err
	}
	maps.Copy(sources, mocks)
	return nil
}
