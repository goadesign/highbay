// This file checks which launch-environment names the proposed startup's
// committed development files actually reference.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/verify/suite"
)

// developmentVariableClaim pairs a requested name with the files cited by
// exactly the service or dependency that will receive the value.
type developmentVariableClaim struct {
	name  string
	files []string
}

// startupDevelopmentClaims keeps each entry's sources separate even when
// two entries request the same variable.
func startupDevelopmentClaims(launch suite.LaunchSetup) []developmentVariableClaim {
	var claims []developmentVariableClaim
	add := func(env map[string]suite.LaunchValue, sources []suite.StartupCitation) {
		names := make(map[string]struct{})
		for name := range suite.DevelopmentVariables(env) {
			names[name] = struct{}{}
		}
		if len(names) == 0 {
			return
		}
		files := make(map[string]struct{}, len(sources))
		for _, source := range sources {
			files[source.File] = struct{}{}
		}
		cited := slices.Sorted(maps.Keys(files))
		for _, name := range slices.Sorted(maps.Keys(names)) {
			claims = append(claims, developmentVariableClaim{name: name, files: cited})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(launch.Services)) {
		service := launch.Services[key]
		add(service.Env, service.Sources)
	}
	for _, key := range slices.Sorted(maps.Keys(launch.Dependencies)) {
		dep := launch.Dependencies[key]
		add(dep.Env, dep.Sources)
	}
	return claims
}

// readStartupDevelopmentSources reads each relevant committed blob once. Only
// matching names and filenames leave the read, never the committed contents.
func readStartupDevelopmentSources(
	ctx context.Context, repo string, blobs map[string]string, claims []developmentVariableClaim,
) (_ map[string][]string, retErr error) {
	wanted := make(map[string]map[string]struct{})
	for _, claim := range claims {
		for _, file := range claim.files {
			if wanted[file] == nil {
				wanted[file] = make(map[string]struct{})
			}
			wanted[file][claim.name] = struct{}{}
		}
	}
	reader := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, reader.Close()) }()
	found := make(map[string][]string, len(wanted))
	for _, file := range slices.Sorted(maps.Keys(wanted)) {
		content, err := readGitBlobByID(reader, blobs[file])
		if err != nil {
			return nil, fmt.Errorf("read startup citation %q: %w", file, err)
		}
		names := wanted[file]
		for word := range bytes.FieldsFuncSeq(content, outsideDevelopmentName) {
			name := string(word)
			if _, ok := names[name]; ok {
				found[file] = append(found[file], name)
				delete(names, name)
			}
		}
		slices.Sort(found[file])
	}
	if claim, missing := uncitedDevelopmentVariable(claims, found); missing {
		files := strings.Join(claim.files, ", ")
		if len(claim.files) > 1 {
			last := len(claim.files) - 1
			files = strings.Join(claim.files[:last], ", ") + " or " + claim.files[last]
		}
		return nil, fmt.Errorf("%w: %s isn't named in %s.", errInvalidStartupSetup, claim.name, files)
	}
	return found, nil
}

// outsideDevelopmentName separates complete ASCII environment names so a
// longer identifier cannot authorize one of its substrings.
func outsideDevelopmentName(r rune) bool {
	return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
}

// uncitedDevelopmentVariable finds the first request unsupported by any of
// its own citations. Older proposals without the verified facts need review.
func uncitedDevelopmentVariable(
	claims []developmentVariableClaim, found map[string][]string,
) (developmentVariableClaim, bool) {
	for _, claim := range claims {
		if !slices.ContainsFunc(claim.files, func(file string) bool {
			return slices.Contains(found[file], claim.name)
		}) {
			return claim, true
		}
	}
	return developmentVariableClaim{}, false
}
