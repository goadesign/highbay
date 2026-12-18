// Package repoclass deterministically classifies a local folder or Go module
// for Highbay adoption without executing Go toolchains or mutating repository
// state. Observed repository facts stay immutable on Inspection so CLI, server,
// and Discover workflows share one authoritative view of the target module.
package repoclass

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type (
	// Class is the immutable observed category of a target workspace directory.
	Class string

	// InspectionSource reports whether Inspection read the committed Git tree
	// at HEAD or the physical working tree when no committed HEAD exists.
	InspectionSource string

	// Severity classifies the operational impact of one ReadinessFinding.
	Severity string

	// FindingCode names one concrete readiness or layout fact discovered during
	// repository inspection.
	FindingCode string

	// Limits bounds directory traversal, file reads, AST parsing, and read-only
	// Git subprocess probes during InspectWithLimits.
	Limits struct {
		// MaxEntries bounds how many files and directories Inspect scans before
		// reporting ClassScanIncomplete.
		MaxEntries int
		// MaxDepth bounds relative directory depth beneath the inspected root.
		MaxDepth int
		// MaxFileBytes bounds each manifest or Go source file read in bytes.
		MaxFileBytes int64
		// MaxGoParseFiles bounds how many Go files Inspect parses via go/parser.
		MaxGoParseFiles int
		// GitTimeout bounds each read-only Git subprocess call.
		GitTimeout time.Duration
	}

	// Inspection holds every deterministic fact Highbay reads about a target
	// folder or Go module before starting a project or opening Discover.
	Inspection struct {
		// Directory is the symlink-resolved physical path of the inspected folder.
		Directory string
		// GitRoot is the physical Git repository root when Directory is inside
		// a Git repository, or empty when no Git repository encloses Directory.
		GitRoot string
		// ModulePrefix is Directory's slash-separated path relative to GitRoot,
		// or empty when Directory is the Git root or not in Git.
		ModulePrefix string
		// Class is the deterministic classification of Directory.
		Class Class
		// Source reports whether Class was derived from HEAD or the working tree.
		Source InspectionSource
		// ScanComplete is true only when traversal and source parsing stayed
		// within every configured bound without unreadable or unparsable Go files.
		// Any incomplete scan reports ClassScanIncomplete.
		ScanComplete bool
		// IncompleteAt names the relative path where traversal or parsing stopped
		// or failed when ScanComplete is false.
		IncompleteAt string
		// Git summarizes repository baseline and working-tree cleanliness facts.
		Git GitBaseline
		// Module summarizes the root go.mod when one exists at Directory.
		Module *ModuleFacts
		// Goa summarizes authored Goa v3 and legacy Goa v1/v2 contract evidence.
		Goa GoaFacts
		// Backend summarizes Go entrypoints, serving signals, and non-Go siblings.
		Backend BackendSignals
		// GoldenPath summarizes Highbay Golden Path asset presence and wiring.
		GoldenPath GoldenPathAssets
		// NonGoEcosystems names detected non-Go project ecosystems at Directory
		// (for example "hugo", "node", "python", "rust").
		NonGoEcosystems []string
		// CandidateModules lists nested Go modules with non-test Go source files
		// found under Directory when Directory itself is not a Go module root.
		CandidateModules []CandidateModule
		// EnclosingModuleDir is the physical path of the nearest ancestor directory
		// inside GitRoot holding a committed go.mod when Directory contains Go
		// source files without its own root go.mod.
		EnclosingModuleDir string
		// Findings lists orthogonal readiness facts, blockers, and warnings that
		// do not alter Class.
		Findings []ReadinessFinding
	}

	// GitBaseline captures Git repository and working-tree state at Directory.
	GitBaseline struct {
		// HasRepo is true when Directory lies inside a Git work tree.
		HasRepo bool
		// HasHead is true when HEAD resolves to an existing commit.
		HasHead bool
		// HeadCommit is the full 40-hex commit ID of HEAD when HasHead is true.
		HeadCommit string
		// Dirty reports working-tree and index changes against HEAD. Before
		// the first commit it reports staged files, so notes may stay untracked.
		Dirty bool
		// UncommittedGoMod is true when the working tree has an added or modified
		// go.mod at Directory relative to HEAD.
		UncommittedGoMod bool
		// ChangedPaths lists working-tree changes inside the selected module,
		// using module-relative slash paths.
		ChangedPaths []string
	}

	// ModuleFacts describes the Go module declared by Directory/go.mod.
	ModuleFacts struct {
		// Path is the Go module path declared in go.mod.
		Path string
		// GoVersion is the Go language version declared in go.mod, if present.
		GoVersion string
		// RootGoFileCount is the count of non-test .go files belonging to this
		// module (excluding gen/ and nested modules with their own go.mod).
		RootGoFileCount int
		// DirectGoaV3Version is the direct goa.design/goa/v3 version in go.mod,
		// if declared directly (non-indirect).
		DirectGoaV3Version string
		// InvalidLocalReplacements names replacements the module snapshot cannot load.
		InvalidLocalReplacements []string
		// GoWorkPaths lists go.work and go.work.sum files relative to GitRoot
		// for a committed scan, including ancestor files. With no commit, paths
		// are relative to the scanned Directory.
		GoWorkPaths []string
	}

	// GoaFacts captures authored Goa DSL and generated-tree facts in the target module.
	GoaFacts struct {
		// V3DesignPackages lists relative package directories importing
		// goa.design/goa/v3/dsl or goa.design/goa-ai/dsl and declaring API/Service.
		V3DesignPackages []string
		// RootDeclaresAPI is true when top-level design/ declares a Goa API.
		RootDeclaresAPI bool
		// ServiceDesignKeys lists service directory names under services/<key>/design
		// that declare Goa v3 services.
		ServiceDesignKeys []string
		// OutsideServiceDesignPackages lists package directories outside
		// services/<key>/design that declare Goa v3 Service(...) definitions.
		OutsideServiceDesignPackages []string
		// LegacyV1V2Packages lists package directories importing Goa v1 or v2 DSL.
		LegacyV1V2Packages []string
		// CustomProtocCmd is true when any Goa v3 design sets Meta("protoc:cmd", ...).
		CustomProtocCmd bool
		// ThirdPartyPlugins lists third-party Goa v3 plugin imports found in designs.
		ThirdPartyPlugins []string
		// HasGenDir is true when a gen/ directory exists in the target module.
		HasGenDir bool
		// UnmarkedGenFiles lists .go files inside gen/ lacking a generated header.
		UnmarkedGenFiles []string
	}

	// BackendSignals summarizes Go entrypoints and polyglot repository context.
	BackendSignals struct {
		// MainPackages lists relative package directories declaring package main.
		MainPackages []string
		// ServingPackages lists relative package directories with concrete HTTP,
		// gRPC, MCP, or worker serving signals.
		ServingPackages []string
		// NonGoServices lists subdirectories of services/ that contain no .go files
		// (for example Python or Node companion services preserved untouched).
		NonGoServices []string
		// UnadoptedGoServices lists subdirectories of services/ that contain .go
		// files but have no services/<key>/design/ Goa v3 package.
		UnadoptedGoServices []string
		// NonGoSiblings lists top-level non-Go directories such as ui/ or npm/.
		NonGoSiblings []string
	}

	// GoldenPathAssets reports which Highbay Golden Path files are present.
	GoldenPathAssets struct {
		// HasStories is true when design/stories/ imports highbay/story/dsl.
		HasStories bool
		// HasDiagramModel is true when diagram/ imports goa.design/model/dsl.
		HasDiagramModel bool
		// HasDiagramJSON is true when diagram/design.json exists.
		HasDiagramJSON bool
		// HasDesignDocs is true when docs/design/index.md exists.
		HasDesignDocs bool
		// HasEvalModule is true when eval/go.mod declares <module>/eval.
		HasEvalModule bool
		// HasNonHighbayEvalDir is true when eval/ contains files without a
		// matching <module>/eval go.mod.
		HasNonHighbayEvalDir bool
		// MissingAssets lists human-readable names of missing Golden Path assets.
		MissingAssets []string
	}

	// CandidateModule describes one nested Go module discovered under a non-Go root.
	CandidateModule struct {
		// RelDir is the module directory relative to the inspected root.
		RelDir string
		// ModulePath is the module path parsed from RelDir/go.mod.
		ModulePath string
		// GoFileCount is the number of non-test .go files in this nested module.
		GoFileCount int
		// HasServingSignal is true when concrete server/worker signals were found.
		HasServingSignal bool
	}

	// ReadinessFinding is one concrete orthogonal observation surfaced in Discover.
	ReadinessFinding struct {
		// Code identifies the finding category deterministically.
		Code FindingCode
		// Severity distinguishes hard blockers, warnings, and informational notes.
		Severity Severity
		// Title is a short plain-English summary of the finding.
		Title string
		// Detail explains the evidence and its operational impact.
		Detail string
		// Paths lists the sorted paths named by this finding. They are
		// relative to GitRoot for a committed scan or Directory before HEAD.
		Paths []FindingPath
	}

	// FindingPath is one path the scanner names and whether it can be read.
	FindingPath struct {
		// Path is the exact spelling relative to the finding's root.
		Path string
		// Regular reports whether the scanner found a regular file at Path.
		Regular bool
	}
)

const (
	// ClassNew indicates an empty or docs-only folder with no code manifests.
	ClassNew Class = "new"
	// ClassNotGo indicates a completed scan found no Go module with Go source
	// at the inspected directory.
	ClassNotGo Class = "not_go"
	// ClassScanIncomplete indicates a bounded scan stopped before establishing
	// a Go module; callers must never treat it as ClassNotGo.
	ClassScanIncomplete Class = "scan_incomplete"
	// ClassGo indicates a Go module with non-test Go source and no Goa v3 DSL.
	ClassGo Class = "go"
	// ClassGoaOffPath indicates a Goa v3 project outside Highbay's Golden Path
	// root design/ + services/<svc>/design/ layout.
	ClassGoaOffPath Class = "goa_off_path"
	// ClassGoaGoldenPath indicates a Goa v3 system following Highbay's Golden
	// Path root design/ + services/<svc>/design/ service layout.
	ClassGoaGoldenPath Class = "goa_golden_path"

	// SourceCommittedTree means Inspection classified the committed HEAD tree.
	SourceCommittedTree InspectionSource = "committed_tree"
	// SourceWorkingTree means Inspection classified the physical working tree
	// because no committed HEAD existed.
	SourceWorkingTree InspectionSource = "working_tree"

	// SeverityBlocker indicates a precondition that prevents Build or adoption
	// until resolved.
	SeverityBlocker Severity = "blocker"
	// SeverityWarning indicates a risk or conflict requiring user confirmation
	// or attention before Build.
	SeverityWarning Severity = "warning"
	// SeverityInfo indicates an informational readiness note (such as missing
	// optional Golden Path assets Highbay can generate).
	SeverityInfo Severity = "info"

	// FindingNoGitHead flags existing Go code without an initial Git commit.
	FindingNoGitHead FindingCode = "no_git_head"
	// FindingUncommittedChanges flags tracked or untracked local edits.
	FindingUncommittedChanges FindingCode = "uncommitted_changes"
	// FindingUncommittedGoMod flags an uncommitted or modified root go.mod.
	FindingUncommittedGoMod FindingCode = "uncommitted_go_mod"
	// FindingGoWorkPresent flags committed or ancestor go.work / go.work.sum files.
	FindingGoWorkPresent FindingCode = "go_work_present"
	// FindingLocalReplace flags replacement directories the snapshot cannot read.
	FindingLocalReplace FindingCode = "local_replace"
	// FindingNoServingEntrypoint flags Go code with no auto-detected server or
	// worker entrypoint (for example a library or CLI).
	FindingNoServingEntrypoint FindingCode = "no_serving_entrypoint"
	// FindingLegacyGoa flags Goa v1 or v2 DSL imports requiring Goa v3 migration.
	FindingLegacyGoa FindingCode = "legacy_goa"
	// FindingMissingGoaProjectDesign reports that a Goa v3 module has no
	// project design in the expected location.
	FindingMissingGoaProjectDesign FindingCode = "missing_goa_project_design"
	// FindingMissingGoaServiceDesign reports that a Goa v3 module has no
	// service design in the expected layout.
	FindingMissingGoaServiceDesign FindingCode = "missing_goa_service_design"
	// FindingCustomProtocCmd flags Goa designs that set Meta("protoc:cmd", ...).
	FindingCustomProtocCmd FindingCode = "custom_protoc_cmd"
	// FindingThirdPartyGoaPlugin flags Goa v3 designs importing third-party plugins.
	FindingThirdPartyGoaPlugin FindingCode = "third_party_goa_plugin"
	// FindingUnmarkedGenFiles flags .go files in gen/ without a generated header.
	FindingUnmarkedGenFiles FindingCode = "unmarked_gen_files"
	// FindingNonHighbayEvalDir flags an eval/ directory that is not <module>/eval.
	FindingNonHighbayEvalDir FindingCode = "non_highbay_eval_dir"
	// FindingUnadoptedGoServices flags Go services under services/ lacking design/.
	FindingUnadoptedGoServices FindingCode = "unadopted_go_services"
	// FindingMissingGoldenPathAssets flags missing stories, diagrams, docs, or eval.
	FindingMissingGoldenPathAssets FindingCode = "missing_golden_path_assets"
	// FindingExistingGitHeadOnNew flags a ClassNew folder with a committed HEAD.
	FindingExistingGitHeadOnNew FindingCode = "existing_git_head_on_new"
	// FindingUnreadableGoMod flags a malformed, oversized, or symlinked go.mod.
	FindingUnreadableGoMod FindingCode = "unreadable_go_mod"
	// FindingMissingGoMod flags Go source files present without a root go.mod.
	FindingMissingGoMod FindingCode = "missing_go_mod"
	// FindingUnreadableGoFile flags a Go source file that could not be read or
	// parsed during inspection, preventing a complete classification.
	FindingUnreadableGoFile FindingCode = "unreadable_go_file"
	// FindingScanIncomplete flags a bounded scan that stopped before completion.
	FindingScanIncomplete FindingCode = "scan_incomplete"
)

var (
	// ErrUnsupportedRepository is returned when pre-record admission refuses a
	// non-Go folder or an incomplete scan before creating any Highbay project state.
	ErrUnsupportedRepository = errors.New("unsupported repository for Highbay")
)

// DefaultLimits returns the standard bounded inspection limits.
func DefaultLimits() Limits {
	return Limits{
		MaxEntries:      100_000,
		MaxDepth:        12,
		MaxFileBytes:    1 << 20,
		MaxGoParseFiles: 20_000,
		GitTimeout:      10 * time.Second,
	}
}

// Valid reports whether c is one of the closed observed Class values.
func (c Class) Valid() bool {
	switch c {
	case ClassNew, ClassNotGo, ClassScanIncomplete, ClassGo, ClassGoaOffPath, ClassGoaGoldenPath:
		return true
	default:
		return false
	}
}

// IsGo reports whether c represents an existing Go module Highbay can adopt.
func (c Class) IsGo() bool {
	return c == ClassGo || c == ClassGoaOffPath || c == ClassGoaGoldenPath
}

// IsGoa reports whether c represents a Goa v3 repository.
func (c Class) IsGoa() bool {
	return c == ClassGoaOffPath || c == ClassGoaGoldenPath
}

// Admissible reports whether Highbay may bind a project server to this class.
func (c Class) Admissible() bool {
	return c == ClassNew || c.IsGo()
}

// UnbornRoot reports a repository root whose current branch has no first
// commit. A folder below that root cannot initialize the repository itself.
func (insp Inspection) UnbornRoot() bool {
	return insp.Git.HasRepo && !insp.Git.HasHead && insp.GitRoot == insp.Directory
}

// HasFinding reports whether insp recorded a ReadinessFinding with code.
func (insp Inspection) HasFinding(code FindingCode) bool {
	_, ok := insp.FindingByCode(code)
	return ok
}

// FindingByCode returns the first ReadinessFinding with code, if present.
func (insp Inspection) FindingByCode(code FindingCode) (ReadinessFinding, bool) {
	for _, f := range insp.Findings {
		if f.Code == code {
			return f, true
		}
	}
	return ReadinessFinding{}, false
}

// UnsupportedError returns a clear, actionable error wrapping
// ErrUnsupportedRepository when insp.Class is not admissible, or nil when
// Highbay can bind a project to insp.
func (insp Inspection) UnsupportedError() error {
	if insp.Class.Admissible() {
		return nil
	}
	var out strings.Builder
	switch insp.Class {
	case ClassScanIncomplete:
		if f, ok := insp.FindingByCode(FindingUnreadableGoFile); ok {
			fmt.Fprintf(&out, "could not finish inspecting %s: %s", insp.Directory, f.Detail)
			if len(f.Paths) > 0 {
				sample := make([]string, 0, min(5, len(f.Paths)))
				for _, entry := range f.Paths[:cap(sample)] {
					sample = append(sample, entry.Path)
				}
				fmt.Fprintf(&out, " Inspect %s", strings.Join(sample, ", "))
				if remaining := len(f.Paths) - len(sample); remaining > 0 {
					fmt.Fprintf(&out, " and %d more", remaining)
				}
				out.WriteByte('.')
			}
		} else {
			fmt.Fprintf(&out, "stopped inspecting %s before completing scan", insp.Directory)
			if insp.IncompleteAt != "" {
				fmt.Fprintf(&out, " (limit reached at %s)", insp.IncompleteAt)
			}
			if len(insp.CandidateModules) > 0 {
				paths := make([]string, 0, len(insp.CandidateModules))
				for _, cand := range insp.CandidateModules {
					paths = append(paths, cand.RelDir)
				}
				fmt.Fprintf(&out, "; found Go module(s) at %s: open Highbay inside the Go module folder you want to work on", strings.Join(paths, ", "))
			}
		}
	case ClassNotGo:
		switch {
		case insp.HasFinding(FindingUnreadableGoMod):
			if f, ok := insp.FindingByCode(FindingUnreadableGoMod); ok {
				fmt.Fprintf(&out, "%s has an unreadable go.mod (%s)", insp.Directory, f.Detail)
			} else {
				fmt.Fprintf(&out, "%s has an unreadable go.mod", insp.Directory)
			}
		case insp.EnclosingModuleDir != "":
			fmt.Fprintf(&out, "%s is inside the Go module at %s; open Highbay from that module root instead", insp.Directory, insp.EnclosingModuleDir)
		case insp.HasFinding(FindingMissingGoMod):
			fmt.Fprintf(&out, "%s contains Go source files without a go.mod; initialize and commit go.mod first", insp.Directory)
		default:
			fmt.Fprintf(&out, "%s is not a Go backend project", insp.Directory)
			if len(insp.NonGoEcosystems) > 0 {
				fmt.Fprintf(&out, " (detected %s)", strings.Join(insp.NonGoEcosystems, ", "))
			} else if insp.Module != nil && insp.Module.RootGoFileCount == 0 {
				out.WriteString(" (go.mod exists here, but this module contains no non-test Go source files)")
			}
		}
		if insp.HasFinding(FindingMissingGoMod) && len(insp.NonGoEcosystems) > 0 {
			fmt.Fprintf(&out, "; also detected %s", strings.Join(insp.NonGoEcosystems, ", "))
		}
		if insp.Git.UncommittedGoMod {
			out.WriteString("; an uncommitted go.mod exists in the working tree: commit your initial Go module first")
		}
		if len(insp.CandidateModules) > 0 {
			paths := make([]string, 0, len(insp.CandidateModules))
			for _, cand := range insp.CandidateModules {
				paths = append(paths, cand.RelDir)
			}
			fmt.Fprintf(&out, "; found Go module(s) at %s: open Highbay inside the Go module folder you want to work on", strings.Join(paths, ", "))
		}
	default:
		fmt.Fprintf(&out, "unrecognized repository class %q at %s", insp.Class, insp.Directory)
	}
	return fmt.Errorf("%w: %s", ErrUnsupportedRepository, out.String())
}
