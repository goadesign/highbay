// Package buildversion reads the exact Highbay module version from Go builds.
package buildversion

import (
	"runtime/debug"

	"golang.org/x/mod/semver"
)

// Module is the module that provides the Highbay runtime.
const Module = "github.com/goadesign/highbay"

// Current returns the exact Highbay module version recorded by Go. Local
// source builds have no published module version.
func Current() string {
	info, _ := debug.ReadBuildInfo()
	return ModuleVersion(info)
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
