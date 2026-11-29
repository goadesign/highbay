// This file records the versioned modules whose code is loaded when the
// compiler reads the authored design. Callers bind the result to the revision.
package designeval

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
)

// verifySuiteDependencies evaluates the system design's imports under the
// suite's Go module settings. Dependencies loaded only by the suite do not
// enter the agreed design identity. A different system graph stops compilation.
func verifySuiteDependencies(
	ctx context.Context, gocmd goCommand, targetDir, logDir string, input harnessTarget,
	resolved map[string]listedModule,
) (map[string]string, error) {
	loaded, err := gocmd.designModules(
		ctx, targetDir, filepath.Join(logDir, "suite-design-deps.log"), input.suiteParent+"/design/...",
	)
	if err != nil {
		return nil, fmt.Errorf("load the agreed system design from eval: %w", err)
	}
	delete(loaded, input.suiteParent)
	actual, err := designDependencyDigests(loaded, resolved)
	if err != nil {
		return nil, err
	}
	for _, mod := range slices.Sorted(maps.Keys(input.agreedDeps)) {
		if want := input.agreedDeps[mod]; actual[mod] != want {
			return nil, fmt.Errorf("suite resolves different design dependency %s: agreed %q, suite %q", mod, want, actual[mod])
		}
	}
	for _, mod := range slices.Sorted(maps.Keys(actual)) {
		if _, agreed := input.agreedDeps[mod]; !agreed {
			return nil, fmt.Errorf("suite loads additional design dependency %s at %s", mod, actual[mod])
		}
	}
	return actual, nil
}

// designDependencyDigests binds the actual module archive selected for every
// design import. The main module's authored bytes are bound by DesignSource.
// Dependencies selected only for business code or the compiler stay outside
// this map. A versioned replacement identifies both its module and version.
func designDependencyDigests(
	loaded map[string]bool, resolved map[string]listedModule,
) (map[string]string, error) {
	digests := make(map[string]string, len(loaded))
	for _, name := range slices.Sorted(maps.Keys(loaded)) {
		module, ok := resolved[name]
		if !ok {
			return nil, fmt.Errorf("loaded design dependency %s has no resolved module", name)
		}
		if module.Main {
			continue
		}
		version := module.Version
		checksum := module.Sum
		if r := module.Replace; r != nil {
			if r.Version == "" {
				return nil, fmt.Errorf("loaded design dependency %s uses a local replacement", name)
			}
			version = r.Path + "@" + r.Version
			checksum = r.Sum
		}
		if version == "" || checksum == "" {
			return nil, fmt.Errorf("loaded design dependency %s is missing its module version or archive checksum. Run GOWORK=off go mod tidy and retry", name)
		}
		digests[name] = version + "#" + checksum
	}
	return digests, nil
}
