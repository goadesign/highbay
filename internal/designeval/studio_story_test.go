// This file verifies that evaluating multi-Story designs preserves each Area's
// and Flow's enclosing Story name on StudioArea and StudioFlow records.
package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

func TestEvaluateSystemPopulatesEnclosingStoryNames(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	authored := map[string]string{
		"design/design.go": `package design

import (
	_ "example.com/library/design/stories"
	_ "example.com/library/diagram/model"
	_ "example.com/library/services/catalog/design"
	. "goa.design/goa/v3/dsl"
)

var _ = API("library", func() {
	Title("Library")
})
`,
		"services/catalog/design/design.go": `package design

import . "goa.design/goa/v3/dsl"

var CatalogService = Service("catalog", func() {
	Description("Finds and reserves catalog copies.")
	Method("search", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			GET("/search")
			Response(StatusOK)
		})
	})
	Method("reserve", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			POST("/reserve")
			Response(StatusOK)
		})
	})
})
`,
		"diagram/model/model.go": `package model

import (
	catalogdesign "example.com/library/services/catalog/design"
	. "goa.design/model/dsl"
)

var _ = Design("Library", "Multi-story test system.", func() {
	Sys := SoftwareSystem("Library", "Manages books and loans.", func() {
		Key("library")
		Container(catalogdesign.CatalogService, "Catalog", func() {
			Key("catalog")
		})
	})
	Person("Member", "Searches and borrows books.", func() {
		Key("member")
		Uses("Library/Catalog", "Searches and reserves books", "HTTP", func() {
			Key("member_catalog")
			Transport("http")
			Calls("search", "reserve")
		})
	})
	Views(func() {
		ContainerView(Sys, "services", "Services", func() {
			AddAll()
		})
	})
})
`,
		"docs/design/index.md":   "# Library\n\nCatalog discovery and member loan flows.\n",
		"docs/design/catalog.md": "# Catalog\n\n@service:catalog finds and reserves catalog copies.\n",
		"design/stories/stories.go": `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("  Catalog discovery  ", func() {
	Actor("member", "Member")
	Area("catalog_search", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("search_catalog", "Search the catalog", func() {
		Trigger("ask", "member", "Ask for a title", func() {
			InArea("catalog_search")
			Calls("catalog", "search")
		})
		Happens("show", "Show matching copies", func() {
			After("ask")
			InArea("catalog_search")
			AsOutcome()
		})
	})
})

var _ = Story("Member loans", func() {
	Actor("member", "Member")
	Area("loan_catalog", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("reserve_copy", "Reserve a copy", func() {
		Trigger("pick", "member", "Pick an available copy", func() {
			InArea("loan_catalog")
			Calls("catalog", "reserve")
		})
		Happens("held", "Hold the copy for pickup", func() {
			After("pick")
			InArea("loan_catalog")
			AsOutcome()
		})
	})
})
`,
	}

	files := make(map[string]string, len(authored)+1)
	for k, v := range authored {
		files[k] = v
	}
	files["go.mod"] = "module example.com/library\n\ngo 1.24\n\nrequire (\n" +
		"\tgithub.com/goadesign/highbay/story " + testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story") + "\n" +
		"\tgoa.design/goa-ai " + testmodule.HighbayVersion(t, "goa.design/goa-ai") + "\n" +
		"\tgoa.design/goa/v3 " + testmodule.HighbayVersion(t, "goa.design/goa/v3") + "\n" +
		"\tgoa.design/model " + testmodule.HighbayVersion(t, "goa.design/model") + "\n" +
		")\n"
	tidied := testmodule.Tidy(t, files)
	manifests := map[string]string{
		"go.mod": tidied["go.mod"],
		"go.sum": tidied["go.sum"],
	}

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	for _, d := range sysEval.Diagnostics {
		t.Errorf("%s: %s", d.Code, d.Message)
	}
	assert.Equal(t, OutcomeSucceeded, sysEval.Outcome)
	assert.Empty(t, sysEval.Diagnostics)

	areaStories := make(map[string]string, len(sysEval.Areas))
	for _, area := range sysEval.Areas {
		areaStories[area.Key] = area.Story
	}
	assert.Equal(t, map[string]string{
		"catalog_search": "Catalog discovery",
		"loan_catalog":   "Member loans",
	}, areaStories, "each StudioArea must retain its enclosing Story name")

	flowStories := make(map[string]string, len(sysEval.Flows))
	for _, flow := range sysEval.Flows {
		flowStories[flow.Key] = flow.Story
	}
	assert.Equal(t, map[string]string{
		"search_catalog": "Catalog discovery",
		"reserve_copy":   "Member loans",
	}, flowStories, "each StudioFlow must retain its enclosing Story name")

	require.Len(t, sysEval.ServiceContracts, 1)
	assert.Equal(t, []string{"catalog_search", "loan_catalog"}, sysEval.ServiceContracts[0].AreaKeys)

	t.Run("blank_story_name_rejected", func(t *testing.T) {
		badAuthored := make(map[string]string, len(authored))
		for k, v := range authored {
			badAuthored[k] = v
		}
		badAuthored["design/stories/stories.go"] = `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("   ", func() {
	Actor("member", "Member")
	Area("catalog_search", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("search_catalog", "Search the catalog", func() {
		Trigger("ask", "member", "Ask for a title", func() {
			InArea("catalog_search")
			Calls("catalog", "search")
		})
		Happens("show", "Show matching copies", func() {
			After("ask")
			InArea("catalog_search")
			AsOutcome()
		})
	})
})
`
		_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: badAuthored, Manifests: manifests})
		require.Error(t, err)
		assert.ErrorContains(t, err, "Story name must not be empty")
	})
}
