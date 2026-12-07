// This file checks the distinct rule scopes consumed by the Studio contract view.
package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goaexpr "goa.design/goa/v3/expr"
)

// TestStudioContractValuePreservesCollectionRules checks that a renderer can
// show field presence, collection size, and member constraints independently.
func TestStudioContractValuePreservesCollectionRules(t *testing.T) {
	t.Parallel()
	node := &goaexpr.UserTypeExpr{TypeName: "Node"}
	node.AttributeExpr = &goaexpr.AttributeExpr{
		Type: &goaexpr.Object{
			{Name: "children", Attribute: &goaexpr.AttributeExpr{
				Type: &goaexpr.Array{
					ElemType: &goaexpr.AttributeExpr{Type: node}, NonNullableElems: true,
				},
				Validation: &goaexpr.ValidationExpr{MinLength: new(0), MaxLength: new(5)},
			}},
			{Name: "counts", Attribute: &goaexpr.AttributeExpr{
				Type: &goaexpr.Map{
					KeyType: &goaexpr.AttributeExpr{
						Type: goaexpr.String, Validation: &goaexpr.ValidationExpr{Pattern: "^[a-z]+$"},
					},
					ElemType: &goaexpr.AttributeExpr{
						Type: goaexpr.Int, Validation: &goaexpr.ValidationExpr{Maximum: new(10.0)},
					},
				},
				Validation: &goaexpr.ValidationExpr{MinLength: new(1)},
				UserExamples: []*goaexpr.ExampleExpr{
					{Summary: "Initial count", Value: goaexpr.MapVal{"orders": 0}},
				},
			}},
			{Name: "active", Attribute: &goaexpr.AttributeExpr{Type: goaexpr.Boolean, DefaultValue: false}},
		},
		Validation: &goaexpr.ValidationExpr{Required: []string{"counts"}},
	}
	projector := studioContract{named: make(map[string]*studioNamedValue)}
	root := projector.value(&goaexpr.AttributeExpr{Type: node})
	require.NoError(t, projector.err)
	require.Len(t, projector.types(), 1)
	named := projector.types()[0]
	assert.Equal(t, root.TypeKey, &named.TypeKey)
	require.Len(t, named.Value.Fields, 3)
	children, counts, active := named.Value.Fields[0], named.Value.Fields[1], named.Value.Fields[2]
	assert.False(t, children.Required)
	assert.Equal(t, new(true), children.Value.NonNullableItems)
	assert.Equal(t, new(0), children.Value.Validation.MinLength)
	assert.Equal(t, new(5), children.Value.Validation.MaxLength)
	assert.Equal(t, root.TypeKey, children.Value.Item.TypeKey)
	assert.True(t, counts.Required)
	assert.Equal(t, new(1), counts.Value.Validation.MinLength)
	assert.Equal(t, new("^[a-z]+$"), counts.Value.Key.Validation.Pattern)
	assert.Equal(t, new(10.0), counts.Value.Value.Validation.Maximum)
	assert.Equal(t, []studioValueExample{
		{Summary: new("Initial count"), ValueJSON: `{"orders":0}`},
	}, counts.Value.Examples)
	assert.Equal(t, new("false"), active.Value.DefaultJSON)
	assert.Empty(t, active.Value.Examples)
}
