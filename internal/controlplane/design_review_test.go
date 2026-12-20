// This file tests the evidence reader's paging and exact-target guarantees.
package controlplane

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestDesignEvidenceContinuation opens a scoped item and checks that a later
// page cannot switch revisions, items or versions of the same review finding.
func TestDesignEvidenceContinuation(t *testing.T) {
	t.Parallel()
	original := strings.Repeat("Check the saved revision ✓ before asking for approval.\n", 4)
	changed := strings.Replace(original, "saved", "other", 1)
	first := []*genhighbay.SkepticFinding{
		{ID: "finding_01", Title: "Record the check", SkepticView: original},
		{ID: "finding_02", Title: "Read the refusal", SkepticView: "Read the refusal first."},
		{ID: "finding_03", Title: "Confirm storage", SkepticView: "Read the owned record."},
	}
	makeIndex := func(revision string, findings []*genhighbay.SkepticFinding) designEvidenceSection {
		section := evidenceSection("findings", findings, func(f *genhighbay.SkepticFinding) designEvidenceEntry {
			return evidenceEntry(f.ID, "refunds", f.Title)
		}, func(f *genhighbay.SkepticFinding) ([]byte, error) { return []byte(f.SkepticView), nil })
		return bindDesignEvidence([]designEvidenceSection{section}, "change-1", revision, "")[0]
	}
	scope := "refunds"
	lookup := &genhighbay.DesignEvidenceCatalog{Kind: "findings", Scope: &scope}
	section := makeIndex("revision-1", first)
	catalog, err := designCatalogPage(section, lookup, 235)
	require.NoError(t, err)
	require.Len(t, catalog.Items, 1)
	require.NotNil(t, catalog.NextCursor)
	require.NotNil(t, catalog.Items[0].Key)
	assert.Equal(t, "finding_01", *catalog.Items[0].Key)
	lookup.Cursor = catalog.NextCursor
	second, err := designCatalogPage(section, lookup, 235)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	assert.Equal(t, "finding_02", *second.Items[0].Key)
	lookup.Cursor = second.NextCursor
	third, err := designCatalogPage(section, lookup, 235)
	require.NoError(t, err)
	require.Len(t, third.Items, 1)
	assert.Equal(t, "finding_03", *third.Items[0].Key)
	assert.Nil(t, third.NextCursor)

	want := &genhighbay.DesignEvidenceItem{Kind: "findings", Reference: catalog.Items[0].Reference}
	page, err := designContentPage(section, want, 26)
	require.NoError(t, err)
	require.NotNil(t, page.NextCursor)
	assert.Equal(t, len(original), page.TotalBytes)
	body := page.Text
	for range len(original) {
		if page.NextCursor == nil {
			break
		}
		want.Cursor = page.NextCursor
		page, err = designContentPage(section, want, 26)
		require.NoError(t, err)
		require.NotEmpty(t, page.Text)
		body += page.Text
	}
	require.Nil(t, page.NextCursor)
	assert.Equal(t, original, body)

	want.Cursor = nil
	_, err = designContentPage(makeIndex("revision-2", first), want, 26)
	assertDesignEvidenceConflict(t, err)
	reordered := []*genhighbay.SkepticFinding{first[1], first[0], first[2]}
	_, err = designContentPage(makeIndex("revision-1", reordered), want, 26)
	assertDesignEvidenceConflict(t, err)
	_, err = designCatalogPage(makeIndex("revision-1", reordered), lookup, 235)
	assertDesignEvidenceConflict(t, err)

	page, err = designContentPage(section, want, 26)
	require.NoError(t, err)
	update := *first[0]
	update.SkepticView = changed
	want.Cursor = page.NextCursor
	updated := []*genhighbay.SkepticFinding{&update, first[1], first[2]}
	_, err = designContentPage(makeIndex("revision-1", updated), want, 26)
	assertDesignEvidenceConflict(t, err)
}

// assertDesignEvidenceConflict checks the explicit recovery path for stale references.
func assertDesignEvidenceConflict(t *testing.T, err error) {
	t.Helper()
	var serviceErr *goa.ServiceError
	require.ErrorAs(t, err, &serviceErr)
	assert.Equal(t, "conflict", serviceErr.GoaErrorName())
	assert.Contains(t, serviceErr.Message, "reopen the index")
}
