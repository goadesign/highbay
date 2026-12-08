// This file tests the gofmt form of a design file's version and its digest.
package designversion

import (
	"go/scanner"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCanonicalIsTheGofmtFormAndKeepsIt formats texts that differ from gofmt
// in layout, import order and line endings, and one already in gofmt form,
// and checks that each comes out as gofmt prints it, that formatting the
// result again changes nothing, and that its digest names that form.
func TestCanonicalIsTheGofmtFormAndKeepsIt(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "layout",
			src:  "package design\nvar   A=1\nfunc f( ) int {\nreturn  A}\n",
			want: "package design\n\nvar A = 1\n\nfunc f() int {\n\treturn A\n}\n",
		},
		{
			name: "import order",
			src:  "package design\n\nimport (\n\t\"strings\"\n\t\"fmt\"\n)\n\nvar _, _ = fmt.Sprint, strings.Cut\n",
			want: "package design\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nvar _, _ = fmt.Sprint, strings.Cut\n",
		},
		{
			name: "CRLF line ends",
			src:  "package design\r\n\r\nvar A = 1\r\n",
			want: "package design\n\nvar A = 1\n",
		},
		{
			name: "already in gofmt form",
			src:  "package design\n\nvar A = 1\n",
			want: "package design\n\nvar A = 1\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Canonical("design/types.go", tc.src)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			again, err := Canonical("design/types.go", got)
			require.NoError(t, err)
			assert.Equal(t, got, again, "the gofmt form is kept")
			assert.Equal(t, Version("design/types.go", tc.want), Version("design/types.go", got), "one gofmt form, one version")
		})
	}
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", Version("design/types.go", ""),
		"a version is named by the SHA-256 of its authored text")
}

// TestMarkdownGeneratedBlocksShareVersionAndRejectMalformed verifies that
// Highbay-generated blocks do not alter a Markdown document's authored version,
// authored prose edits do change its version, malformed markers are rejected,
// and CarryGeneratedMarkdown preserves head's generated blocks over agreed prose.
func TestMarkdownGeneratedBlocksShareVersionAndRejectMalformed(t *testing.T) {
	const path = "docs/design/index.md"
	base := "# System Design\n\n## Decision log\n\nKeep retries idempotent.\n"

	withReview, err := ReplaceGeneratedMarkdown(base, "verification", "## Review and verification\n\nApproved.", "")
	require.NoError(t, err)
	withBoth, err := ReplaceGeneratedMarkdown(withReview, "decisions", "### Assumptions\n\n- Single region.", "## Decision log\n")
	require.NoError(t, err)

	canonBase, err := Canonical(path, base)
	require.NoError(t, err)
	canonReview, err := Canonical(path, withReview)
	require.NoError(t, err)
	canonBoth, err := Canonical(path, withBoth)
	require.NoError(t, err)
	assert.Contains(t, canonBoth, "<!-- highbay:generated verification -->", "Canonical keeps valid blocks for display")
	assert.Equal(t, Version(path, canonBase), Version(path, canonReview), "appended verification block keeps same authored version")
	assert.Equal(t, Version(path, canonBase), Version(path, canonBoth), "anchored decisions block keeps same authored version")

	edited := "# System Design\n\n## Decision log\n\nKeep retries idempotent and bounded.\n"
	assert.NotEqual(t, Version(path, base), Version(path, edited), "authored prose change must produce a new version")

	carried, err := CarryGeneratedMarkdown(edited, withBoth)
	require.NoError(t, err)
	assert.Contains(t, carried, "Keep retries idempotent and bounded.")
	assert.Contains(t, carried, "## Review and verification")
	assert.Contains(t, carried, "### Assumptions")
	assert.Equal(t, Version(path, edited), Version(path, carried))

	for _, tc := range []struct {
		name string
		src  string
	}{
		{"unclosed block", "# Doc\n\n<!-- highbay:generated verification -->\nBody without close\n"},
		{"stray close", "# Doc\n\n<!-- /highbay:generated -->\n"},
		{"duplicate block", "# Doc\n\n<!-- highbay:generated verification -->\nA\n<!-- /highbay:generated -->\n<!-- highbay:generated verification -->\nB\n<!-- /highbay:generated -->\n"},
		{"nested block", "# Doc\n\n<!-- highbay:generated a -->\n<!-- highbay:generated b -->\n<!-- /highbay:generated -->\n<!-- /highbay:generated -->\n"},
		{"invalid name", "# Doc\n\n<!-- highbay:generated bad name -->\nA\n<!-- /highbay:generated -->\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Canonical(path, tc.src)
			require.Error(t, err)
		})
	}
}

// TestCanonicalNamesTheFileAndLineItCannotParse formats texts Go cannot parse
// as a whole source file and checks that the error names the file and line.
func TestCanonicalNamesTheFileAndLineItCannotParse(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "conflict markers",
			src:  "package design\n\n<<<<<<< draft\nvar A = 10\n=======\nvar A = 11\n>>>>>>> project folder\n",
			want: "design/types.go:3:1: expected declaration, found '<<'",
		},
		{
			name: "no package clause",
			src:  "var A = 1\n",
			want: "design/types.go:1:1: expected 'package', found 'var'",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Canonical("design/types.go", tc.src)
			assert.ErrorContains(t, err, tc.want)
			var list scanner.ErrorList
			assert.ErrorAs(t, err, &list)
			assert.Empty(t, got)
		})
	}
}
