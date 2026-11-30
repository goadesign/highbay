// This file decodes the package ownership recorded by Studio generation. A
// caller can use the exact bytes from the agreed build base to check a slice.
package importguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io"
	"io/fs"
	"slices"
	"strings"
)

type (
	// Inventory names the packages permitted by the generated contracts. Its
	// keys are the service directory names declared by the system design.
	Inventory map[string]Service

	// Service identifies the generated imports and dedicated clients owned by
	// one service. Only paths named by generation are admitted.
	Service struct {
		// ServicePackage is the service-owned generation root, such as gen/intake.
		ServicePackage string `json:"service_package"`
		// Generated contains exact shared-type packages used by the service.
		Generated []string `json:"generated"`
		// Clients contains package names directly beneath services/<key>/clients.
		Clients []string `json:"clients"`
		// ExternalClients identifies the clients with builder-owned interfaces.
		ExternalClients []string `json:"external_clients,omitempty"`
	}
)

// InventoryPath is the build-base file that records exact generated ownership.
const InventoryPath = "gen/highbay_imports.json"

// ParseInventory decodes and validates the generated build-base inventory.
// It returns an error for missing or invalid ownership data so the caller
// cannot accept a service check using an incomplete contract.
func ParseInventory(data []byte) (Inventory, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	start, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	if start != json.Delim('{') {
		return nil, fmt.Errorf("%s must contain one package inventory object", InventoryPath)
	}
	inventory := make(Inventory)
	for decoder.More() {
		member, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
		}
		name := member.(string)
		if _, duplicate := inventory[name]; duplicate {
			return nil, fmt.Errorf("%s repeats service %q", InventoryPath, name)
		}
		var svc Service
		if err := decoder.Decode(&svc); err != nil {
			return nil, fmt.Errorf("read %s service %q: %w", InventoryPath, name, err)
		}
		if name == "." || !fs.ValidPath(name) || strings.Contains(name, "/") ||
			svc.Generated == nil || svc.Clients == nil {
			return nil, fmt.Errorf("%s has invalid package ownership for service %q", InventoryPath, name)
		}
		owner, ok := strings.CutPrefix(svc.ServicePackage, "gen/")
		if !ok || owner == "." || !fs.ValidPath(owner) || strings.Contains(owner, "/") {
			return nil, fmt.Errorf("%s has invalid generated service package %q for service %q", InventoryPath, svc.ServicePackage, name)
		}
		for _, path := range svc.Generated {
			if !fs.ValidPath(path) || (path != "gen" && !strings.HasPrefix(path, "gen/")) {
				return nil, fmt.Errorf("%s has invalid generated import %q for service %q", InventoryPath, path, name)
			}
		}
		for _, name := range svc.Clients {
			if name == "_" || !token.IsIdentifier(name) {
				return nil, fmt.Errorf("%s has invalid client package %q", InventoryPath, name)
			}
		}
		for _, client := range svc.ExternalClients {
			if !slices.Contains(svc.Clients, client) {
				return nil, fmt.Errorf("%s names undeclared external client package %q", InventoryPath, client)
			}
		}
		inventory[name] = svc
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	if !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		return nil, fmt.Errorf("%s must contain one package inventory object", InventoryPath)
	}
	return inventory, nil
}
