// This file tests the evidence reader's paging and exact-target guarantees.
package controlplane

import (
	"encoding/json"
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
		}, func(f *genhighbay.SkepticFinding) ([]byte, error) { return json.Marshal(f.SkepticView) })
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
	const refreshReference = "read the overview or catalog again and use kind and reference from the same current row"
	t.Run("item reference recovery", func(t *testing.T) {
		wrongCollection := section
		wrongCollection.kind = "flows"
		for _, tc := range []struct {
			name      string
			section   designEvidenceSection
			reference string
			errorName string
			message   string
		}{
			{"malformed", section, "!", "unprocessable", "copy the item's reference exactly"},
			{"wrong kind", wrongCollection, want.Reference, "conflict", refreshReference},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := designContentPage(tc.section, &genhighbay.DesignEvidenceItem{
					Kind: tc.section.kind, Reference: tc.reference,
				}, 26)
				assertDesignEvidenceRefusal(t, err, tc.errorName, tc.message)
			})
		}
	})
	t.Run("item cursor recovery", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			cursor    *string
			errorName string
			message   string
		}{
			{"malformed", new("!"), "unprocessable", "pass next_cursor from the previous page"},
			{"catalog cursor", catalog.NextCursor, "conflict", "omit cursor to start this read again"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				selection := *want
				selection.Cursor = tc.cursor
				_, err := designContentPage(section, &selection, 26)
				assertDesignEvidenceRefusal(t, err, tc.errorName, tc.message)
			})
		}
	})

	page, err := designContentPage(section, want, 26)
	require.NoError(t, err)
	require.NotNil(t, page.NextCursor)
	total := page.TotalBytes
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
	assert.Len(t, body, total)
	var record designEvidenceRecord
	require.NoError(t, json.Unmarshal([]byte(body), &record))
	var value string
	require.NoError(t, json.Unmarshal(record.Value, &value))
	assert.Equal(t, original, value)
	assert.Equal(t, "finding_01", record.Key)
	assert.Equal(t, scope, record.Scope)

	want.Cursor = nil
	_, err = designContentPage(makeIndex("revision-2", first), want, 26)
	assertDesignEvidenceRefusal(t, err, "conflict", refreshReference)
	reordered := []*genhighbay.SkepticFinding{first[1], first[0], first[2]}
	reorderedSection := makeIndex("revision-1", reordered)
	_, err = designContentPage(reorderedSection, want, 26)
	assertDesignEvidenceRefusal(t, err, "conflict", refreshReference)
	_, err = designCatalogPage(reorderedSection, lookup, 235)
	assertDesignEvidenceRefusal(t, err, "conflict", "omit cursor to start this read again")

	fresh, err := designCatalogPage(reorderedSection, &genhighbay.DesignEvidenceCatalog{Kind: "findings", Scope: &scope}, 1024)
	require.NoError(t, err)
	require.Len(t, fresh.Items, len(reordered))
	current := fresh.Items[1]
	page, err = designContentPage(reorderedSection, &genhighbay.DesignEvidenceItem{
		Kind: current.Kind, Reference: current.Reference,
	}, 1024)
	require.NoError(t, err)
	assert.JSONEq(t, body, page.Text)

	page, err = designContentPage(section, want, 26)
	require.NoError(t, err)
	update := *first[0]
	update.SkepticView = changed
	want.Cursor = page.NextCursor
	updated := []*genhighbay.SkepticFinding{&update, first[1], first[2]}
	_, err = designContentPage(makeIndex("revision-1", updated), want, 26)
	assertDesignEvidenceRefusal(t, err, "conflict", "omit cursor to start this read again")

	// A normal relative path longer than the old cutoff fits the catalog.
	// When a smaller page can hold only a reference, the complete path or
	// service scope still arrives with the selected value.
	path := "docs/design/" + strings.Repeat("delivery-agreement/contract-examples/", 8) + "review.md"
	text := "Record the outcome exactly.\n"
	documents := textEvidence("documents", "markdown", map[string]string{path: text})
	list, err := designCatalogPage(documents, &genhighbay.DesignEvidenceCatalog{Kind: "documents"}, 1024)
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.NotNil(t, list.Items[0].Key)
	assert.Equal(t, path, *list.Items[0].Key)

	service := strings.Repeat("service-identifiers-", 20) + "refund"
	operations := evidenceSection("operations", []string{"Confirm refund"}, func(name string) designEvidenceEntry {
		return evidenceEntry("confirm", service, name)
	}, func(name string) ([]byte, error) { return json.Marshal(name) })
	for _, tc := range []struct {
		section    designEvidenceSection
		key, scope string
		value      string
	}{
		{documents, path, "", text},
		{operations, "confirm", service, "Confirm refund"},
	} {
		t.Run(string(tc.section.kind), func(t *testing.T) {
			list, err := designCatalogPage(tc.section, &genhighbay.DesignEvidenceCatalog{Kind: tc.section.kind}, 150)
			require.NoError(t, err)
			require.Len(t, list.Items, 1)
			assert.Nil(t, list.Items[0].Scope)
			if tc.section.kind == "documents" {
				assert.Nil(t, list.Items[0].Key)
			}
			query := &genhighbay.DesignEvidenceItem{
				Kind: tc.section.kind, Reference: list.Items[0].Reference,
			}
			var text strings.Builder
			for range 100 {
				page, err := designContentPage(tc.section, query, 37)
				require.NoError(t, err)
				text.WriteString(page.Text)
				query.Cursor = page.NextCursor
				if query.Cursor == nil {
					assert.Equal(t, page.TotalBytes, text.Len())
					break
				}
			}
			require.Nil(t, query.Cursor)
			var record designEvidenceRecord
			require.NoError(t, json.Unmarshal([]byte(text.String()), &record))
			var value string
			require.NoError(t, json.Unmarshal(record.Value, &value))
			assert.Equal(t, tc.key, record.Key)
			assert.Equal(t, tc.scope, record.Scope)
			assert.Equal(t, tc.value, value)
		})
	}
}

// assertDesignEvidenceRefusal checks the typed result and the caller's recovery action.
func assertDesignEvidenceRefusal(t *testing.T, err error, name, recovery string) {
	t.Helper()
	var serviceErr *goa.ServiceError
	require.ErrorAs(t, err, &serviceErr)
	assert.Equal(t, name, serviceErr.GoaErrorName())
	assert.Contains(t, strings.ToLower(serviceErr.Message), recovery)
}
