// This file uses the agreed design's package digests to protect the
// repository source a service's Builder would otherwise be allowed to edit.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DesignPackageEdit names one changed file that the agreed design reads
// from a package in the Builder's own service.
type DesignPackageEdit struct {
	// Package is the package's directory relative to the Go module.
	Package string
	// File is the changed input's path relative to the Go module.
	File string
}

// ReadOnlyDesignPackages returns the agreed main-module package directories
// inside a Builder's assigned service. It shares the dependency identity
// that verification uses to detect changes to the agreed design.
func ReadOnlyDesignPackages(deps map[string]string, service string) []string {
	serviceDir := "services/" + service
	packages := projectDesignPackageDirs(deps)
	return slices.DeleteFunc(packages, func(dir string) bool {
		return dir != serviceDir && !strings.HasPrefix(dir, serviceDir+"/")
	})
}

// ChangedBuildBasePackage returns the first repository package whose files
// differ from the agreement when Highbay prepares a new build base.
func ChangedBuildBasePackage(
	ctx context.Context, workDir string, source ModuleSource, deps map[string]string,
) (_ string, retErr error) {
	packages := projectDesignPackageDirs(deps)
	if len(packages) == 0 {
		return "", nil
	}
	scratch, err := os.MkdirTemp(workDir, "design-packages-*")
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(scratch)) }()
	stage := newProjectPackageStage(scratch, "", source)
	for _, dir := range packages {
		if _, err := stage.stagePackage(ctx, ".", dir); err != nil {
			return "", fmt.Errorf("read build base package %s: %w", dir, err)
		}
		if SnapshotDigest(stage.mainPackages[dir]) != deps["./"+dir] {
			return dir, nil
		}
	}
	return "", nil
}

// ChangedDesignPackage finds the first changed input of an agreed package
// under service. It stages a package only when a changed path could affect
// its source or embeds. A changed child package that the design does not
// load has no effect unless the agreed package embeds one of its files.
func ChangedDesignPackage(
	ctx context.Context, workDir string, base, candidate ModuleSource,
	deps map[string]string, service string, changed []string,
) (_ *DesignPackageEdit, retErr error) {
	packages := ReadOnlyDesignPackages(deps, service)
	packages = slices.DeleteFunc(packages, func(dir string) bool {
		return !slices.ContainsFunc(changed, func(file string) bool {
			return strings.HasPrefix(file, dir+"/")
		})
	})
	if len(packages) == 0 {
		return nil, nil
	}
	scratch, err := os.MkdirTemp(workDir, "design-packages-*")
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(scratch)) }()
	before := newProjectPackageStage(filepath.Join(scratch, "base"), "", base)
	after := newProjectPackageStage(filepath.Join(scratch, "candidate"), "", candidate)
	for _, dir := range packages {
		if _, err := before.stagePackage(ctx, ".", dir); err != nil {
			return nil, fmt.Errorf("read agreed project package %s: %w", dir, err)
		}
		baseFiles := before.mainPackages[dir]
		if SnapshotDigest(baseFiles) != deps["./"+dir] {
			return nil, fmt.Errorf("build base package %s differs from the agreed design", dir)
		}
		for _, file := range changed {
			if _, used := baseFiles[file]; used {
				return &DesignPackageEdit{Package: dir, File: file}, nil
			}
		}
		// An added file can become a new Go input or match an existing embed.
		if _, err := after.stagePackage(ctx, ".", dir); err != nil {
			return nil, fmt.Errorf("read changed project package %s: %w", dir, err)
		}
		candidateFiles := after.mainPackages[dir]
		for _, file := range slices.Sorted(maps.Keys(candidateFiles)) {
			if _, present := baseFiles[file]; !present {
				return &DesignPackageEdit{Package: dir, File: file}, nil
			}
		}
	}
	return nil, nil
}

// projectDesignPackageDirs separates repository-relative keys from Go module paths.
func projectDesignPackageDirs(deps map[string]string) []string {
	packages := []string{}
	for key := range deps {
		if dir, ok := strings.CutPrefix(key, "./"); ok {
			packages = append(packages, dir)
		}
	}
	slices.Sort(packages)
	return packages
}
