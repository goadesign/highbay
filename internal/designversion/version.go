// Package designversion owns the versions of a design file: Go files under
// design/ and Markdown specifications under docs/design/. A Go file's canonical
// text is its gofmt form; a Markdown file's canonical text is LF-normalized
// UTF-8 with strictly validated Highbay generated-block markers.
//
// A file's version name (Version) is the lowercase hexadecimal SHA-256 of its
// authored text: gofmt output for Go files, and authored Markdown with valid
// Highbay generated blocks omitted for docs/design/*.md. Two Markdown texts
// that differ only in valid Highbay generated blocks share the same version
// name, while any edit to authored prose or any malformed generated marker
// produces a refusal or distinct version.
//
// Around that form the package reads the guide's draft as a refresh
// evaluates it (ReadDraft), merges a design change made outside Highbay into
// the draft's text of one file (MergeFile), manages Highbay generated blocks
// in docs/design/*.md, and finds the modules a builder's go.mod lacks to build
// a design as it was evaluated (Requirements, MissingModules).
package designversion

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
)

// Canonical returns src, the text of the authored design file at path, in its
// canonical form: gofmt output for Go source files, or LF-normalized UTF-8 for
// Markdown specifications under docs/design/ with all Highbay generated-block
// markers validated. A Go file that cannot parse as a whole source file
// starting with its package clause is refused with the parser's
// scanner.ErrorList naming path, line, and column; a Markdown file with
// malformed, unclosed, nested, or duplicate generated markers is refused.
func Canonical(path, src string) (string, error) {
	if strings.HasSuffix(path, ".md") {
		normalized := strings.ReplaceAll(src, "\r\n", "\n")
		if _, err := ParseGeneratedBlocks(normalized); err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		return normalized, nil
	}
	_, text, err := parseCanonical(token.NewFileSet(), path, src)
	return text, err
}

// AuthoredText returns the authored design text of path that Version hashes:
// gofmt output for Go files, and authored Markdown with validated Highbay
// generated blocks omitted for Markdown files.
func AuthoredText(path, src string) (string, error) {
	if strings.HasSuffix(path, ".md") {
		authored, err := StripGeneratedMarkdown(src)
		if err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
		return authored, nil
	}
	return Canonical(path, src)
}

// Version returns the version name of path at text: the lowercase hexadecimal
// SHA-256 of its authored form. For Go files this hashes text directly (expecting
// canonical gofmt form from Canonical); for Markdown files it omits validated
// Highbay generated blocks so server-generated review and assumption blocks do
// not create a distinct authored version.
//
// Version remains total so callers such as update_draft recovery can hash
// unvalidated conflict text. If Markdown markers are malformed, hashing the
// LF-normalized raw text is safe because the malformed marker bytes stay in the
// input and cannot match any valid stripped authored document, while Canonical
// and AuthoredText reject malformed markers at every validated boundary.
func Version(path, text string) string {
	hashed := text
	if strings.HasSuffix(path, ".md") {
		if authored, err := StripGeneratedMarkdown(text); err == nil {
			hashed = authored
		} else {
			hashed = strings.ReplaceAll(text, "\r\n", "\n")
		}
	}
	sum := sha256.Sum256([]byte(hashed))
	return hex.EncodeToString(sum[:])
}

// parseCanonical parses src, the text of the Go source file named name, as a
// whole file into fset and returns its syntax tree, whose positions are the
// lines and columns of src as written, together with src in gofmt form. A
// text Go cannot parse is the parser's scanner.ErrorList, naming name, line
// and column.
func parseCanonical(fset *token.FileSet, name, src string) (*ast.File, string, error) {
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, "", err
	}
	// format.Source prints a whole file exactly as gofmt does, imports sorted
	// and nothing simplified. It would also format a list of declarations or
	// statements without a package clause; the parse above refuses those.
	formatted, err := format.Source([]byte(src))
	if err != nil {
		return nil, "", fmt.Errorf("format %s: %w", name, err)
	}
	return file, string(formatted), nil
}
