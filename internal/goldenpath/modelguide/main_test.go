package main

import (
	"os"
	"strings"
	"testing"

	"goa.design/model/skills"
)

// TestGeneratedGuideMatchesPinnedModel catches pin changes and edits to the
// generated resource. The generator also rejects missing section boundaries.
func TestGeneratedGuideMatchesPinnedModel(t *testing.T) {
	t.Parallel()
	want, err := renderGuide(skills.WritingModelDiagrams())
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../" + guidePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatal("run go generate ./internal/goldenpath to regenerate the Model writing guide")
	}
	if !strings.Contains(want, "DynamicView(") || !strings.Contains(want, "Link(") ||
		!strings.Contains(want, "Order(") || !strings.Contains(want, "Note(") {
		t.Fatal("the guide must retain the pinned instructions for dynamic views")
	}
}
