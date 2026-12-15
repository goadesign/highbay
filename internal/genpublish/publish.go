// Package genpublish replaces a module's generated files through one held
// directory handle. The CLI and control plane share the same publication rules.
package genpublish

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/renameat"
)

// Result records what Publish wrote and the file changes it could observe.
// Every path is relative to the caller's module root and lists are sorted.
// Warnings describe problems that did not prevent publication, including
// leftover directories from earlier runs or incomplete change listings.
type Result struct {
	// WrittenFiles lists the generator's published output paths, including
	// side outputs such as the agent guide and client wrappers.
	WrittenFiles []string
	// Added lists files under gen/ that did not exist before publication.
	Added []string
	// Changed lists files under gen/ whose content changed.
	Changed []string
	// Removed lists files removed from gen/.
	Removed []string
	// Warnings describe incomplete change listings or staging cleanup.
	Warnings []string
	// ArchivedManifest names the exact old manifest preserved by an upgrade.
	ArchivedManifest string
}

// quickstartGuide is the generated agent guide at the module root.
const quickstartGuide = "AGENTS_QUICKSTART.md"

// noReplace and exchangeNames are replaced by package tests to exercise
// publication failures and races.
var (
	noReplace     = renameat.NoReplace
	exchangeNames = renameat.Exchange
)

// Publish writes generated files under the module's held root. It replaces
// gen in one atomic exchange and records generated files elsewhere in a
// synced manifest. A failed side output leaves the pending manifest visible
// so the next publication can finish or prune it. Handwritten side-path
// conflicts are refused before exchanging gen. Go manifests are untouched.
func Publish(
	ctx context.Context, root *os.Root, generated map[string][]byte,
) (Result, error) {
	return publish(ctx, root, generated, nil)
}

// publish holds the module's lock through planning, exchange, and side outputs.
func publish(
	ctx context.Context, root *os.Root, generated map[string][]byte, upgrade *ManifestUpgrade,
) (result Result, err error) {
	if err := checkGeneratedPaths(generated); err != nil {
		return result, err
	}
	module, err := root.Open(".")
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, module.Close()) }()
	if err := unix.Flock(int(module.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return result, fmt.Errorf("lock generated publication: %w", err)
	}
	side, err := planSidePublication(root, generated, upgrade)
	if err != nil {
		return result, err
	}
	if leftovers := leftoverStages(root); len(leftovers) > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"%s holds staging directories from earlier runs, which Highbay leaves alone: %s",
			root.Name(), strings.Join(leftovers, ", ")))
	}
	stage, err := newStage(root)
	if err != nil {
		return result, err
	}
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, stage.cleanup(root))
		}
	}()
	if err := stage.write(root, generated); err != nil {
		return result, err
	}
	if upgrade != nil {
		if err := upgrade.stageArchive(root, stage); err != nil {
			return result, err
		}
	}
	if len(side.next) > 0 || upgrade != nil {
		if err := writeManifest(stage.dir, ManifestPath, side.next); err != nil {
			return result, err
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	for _, name := range slices.Sorted(maps.Keys(generated)) {
		if _, output, client := clientOutput(name); client && output == "client.go" {
			if err := publishSideFile(root, name, generated[name], noReplace); err != nil {
				return result, fmt.Errorf("create external scaffold %s: %w; rerun generation to read the existing client", name, err)
			}
		}
	}
	if err := side.prepare(root); err != nil {
		return result, err
	}
	var exchangeErr error
	published, exchangeErr = stage.exchange(root)
	if !published {
		return result, exchangeErr
	}
	if upgrade != nil {
		result.ArchivedManifest = LegacyManifestArchivePath
		if _, err := upgrade.manifestBytes(stage.dir); err != nil {
			return result, errors.Join(fmt.Errorf(
				"gen/ was updated; kept the previous gen/ in %s because the old manifest changed during publication: %w", stage.name, err,
			), stage.dir.Close(), exchangeErr)
		}
	}
	if exchangeErr != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"gen/ was updated; closing exchange directory handles failed: %v", exchangeErr))
	}

	// Finish side outputs after the gen exchange. Keep the pending manifest
	// when a step fails, then let the next publication recover it.
	if err := side.finish(root, generated); err != nil {
		return result, errors.Join(fmt.Errorf("gen/ was updated; retry to finish publishing generated files: %w", err), stage.cleanup(root))
	}
	result.WrittenFiles = slices.Sorted(maps.Keys(generated))
	if err := stage.report(root, &result); err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("could not list every change: %v", err))
	}
	if err := stage.cleanup(root); err != nil {
		result.Warnings = append(result.Warnings, err.Error())
	}
	return result, nil
}

// PublishExternalMocks replaces mocks for the external clients of the
// assigned service without touching gen or its manifest. It holds the same
// module lock and checks the output's provenance like Publish.
func PublishExternalMocks(
	ctx context.Context, root *os.Root, service importguard.Service, mocks map[string][]byte,
) (result Result, err error) {
	allowed := make(map[string]bool, len(service.ExternalClients))
	for _, client := range service.ExternalClients {
		allowed[path.Join(service.Implementation, "clients", client, "mocks/mock_gen.go")] = true
	}
	names := slices.Sorted(maps.Keys(mocks))
	for _, p := range names {
		if !allowed[p] {
			return result, fmt.Errorf("refusing to write %q: outside generated external client mock paths", p)
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(names) == 0 {
		return result, nil
	}
	module, err := root.Open(".")
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, module.Close()) }()
	if err := unix.Flock(int(module.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return result, fmt.Errorf("lock generated publication: %w", err)
	}
	marked := make(map[string][]byte, len(names))
	for _, name := range names {
		if err := checkSideOutput(root, name); err != nil {
			return result, err
		}
		content, err := markedContent(name, mocks[name])
		if err != nil {
			return result, err
		}
		marked[name] = content
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	for _, name := range names {
		if err := writeSideFile(root, name, marked[name]); err != nil {
			return result, err
		}
	}
	result.WrittenFiles = names
	return result, nil
}

// RemoveLeftoverStages removes from the module open at root the staging
// directories that earlier publications left there because their process
// died before cleaning up. Left in place, each one would be reported by every
// later Publish. It is for a module in which one owner publishes at a time,
// such as the test module of a test writer's working copy, whose publications
// take turns: a staging directory another publication is still writing looks
// the same and would be removed with the others, which is why Publish itself
// leaves them alone.
//
// The module's files are untrusted, and a staging name proves nothing. Every
// step therefore goes through root and a handle on the directory itself,
// never through a path: an entry is treated as a staging directory only when
// it has the shape Publish gives one (openLeftover); only the gen tree inside
// the opened directory is removed, without following any link in it, so a
// link or a hard link there loses its name and what it names is untouched;
// and the directory's own name is removed only while it still names the
// opened directory, with a non-recursive remove. An entry with a staging name
// that is a symbolic link, a file, or a directory holding anything else is
// the module author's and is left exactly as it is, without an error.
//
// The error names each staging directory that could not be removed. It never
// means the module is unusable: Publish works beside whatever is left.
func RemoveLeftoverStages(root *os.Root) error {
	var errs []error
	for _, name := range leftoverStages(root) {
		inspected, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("left %s: %w", name, err))
			continue
		}
		stage, err := openLeftover(root, name, inspected)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if stage != nil {
			errs = append(errs, stage.cleanup(root))
		}
	}
	return errors.Join(errs...)
}

// checkGeneratedPaths protects the module before publication changes any
// files. A client outside the standard Highbay layout needs an exact
// generating service and package in the new inventory.
func checkGeneratedPaths(generated map[string][]byte) error {
	clientDirs := make(map[string]bool)
	raw, hasInventory := generated[importguard.InventoryPath]
	if hasInventory {
		inventory, err := importguard.ParseInventory(raw)
		if err != nil {
			return err
		}
		for _, service := range inventory {
			for _, client := range service.Clients {
				clientDirs[path.Join(service.Implementation, "clients", client)] =
					slices.Contains(service.ExternalClients, client)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(generated)) {
		if name == LegacyManifestArchivePath {
			return fmt.Errorf("refusing to write %q: reserved for the person's manifest archive", name)
		}
		if dir, output, client := clientOutput(name); client {
			external, allowed := clientDirs[dir]
			if allowed && (output != "client.go" || external) {
				continue
			}
			if !hasInventory && strings.HasPrefix(dir, "services/") && strings.Count(dir, "/") == 3 {
				continue
			}
		} else if sideOutput(name) ||
			(fs.ValidPath(name) && strings.HasPrefix(name, "gen/") && name != ManifestPath) {
			continue
		}
		return fmt.Errorf("refusing to write %q: outside Highbay's generated paths", name)
	}
	return nil
}
