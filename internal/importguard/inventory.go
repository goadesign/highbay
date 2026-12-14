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
	"os"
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

// ReadInventoryKeys returns published service names, including from older
// inventories without locations. A nil result means no inventory was written.
// A name alone does not establish implementation or command ownership.
func ReadInventoryKeys(root *os.Root) (map[string]bool, error) {
	raw, err := root.ReadFile(InventoryPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	keys := make(map[string]bool, len(recorded))
	for key := range recorded {
		keys[key] = true
	}
	return keys, nil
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
	locations := make(map[string]ServiceLocation)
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
		locations[name] = svc.ServiceLocation
		inventory[name] = svc
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("read %s: %w", InventoryPath, err)
	}
	if !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		return nil, fmt.Errorf("%s must contain one package inventory object", InventoryPath)
	}
	issues := ServiceLocationIssues(locations)
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		return nil, fmt.Errorf("%s: %w", InventoryPath, issues[key])
	}
	return inventory, nil
}

// ServiceLocationIssues finds invalid or overlapping ownership before a
// design can assign the same source files to separate Builders.
func ServiceLocationIssues(locations map[string]ServiceLocation) map[string]error {
	issues := make(map[string]error)
	record := func(a, b string, err error) {
		if issues[a] == nil {
			issues[a] = err
		}
		if issues[b] == nil {
			issues[b] = err
		}
	}
	valid := make([]string, 0, len(locations))
	owners := make(map[string]string, len(locations))
	commands := make(map[string]string, len(locations))
	for _, key := range slices.Sorted(maps.Keys(locations)) {
		location := locations[key]
		if err := validateServiceLocation(key, location); err != nil {
			issues[key] = err
			continue
		}
		valid = append(valid, key)
		if other, found := owners[location.Implementation]; found {
			record(other, key, fmt.Errorf("services %q and %q share %s", other, key, location.Implementation))
		} else {
			owners[location.Implementation] = key
		}
		if location.Command != "" {
			if other, found := commands[location.Command]; found {
				record(other, key, fmt.Errorf("services %q and %q share command package %s", other, key, location.Command))
			} else {
				commands[location.Command] = key
			}
		}
	}
	for _, key := range valid {
		location := locations[key]
		for dir := path.Dir(location.Implementation); dir != "."; dir = path.Dir(dir) {
			if other, found := owners[dir]; found {
				record(other, key, fmt.Errorf("services %q and %q have overlapping implementation directories", other, key))
			}
		}
		if location.Command != "" {
			for dir := location.Command; dir != "."; dir = path.Dir(dir) {
				if other, found := owners[dir]; found && other != key {
					record(key, other, fmt.Errorf("command %s belongs to the implementation of service %q", location.Command, other))
				}
			}
		}
	}
	return issues
}

// validateServiceLocation checks that each recorded path can be assigned
// without also assigning the module root or editing Highbay's command.
func validateServiceLocation(key string, location ServiceLocation) error {
	if location == (ServiceLocation{}) {
		return ErrServiceLocationsMissing
	}
	if location.Implementation == "." {
		return fmt.Errorf("service %q is implemented at the module root and has no dedicated implementation package", key)
	}
	if !fs.ValidPath(location.Implementation) || strings.ContainsRune(location.Implementation, '\\') {
		return fmt.Errorf("invalid implementation directory %q for service %q", location.Implementation, key)
	}
	switch location.Composition {
	case HighbayComposition:
		if location != HighbayServiceLocation(key) {
			return fmt.Errorf("invalid generated command location for service %q", key)
		}
	case ProjectComposition:
		if !fs.ValidPath(location.Command) || strings.ContainsRune(location.Command, '\\') {
			return fmt.Errorf("invalid command directory %q for service %q", location.Command, key)
		}
	case ProjectServiceWithoutCommand:
		if location.Command != "" {
			return fmt.Errorf("service %q without a command declares command directory %q", key, location.Command)
		}
	default:
		return fmt.Errorf("invalid composition %q for service %q", location.Composition, key)
	}
	return nil
}
