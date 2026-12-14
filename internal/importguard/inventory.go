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
	"maps"
	"path"
	"slices"
	"strings"
)

type (
	// Inventory names the packages permitted by the generated contracts. Its
	// keys are the service directory names declared by the system design.
	Inventory map[string]Service

	// Composition identifies who owns the entrypoint of a service.
	Composition string

	// ServiceLocation records the implementation directory and its command
	// package relative to the project module.
	ServiceLocation struct {
		Composition    Composition `json:"composition"`
		Implementation string      `json:"implementation_dir"`
		Command        string      `json:"command_dir,omitempty"`
	}

	// Service identifies the generated imports and dedicated clients owned by
	// one service. Only paths named by generation are admitted.
	Service struct {
		ServiceLocation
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

const (
	// InventoryPath is the build-base file that records exact generated ownership.
	InventoryPath = "gen/highbay_imports.json"

	// HighbayComposition generates the service command.
	HighbayComposition Composition = "highbay"
	// ProjectComposition uses the project's existing service command.
	ProjectComposition Composition = "project"
	// ProjectServiceWithoutCommand has a known implementation and no matching command.
	ProjectServiceWithoutCommand Composition = "project_without_command"
)

// ErrServiceLocationsMissing marks an older base that must be regenerated
// from its saved inputs before a Builder can use it.
var ErrServiceLocationsMissing = errors.New("the build base predates recorded service locations")

// HighbayServiceLocation selects the implementation and command paths produced
// by Highbay's scaffold and service command generator.
func HighbayServiceLocation(key string) ServiceLocation {
	dir := path.Join("services", key)
	return ServiceLocation{
		Composition:    HighbayComposition,
		Implementation: dir,
		Command:        path.Join(dir, "cmd", key),
	}
}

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
	owners := make(map[string]string)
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
		if svc.Composition == "" && svc.Implementation == "" && svc.Command == "" {
			return nil, ErrServiceLocationsMissing
		}
		if svc.Implementation == "." || !fs.ValidPath(svc.Implementation) || strings.ContainsRune(svc.Implementation, '\\') {
			return nil, fmt.Errorf("%s has invalid implementation directory %q for service %q", InventoryPath, svc.Implementation, name)
		}
		switch svc.Composition {
		case HighbayComposition:
			if svc.ServiceLocation != HighbayServiceLocation(name) {
				return nil, fmt.Errorf("%s has invalid generated command location for service %q", InventoryPath, name)
			}
		case ProjectComposition:
			if !fs.ValidPath(svc.Command) || strings.ContainsRune(svc.Command, '\\') {
				return nil, fmt.Errorf("%s has invalid command directory %q for service %q", InventoryPath, svc.Command, name)
			}
		case ProjectServiceWithoutCommand:
			if svc.Command != "" {
				return nil, fmt.Errorf("%s declares a command for service %q without a command", InventoryPath, name)
			}
		default:
			return nil, fmt.Errorf("%s has invalid composition %q for service %q", InventoryPath, svc.Composition, name)
		}
		if other, found := owners[svc.Implementation]; found {
			return nil, fmt.Errorf("%s services %q and %q share %s", InventoryPath, other, name, svc.Implementation)
		}
		owners[svc.Implementation] = name
		inventory[name] = svc
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	if !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		return nil, fmt.Errorf("%s must contain one package inventory object", InventoryPath)
	}
	for _, dir := range slices.Sorted(maps.Keys(owners)) {
		for parent := path.Dir(dir); parent != "."; parent = path.Dir(parent) {
			if other, found := owners[parent]; found {
				return nil, fmt.Errorf("%s services %q and %q have overlapping implementation directories", InventoryPath, other, owners[dir])
			}
		}
	}
	return inventory, nil
}
