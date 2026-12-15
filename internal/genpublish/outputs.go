// This file tracks the files Highbay generated inside gen/. The record
// travels with that directory, separately from the side-output manifest.
package genpublish

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/gomod"
)

// Outputs identifies generated files in one immutable module. A Build can
// compare its own committed records and bytes without trusting an edited copy.
// The caller keeps the source open through the last comparison or publication.
type Outputs struct {
	// source opens regular files from the same commit as the output record.
	source outputSource
	// files holds the recorded digests, or nil for a pre-record module.
	files map[string]string
}

// outputSource opens only regular files, without following links.
type outputSource interface {
	ReadDir(string) ([]gomod.Entry, error)
	OpenFile(string) (io.ReadCloser, error)
}

// obsolete reports whether a previously generated file is safe to prune.
type obsolete func(previous map[string]string, name string, file io.Reader) (bool, error)

// outputRecord identifies the bytes that a later publication may remove.
type outputRecord struct {
	// GeneratedBy distinguishes this record from a project file at the same path.
	GeneratedBy string `json:"generated_by"`
	// Files maps each module-relative generator output to its SHA-256 digest.
	Files map[string]string `json:"files"`
}

// OutputsPath names the record exchanged with gen/. Callers commit it
// alongside generated files. It never grants permission to edit side outputs.
const OutputsPath = "gen/highbay_outputs.json"

// ReadOutputs reads a pinned module's output record for replay and verification.
// A missing record selects the older header evidence. A malformed record or an
// unreadable file stops the comparison. The caller owns source and closes it.
func ReadOutputs(source outputSource) (Outputs, error) {
	file, err := source.OpenFile(OutputsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return Outputs{source: source}, nil
	}
	if err != nil {
		return Outputs{}, err
	}
	files, err := decodeOutputs(file)
	return Outputs{source: source, files: files}, errors.Join(err, file.Close())
}

// Owns reports whether the module-relative file still has the bytes Highbay
// generated in this commit. Missing files and publication records are not
// generated payloads. An unreadable or nonregular entry fails the comparison.
func (o Outputs) Owns(name string) (bool, error) {
	digest, err := o.generatedDigest(name)
	return digest != "", err
}

// ownsCopy requires agreement between the pinned Build and the current bytes.
// A local record may withdraw permission to prune, but cannot grant it.
func (o Outputs) ownsCopy(previous map[string]string, name string, file io.Reader) (bool, error) {
	if previous != nil && previous[name] == "" {
		return false, nil
	}
	digest, err := o.generatedDigest(name)
	if err != nil || digest == "" || previous != nil && previous[name] != digest {
		return false, err
	}
	current, err := fileDigest(file)
	return current == digest, err
}

// generatedDigest returns an empty digest without positive evidence from
// this module. An embedded module owns its own generated files.
func (o Outputs) generatedDigest(name string) (_ string, err error) {
	if !generatedPath(name) || o.files != nil && o.files[name] == "" {
		return "", nil
	}
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		entries, err := o.source.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		for _, entry := range entries {
			if gomod.IsModuleManifest(entry.Name, entry.Type.IsDir()) {
				return "", nil
			}
		}
	}
	file, err := o.source.OpenFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if o.files != nil {
		owned, err := ownsOutput(o.files, name, file)
		if err != nil || !owned {
			return "", err
		}
		return o.files[name], nil
	}
	// Keep the exact bytes of a legacy output covered by the digest, including
	// data read ahead while looking for the header.
	hash := sha256.New()
	owned, err := legacyOutput(io.TeeReader(file, hash))
	if err != nil || !owned {
		return "", err
	}
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// generatedPath excludes publication metadata and paths outside gen/.
func generatedPath(name string) bool {
	return fs.ValidPath(name) && strings.HasPrefix(name, "gen/") &&
		!strings.ContainsAny(name, "\\\x00") && name != OutputsPath && name != ManifestPath &&
		!strings.HasPrefix(name, OutputsPath+"/") && !strings.HasPrefix(name, ManifestPath+"/")
}

// encodeOutputs uses sorted JSON keys and a stable, diffable representation.
func encodeOutputs(files map[string]string) ([]byte, error) {
	data, err := json.MarshalIndent(outputRecord{GeneratedBy: "highbay", Files: files}, "", "  ")
	return append(data, '\n'), err
}

// readOutputs opens the published record through held, no-follow handles.
func readOutputs(root *os.Root) (_ map[string]string, retErr error) {
	parent, err := openSideDir(root, "gen", false)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	file, _, err := openRegularSideEntry(parent, path.Base(OutputsPath))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", OutputsPath, err)
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	return decodeOutputs(file)
}

// decodeOutputs streams one entry at a time. Only the sorted, unique paths
// written by this publisher count as evidence that it owns a file.
func decodeOutputs(file io.Reader) (map[string]string, error) {
	decoder := json.NewDecoder(file)
	invalid := fmt.Errorf("%s is not a Highbay output record", OutputsPath)
	for _, want := range []json.Token{json.Delim('{'), "generated_by", "highbay", "files", json.Delim('{')} {
		if token, err := decoder.Token(); err != nil || token != want {
			return nil, invalid
		}
	}
	outputs := make(map[string]string)
	var last string
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || name <= last || !generatedPath(name) {
			return nil, invalid
		}
		var digest string
		if err := decoder.Decode(&digest); err != nil || len(digest) != sha256.Size*2 {
			return nil, invalid
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, invalid
		}
		outputs[name] = digest
		last = name
	}
	for range 2 {
		if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
			return nil, invalid
		}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid
	}
	return outputs, nil
}

// ownsOutput applies the same ownership rule to a staged publication and
// to a committed module. Once a record exists, a header alone is insufficient.
func ownsOutput(previous map[string]string, name string, file io.Reader) (bool, error) {
	if previous == nil {
		return legacyOutput(file)
	}
	digest, recorded := previous[name]
	if !recorded {
		return false, nil
	}
	current, err := fileDigest(file)
	return current == digest, err
}

// legacyOutput recognizes only Highbay's explicit marker or a Goa header
// that records Highbay as the generating command. Another generator's files
// can occupy the same directory, even when they also use Goa.
func legacyOutput(file io.Reader) (bool, error) {
	reader := bufio.NewReader(file)
	start, err := reader.ReadSlice('\n')
	if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch string(start) {
	case goMarker:
		return true, nil
	case "// Code generated by goa, DO NOT EDIT.\n", "// Code generated with goa, DO NOT EDIT.\n":
		// Both Go and protobuf headers must identify the generating command.
	default:
		return false, nil
	}
	command := false
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if command {
			return string(line) == "// $ highbay gen\n", nil
		}
		if !bytes.HasPrefix(line, []byte("//")) {
			return false, nil
		}
		command = string(line) == "// Command:\n"
	}
}

// walkGen opens every directory and file without following links. A special
// entry cannot be carried into the replacement tree or silently discarded.
// Visit each directory up to a nested module root before any of its files.
// Within a nested module all files belong to it. Finish each directory
// after its surviving children have determined whether it is still needed.
func walkGen(
	root *os.Root, dir string, nested bool, visit func(string, *os.File, bool) error,
	finishDir func(string, *os.File) error,
) (retErr error) {
	parent, err := openSideDir(root, dir, false)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	entries, err := parent.ReadDir(-1)
	if err != nil {
		return err
	}
	if !nested {
		// Look up go.mod on the held directory so the filesystem, including a
		// case-insensitive one, decides whether that name resolves here.
		var info unix.Stat_t
		err := unix.Fstatat(int(parent.Fd()), "go.mod", &info, unix.AT_SYMLINK_NOFOLLOW)
		switch {
		case err == nil:
			nested = gomod.IsModuleManifest("go.mod", info.Mode&unix.S_IFMT == unix.S_IFDIR)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("inspect %s/go.mod: %w", dir, err)
		}
		if err := visit(dir, nil, nested); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		name := dir + "/" + entry.Name()
		switch {
		case entry.IsDir():
			if err := walkGen(root, name, nested, visit, finishDir); err != nil {
				return err
			}
		case entry.Type().IsRegular():
			file, _, err := openRegularSideEntry(parent, entry.Name())
			if err != nil {
				return fmt.Errorf("open %s: %w", name, err)
			}
			if err := errors.Join(visit(name, file, nested), file.Close()); err != nil {
				return fmt.Errorf("read %s: %w", name, err)
			}
		default:
			return fmt.Errorf("%s: %w", name, ErrInvalidOutputTarget)
		}
	}
	if finishDir != nil {
		if err := finishDir(dir, parent); err != nil {
			return fmt.Errorf("preserve %s/: %w", dir, err)
		}
	}
	return nil
}

// keepUserFiles preserves files at any depth that Highbay has no evidence
// to remove. An edited obsolete output becomes a project file. An output
// still selected by this generation has already been staged for replacement.
func (s *genStage) keepUserFiles(
	root *os.Root, generated map[string][]byte, prune obsolete,
) error {
	previous, err := readOutputs(root)
	if err != nil {
		return err
	}
	return walkGen(root, "gen", false, func(name string, file *os.File, nested bool) error {
		if nested && file == nil {
			// No project file from this subtree has been copied yet. A staged
			// directory here means the parent would generate into another module.
			if _, err := s.dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
			return fmt.Errorf("%w: %s/go.mod starts a separate module in a generated path. Move the nested module or change the design before generating again", ErrInvalidOutputTarget, name)
		}
		_, replacing := generated[name]
		if replacing || name == ManifestPath || name == OutputsPath {
			if file == nil {
				return fmt.Errorf("%s is a directory: %w", name, ErrInvalidOutputTarget)
			}
			return nil
		}
		if file == nil {
			return nil
		}
		if !nested {
			owned, err := prune(previous, name, file)
			if err != nil || owned {
				return err
			}
		}
		info, err := projectAccess(file)
		if err != nil {
			return err
		}
		if err := s.dir.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
		return writeSynced(s.dir, name, io.NewSectionReader(file, 0, info.Size()), info)
	}, s.preserveDirectory)
}

// preserveDirectory covers gen itself, mixed packages already created for
// generated files, and any depth of project directories. A read-only parent
// would prevent cleanup of the old tree after the exchange.
func (s *genStage) preserveDirectory(name string, original *os.File) error {
	info, err := projectAccess(original)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o700 != 0o700 {
		return errors.New("generation needs a readable, writable and searchable directory")
	}
	staged, err := openSideDir(s.dir, name, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // The directory held only obsolete outputs.
	}
	if err != nil {
		return err
	}
	return errors.Join(preserveAccess(info, staged), staged.Close())
}
