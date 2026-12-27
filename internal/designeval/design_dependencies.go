// This file records the versioned modules whose code is loaded when the
// compiler reads the authored design. Callers bind the result to the revision.
package designeval

import (
	"bytes"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/repoclass"
)

// suiteDependencyChecksums supplements the suite's checksums with entries
// only the parent may need. An authored entry stays authoritative for its
// module and version so a bad suite checksum is still refused by Go.
func suiteDependencyChecksums(suiteSum, agreedSum []byte) []byte {
	present := make(map[[2]string]bool)
	for line := range bytes.SplitSeq(suiteSum, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 3 {
			present[[2]string{string(fields[0]), string(fields[1])}] = true
		}
	}
	for line := range bytes.SplitSeq(agreedSum, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 0 || (len(fields) == 3 && present[[2]string{string(fields[0]), string(fields[1])}]) {
			continue
		}
		if len(suiteSum) > 0 && suiteSum[len(suiteSum)-1] != '\n' {
			suiteSum = append(suiteSum, '\n')
		}
		suiteSum = append(suiteSum, line...)
		suiteSum = append(suiteSum, '\n')
	}
	return suiteSum
}

// authoredDesignPatterns selects buildable Go packages in the staged contract.
// The same roots are used from the system and the suite, where prefix is the
// parent module import path. Package patterns let Go apply its build constraints.
func authoredDesignPatterns(files map[string]string, prefix, entryDir string) []string {
	roots := make(map[string]bool)
	for name := range files {
		if !strings.HasSuffix(name, ".go") || !IsAuthoredDesignPath(name) {
			continue
		}
		parts := strings.SplitN(name, "/", 4)
		if parts[0] == "services" {
			roots[strings.Join(parts[:3], "/")] = true
		} else {
			roots[parts[0]] = true
		}
	}
	patterns := slices.Sorted(maps.Keys(roots))
	for i, root := range patterns {
		patterns[i] = prefix + "/" + root + "/..."
	}
	if entryDir != "" && entryDir != repoclass.StandardDesignDir {
		entry := path.Join(prefix, entryDir)
		if prefix == "." {
			entry = designPackagePattern(entryDir)
		}
		patterns = append(patterns, entry)
	}
	return patterns
}

// verifySuiteDependencies compares the system packages Go loaded under the
// suite's module settings with the design's agreed dependency identity.
// Modules loaded only by the suite don't enter that comparison.
func verifySuiteDependencies(
	loaded designLoad, input harnessTarget, resolved map[string]listedModule,
) (map[string]string, error) {
	actual, err := designDependencyDigests(loaded, resolved, input.packageStage.replacementDigests())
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

// designDependencyDigests binds the Go packages the design loads. Repository
// packages outside the authored source use ./ keys, which cannot name Go
// modules. Other entries hold the actual selected archives or local replacements.
func designDependencyDigests(
	loaded designLoad, resolved map[string]listedModule, localDigests map[string]string,
) (map[string]string, error) {
	digests := make(map[string]string, len(loaded.modules)+len(loaded.projectPackages))
	maps.Copy(digests, loaded.projectPackages)
	for _, name := range slices.Sorted(maps.Keys(loaded.modules)) {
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
				digest, staged := localDigests[r.Dir]
				if !staged {
					return nil, fmt.Errorf("loaded design dependency %s resolves outside the staged replacement files", name)
				}
				digests[name] = "local:" + name + "@" + module.Version + "#" + digest
				continue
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
