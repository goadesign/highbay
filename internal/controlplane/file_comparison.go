// This file reads bounded text and creates unified patches for browser file
// readers that have already established which versions they may show.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

// fileVersion is one bounded version. A present version can have omitted text.
type fileVersion struct {
	present bool
	text    []byte
	omitted genhighbay.FileTextOmission
}

// browserFileTextLimit bounds each file version or unified patch returned to
// the browser. A file response contains at most three such values.
const browserFileTextLimit = 64 << 10

// fileText turns the bounded bytes, absence or omission into the shared browser
// type used for any file version.
func (v fileVersion) fileText() *genhighbay.FileText {
	result := &genhighbay.FileText{}
	switch {
	case !v.present:
		result.Content.SetAbsent(&genhighbay.AbsentFile{})
	case v.omitted != "":
		result.Content.SetOmitted(v.omitted)
	default:
		result.Content.SetText(genhighbay.FileTextContentBranchText(v.text))
	}
	return result
}

// describeFileText preserves the original bytes only when they fit the browser
// response and can be represented as text.
func describeFileText(raw []byte) fileVersion {
	switch {
	case len(raw) > browserFileTextLimit:
		return fileVersion{present: true, omitted: "too_large"}
	case !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0:
		return fileVersion{present: true, omitted: "non_text"}
	default:
		return fileVersion{present: true, text: raw}
	}
}

// compareFileVersions computes Git hunks from two already bounded versions.
// Git reads only private, temporary inputs. The copy, index and object store
// are never written, and the input files are removed before this read returns.
func compareFileVersions(
	ctx context.Context, scratch string, before, after fileVersion,
) (_ *genhighbay.FilePatch, err error) {
	for _, version := range []fileVersion{before, after} {
		if version.omitted != "" {
			return omittedFilePatch(version.omitted), nil
		}
	}
	if bytes.Equal(before.text, after.text) {
		patch := &genhighbay.FilePatch{}
		patch.Content.SetMetadataOnly(&genhighbay.FileMetadataChange{})
		return patch, nil
	}
	dir, err := os.MkdirTemp(scratch, "browser-file-diff-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err := os.WriteFile(filepath.Join(dir, "before"), before.text, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "after"), after.text, 0o600); err != nil {
		return nil, err
	}
	cmd := gitread.Command(ctx, dir, "diff", "--no-index", "--no-ext-diff", "--no-textconv",
		"--no-color", "--word-diff=none", "--text", "--unified=3", "--", "before", "after")
	out := &cappedBuffer{limit: browserFileTextLimit}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, err
		}
	}
	if out.overflow {
		return omittedFilePatch("too_large"), nil
	}
	_, hunks, ok := strings.Cut(out.buf.String(), "\n@@ ")
	if !ok {
		return nil, errors.New("Git returned no hunks for the changed file")
	}
	patch := &genhighbay.FilePatch{}
	patch.Content.SetPatch(genhighbay.FilePatchContentBranchPatch("@@ " + hunks))
	return patch, nil
}

// unchangedFilePatch reports that the requested comparison has no changes.
func unchangedFilePatch() *genhighbay.FilePatch {
	patch := &genhighbay.FilePatch{}
	patch.Content.SetUnchanged(&genhighbay.UnchangedFile{})
	return patch
}

// omittedFilePatch preserves why an affected path has no displayable patch.
func omittedFilePatch(reason genhighbay.FileTextOmission) *genhighbay.FilePatch {
	patch := &genhighbay.FilePatch{}
	patch.Content.SetOmitted(reason)
	return patch
}
