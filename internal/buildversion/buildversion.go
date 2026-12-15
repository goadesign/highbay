// Package buildversion reads the exact Highbay module version from Go builds.
package buildversion

import (
	"runtime/debug"

	"golang.org/x/mod/semver"
)

// Module is the module that provides the Highbay runtime.
const Module = "github.com/goadesign/highbay"

// GenerationVersionHelp shows how to build or install a Highbay binary that
// can pin its dependency in a newly generated Go module.
const GenerationVersionHelp = "From the Highbay checkout, run " +
	"go install -ldflags '-X github.com/goadesign/highbay/internal/buildversion.generationVersion=<published-version>' ./cmd/highbay " +
	"(substitute an exact tag or pseudo-version), or install from a pushed commit with " +
	"go install github.com/goadesign/highbay/cmd/highbay@<commit>."

// generationVersion is an optional linker stamp for local development builds.
var generationVersion string

// Current returns the exact Highbay module version recorded by Go, or empty
// when Go did not record one.
func Current() string {
	info, _ := debug.ReadBuildInfo()
	return ModuleVersion(info)
}

// GenerationVersion returns the published Highbay version for a new Go
// module. The linker stamp supplies it when Go has no exact version for the
// running binary. An empty result means the caller must refuse generation
// that would add a Highbay requirement.
func GenerationVersion() string {
	if version := Current(); version != "" {
		return version
	}
	if ValidVersion(generationVersion) {
		return generationVersion
	}
	return ""
}

// ValidVersion reports whether v is an exact module version: a canonical
// semantic version such as v1.2.3, v1.2.3-pre or a pseudo-version, not a
// query such as latest or a branch name, and without build metadata such as
// +dirty.
func ValidVersion(v string) bool {
	return semver.IsValid(v) && semver.Canonical(v) == v
}

// ModuleVersion returns the exact canonical github.com/goadesign/highbay module
// version recorded in info, or empty when info is nil, Highbay is an unpublished
// "(devel)" build or local replacement, or info records no valid Highbay version.
// When the binary's main module is github.com/goadesign/highbay, it checks
// info.Main; when Highbay is embedded as a dependency of another main module, it
// checks the github.com/goadesign/highbay entry in info.Deps and never uses the
// host application's info.Main.Version.
func ModuleVersion(info *debug.BuildInfo) string {
	if info == nil {
		return ""
	}
	if info.Main.Path == Module {
		return moduleVersion(&info.Main)
	}
	for _, dep := range info.Deps {
		if dep != nil && dep.Path == Module {
			return moduleVersion(dep)
		}
	}
	return ""
}

// moduleVersion returns the canonical github.com/goadesign/highbay version
// from m, honoring a version replacement of github.com/goadesign/highbay and
// returning empty for local directory or foreign-module replacements.
func moduleVersion(m *debug.Module) string {
	if m == nil {
		return ""
	}
	if m.Replace != nil {
		if m.Replace.Path == Module && ValidVersion(m.Replace.Version) {
			return m.Replace.Version
		}
		return ""
	}
	if ValidVersion(m.Version) {
		return m.Version
	}
	return ""
}
