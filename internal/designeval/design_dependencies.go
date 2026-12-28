// This file records the versioned modules whose code is loaded when the
// compiler reads the authored design. Callers bind the result to the revision.
package designeval

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/repoclass"
	"golang.org/x/mod/semver"
)

type (
	// suiteDependencyError reports that the test module loads the agreed
	// design with other dependencies than the project does.
	suiteDependencyError struct {
		// differences is never empty and is sorted by dependency.
		differences []suiteDependencyDifference
	}

	// suiteDependencyDifference is one dependency's two selections, each as
	// designDependencyDigests records it.
	suiteDependencyDifference struct {
		// dependency is a module path, or a ./ path for a repository package.
		dependency string
		// agreed is the project design's selection.
		agreed string
		// suite is the test module's selection, empty when it loads none.
		suite string
	}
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

// Error names each design dependency the test module selects differently.
func (e *suiteDependencyError) Error() string {
	lines := make([]string, 0, len(e.differences))
	for _, d := range e.differences {
		lines = append(lines, fmt.Sprintf("suite resolves different design dependency %s: agreed %q, suite %q",
			d.dependency, d.agreed, d.suite))
	}
	return strings.Join(lines, "\n")
}

// remedy states both selections of each dependency, without checksums, as one
// paragraph for a page. It gives no command, because callers differ in who
// may change the project.
func (e *suiteDependencyError) remedy() string {
	selections := make([]string, 0, len(e.differences))
	for _, d := range e.differences {
		agreed, _, _ := strings.Cut(d.agreed, "#")
		suite, _, _ := strings.Cut(d.suite, "#")
		selections = append(selections, fmt.Sprintf("%s (project %s, test module %s)",
			d.dependency, agreed, cmp.Or(suite, "none")))
	}
	return " The project design and its test module must use the same dependency versions, but these differ: " +
		strings.Join(selections, "; ") + "."
}

// SuiteDependencyVersions states the versions that differ when err reports
// that a new test module and the project select different design
// dependencies. It returns an empty string for every other cause.
func SuiteDependencyVersions(err error) string {
	var difference *suiteDependencyError
	if !errors.As(err, &difference) {
		return ""
	}
	return strings.TrimSpace(difference.remedy())
}

// SuiteDependencyUpdates returns the module@version arguments that raise the
// project's design dependencies to the versions its new test module needs,
// when err reports only released modules the project selects at an older
// version. It returns none for every other cause, including a replaced or
// local module.
func SuiteDependencyUpdates(err error) []string {
	var difference *suiteDependencyError
	if !errors.As(err, &difference) {
		return nil
	}
	updates := make([]string, 0, len(difference.differences))
	for _, d := range difference.differences {
		agreed, _, _ := strings.Cut(d.agreed, "#")
		suite, _, _ := strings.Cut(d.suite, "#")
		if !semver.IsValid(agreed) || !semver.IsValid(suite) || semver.Compare(suite, agreed) <= 0 {
			return nil
		}
		updates = append(updates, d.dependency+"@"+suite)
	}
	return updates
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
	if err := compareSuiteDependencies(input.agreedDeps, actual); err != nil {
		return nil, err
	}
	for _, mod := range slices.Sorted(maps.Keys(actual)) {
		if _, agreed := input.agreedDeps[mod]; !agreed {
			return nil, fmt.Errorf("suite loads additional design dependency %s at %s", mod, actual[mod])
		}
	}
	return actual, nil
}

// verifySelectedDependencies compares the modules a completed test module
// selects with the design's agreed dependency identity. selected holds the
// modules the test module's packages load. An agreed dependency none of them
// loads is left to verifySuiteDependencies, which loads the whole design.
func verifySelectedDependencies(
	agreed map[string]string, selected map[string]listedModule, localDigests map[string]string,
) error {
	shared := designLoad{modules: make(map[string]bool)}
	comparable := make(map[string]string)
	for name, want := range agreed {
		if _, ok := selected[name]; ok {
			shared.modules[name], comparable[name] = true, want
		}
	}
	actual, err := designDependencyDigests(shared, selected, localDigests)
	if err != nil {
		return err
	}
	return compareSuiteDependencies(comparable, actual)
}

// compareSuiteDependencies reports every agreed dependency whose identity in
// the test module differs, or nil when all of them match.
func compareSuiteDependencies(agreed, actual map[string]string) error {
	var differences []suiteDependencyDifference
	for _, mod := range slices.Sorted(maps.Keys(agreed)) {
		if want := agreed[mod]; actual[mod] != want {
			differences = append(differences, suiteDependencyDifference{dependency: mod, agreed: want, suite: actual[mod]})
		}
	}
	if len(differences) > 0 {
		return &suiteDependencyError{differences: differences}
	}
	return nil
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
