// This test checks the notation issues returned by ordinary Studio evaluation.
package designeval

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval/designdoc"
)

// TestStudioC4Notation checks view membership, combined and deduplicated
// diagnostics, a corrected draft, and evaluation before a draft has views.
func TestStudioC4Notation(t *testing.T) {
	var document map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(c4NotationDesign), &document))
	for _, tc := range []struct {
		name  string
		views string
		want  map[string]string
	}{
		{
			name: "drawn issues use stable keys and view kinds",
			views: `{
				"systemContextViews": [{"key":"where-to-find-books","title":"Library and readers","softwareSystemId":"lib", "elements":[{"id":"lib"},{"id":"reader"},{"id":"registry"}],"relationships":[{"id":"r-open"},{"id":"r-check"}]}],
				"containerViews": [{"key":"lookup-parts","title":"How lookup works","softwareSystemId":"lib", "elements":[{"id":"reader"},{"id":"registry"},{"id":"catalog"},{"id":"database"},{"id":"deliveries"},{"id":"external-api"}],"relationships":[{"id":"r-open"},{"id":"r-request"},{"id":"r-registry"}]}],
				"dynamicViews": [{"key":"receipt","elements":[{"id":"unshown"}],"relationships":[{"id":"r-undrawn"}]}]
			}`,
			want: map[string]string{
				"visiting_reader":     `"Visiting reader" in System context and Services has no description. Add one sentence saying what it does.`,
				"reference_catalog":   `"Reference catalog" in Services has no description or technology. Add one sentence saying what it does and name its technology.`,
				"library_collections": `"Collections" in Services has no technology. Name its runtime, store, or stream technology.`,
				"loan_requested":      `Relationship Visiting reader to Reference catalog in Services has no label. Add a short phrase saying what happens in that direction.`,
			},
		},
		{
			name: "complete diagram with unspecified external protocol",
			views: `{
				"systemContextViews": [{"key":"context","softwareSystemId":"lib","elements":[{"id":"lib"},{"id":"registry"}],"relationships":[{"id":"r-check"}]}],
				"containerViews": [{"key":"services","softwareSystemId":"lib","elements":[{"id":"deliveries"},{"id":"external-api"}],"relationships":[{"id":"r-registry"}]}]
			}`,
			want: map[string]string{},
		},
		{
			name:  "missing indexed destination uses its identifier",
			views: `{"containerViews":[{"key":"services","softwareSystemId":"lib","elements":[{"id":"reader"}],"relationships":[{"id":"r-missing"}]}]}`,
			want: map[string]string{
				"visiting_reader": `"Visiting reader" in Services has no description. Add one sentence saying what it does.`,
				"r-missing":       `Relationship Visiting reader to missing-index-id in Services has no label. Add a short phrase saying what happens in that direction.`,
			},
		},
		{
			name:  "nothing drawn yet",
			views: `{"dynamicViews":[{"key":"same-title","title":"Services","elements":[{"id":"unshown"}],"relationships":[{"id":"r-undrawn"}]}]}`,
			want:  map[string]string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document["views"] = json.RawMessage(tc.views)
			raw, err := json.Marshal(document)
			require.NoError(t, err)
			result := &SystemEvaluation{Outcome: OutcomeSucceeded, ParsedDocs: designdoc.Parse(nil)}
			require.NoError(t, compileStudio(result, evaluatedDesign{ModelJSON: raw}, nil))
			got := map[string]string{}
			for _, issue := range result.Diagnostics {
				require.NotNil(t, issue.TargetKey)
				assert.Equal(t, "incomplete_c4_notation", issue.Code)
				assert.NotContains(t, got, *issue.TargetKey, "one issue per element or relationship")
				got[*issue.TargetKey] = issue.Message
			}
			assert.Equal(t, tc.want, got)
			if len(tc.want) > 0 {
				assert.Equal(t, OutcomeSucceededWithDiagnostics, result.Outcome)
			} else {
				assert.Equal(t, OutcomeSucceeded, result.Outcome)
			}
		})
	}
}

// c4NotationDesign includes two owned stores and an outside system with an
// intentionally unspecified technology. The views determine what is checked.
const c4NotationDesign = `{
	"name":"Research library",
	"model":{
		"people":[{"id":"reader","key":"visiting_reader","name":"Visiting reader","description":" \t ", "relationships":[
			{"id":"r-open","key":"visit","sourceId":"reader","destinationId":"lib","description":"Finds an archival edition"},
			{"id":"r-request","key":"loan_requested","sourceId":"reader","destinationId":"catalog","description":"  "},
			{"id":"r-missing","sourceId":"reader","destinationId":"missing-index-id","description":""}
		]}],
		"softwareSystems":[
			{"id":"lib","key":"library","name":"Library","description":"Makes archived editions available.","relationships":[
				{"id":"r-check","sourceId":"lib","destinationId":"registry","description":"Checks reader membership"}
			],"containers":[
				{"id":"catalog","key":"reference_catalog","name":"Reference catalog","technology":" \n"},
				{"id":"database","key":"library_collections","name":"Collections","description":"Keeps available editions."},
				{"id":"deliveries","name":"Reading slots","description":"Records reserved reading times.","technology":"PostgreSQL","relationships":[
					{"id":"r-registry","sourceId":"deliveries","destinationId":"external-api","description":"Checks eligibility"}
				]},
				{"id":"unshown","name":"Offsite index","relationships":[{"id":"r-undrawn","sourceId":"unshown","destinationId":"external-api","description":""}]}
			]},
			{"id":"registry","name":"Reader registry","location":"External","description":"Keeps membership records.","containers":[
				{"id":"external-api","name":"Membership lookup","description":"Returns the active membership."}
			]}
		]
	}
}`
