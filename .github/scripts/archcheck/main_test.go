package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchCheckRejectsViolationsAndAcceptsCleanSources(t *testing.T) {
	write := func(t *testing.T, root, rel, content string) {
		t.Helper()
		target := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	t.Run("clean repository passes", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "design/changes.go", `package design
var _ = Service("highbay", func() {
	Method("add_to_build", func() {})
})
var AddToBuildPayload = Type("AddToBuildPayload", func() {})
var LineItem = Type("LineItem", func() {})
var KnowledgeBase = Type("KnowledgeBase", func() {})
var SecurityContext = Type("SecurityContext", func() {})
var AgreementPlacement = Type("AgreementPlacement", func() {
	OneOf("from", "Where the agreement lives.", func() {
		TypeName("PlacementSource")
	})
})
`)
		write(t, root, "internal/project/team.go", `package project
import genhighbay "github.com/goadesign/highbay/gen/highbay"
type View = genhighbay.TeamSnapshot
`)
		write(t, root, "internal/project/team_availability.go", `package project
func roleAvailability(o observation) { o.present() }
`)
		write(t, root, "cmd/highbay/project_stop.go", `package main
func stopProjectAgents(s state) { s.RecordStoppedManagedTerminals(nil) }
`)
		write(t, root, "internal/project/views_browser_ux_test.go", `package project
import _ "github.com/goadesign/highbay/internal/uxplayer"
`)
		write(t, root, "internal/controlplane/internal/records/cards.go", `package records
import _ "github.com/goadesign/highbay/internal/abspath"
const evidenceDirectory = "evaluations"
func cardFileName(key string) string { return key + ".json" }
`)
		write(t, root, "internal/controlplane/repairs_store.go", `package controlplane
const statusPending = "pending"
func repairFileName(id string) string { return repairPrefix + id + ".json" }
`)
		write(t, root, "internal/controlplane/defer_proposal.go", `package controlplane
func (c *ControlPlane) deferProposal(r storedChangeCard) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cards.save(r)
}
func (c *ControlPlane) saveReportLocked(r storedChangeCard) error { return c.cards.save(r) }
`)
		write(t, root, "internal/project/terminal_test.go", `//go:build !windows

package project
import "testing"
func TestTerminalResize(t *testing.T) {}
`)
		write(t, root, "internal/uxplayer/cmd/uxpreview/main.go", `package main
import _ "github.com/goadesign/highbay/internal/uxplayer"
func main() {}
`)
		if err := checkDir(root); err != nil {
			t.Fatalf("expected clean tree to pass, got %v", err)
		}
	})

	cases := []struct {
		name string
		rel  string
		src  string
		want string
	}{
		{
			name: "saved records call agreement operations",
			rel:  "internal/controlplane/internal/records/cards.go",
			src:  "package records\nimport _ \"github.com/goadesign/highbay/internal/controlplane/internal/agreements\"\n",
			want: "saved records must not depend on control-plane operations",
		},
		{
			name: "evaluations folder named outside the records package",
			rel:  "internal/controlplane/card_evidence.go",
			src:  "package controlplane\nconst folder = \"evaluations\"\n",
			want: "only the records package may name the file of a saved card or evaluation",
		},
		{
			name: "staging file opened outside the records package",
			rel:  "internal/controlplane/cards.go",
			src:  "package controlplane\nfunc staging(dir string) string { return filepath.Join(dir, \"pending\") }\n",
			want: "only the records package may name the file of a saved card or evaluation",
		},
		{
			name: "card file name built from a hash",
			rel:  "internal/controlplane/brief_store.go",
			src:  "package controlplane\nfunc card(sum []byte) string { return hex.EncodeToString(sum) + \".json\" }\n",
			want: "only the records package may name the file of a saved card or evaluation",
		},
		{
			name: "card file name formatted from a hash",
			rel:  "internal/controlplane/brief_store.go",
			src:  "package controlplane\nfunc card(sum []byte) string { return fmt.Sprintf(\"%x.json\", sum) }\n",
			want: "only the records package may name the file of a saved card or evaluation",
		},
		{
			name: "card saved under the read lock and another owner's lock",
			rel:  "internal/controlplane/defer_proposal.go",
			src: "package controlplane\nfunc (c *ControlPlane) keep(r storedChangeCard) error {\n" +
				"\tc.mu.RLock()\n\tdefer c.mu.RUnlock()\n\tc.team.mu.Lock()\n\tdefer c.team.mu.Unlock()\n" +
				"\treturn c.cards.save(r)\n}\n",
			want: "defer_proposal.go:7: keep saves a card without the write lock",
		},
		{
			name: "card saved before the write lock",
			rel:  "internal/controlplane/skeptic_launch.go",
			src: "package controlplane\nfunc (c *ControlPlane) record(r storedChangeCard) error {\n" +
				"\terr := c.cards.saveAt(r, r.savedAt)\n\tc.mu.Lock()\n\tdefer c.mu.Unlock()\n\treturn err\n}\n",
			want: "skeptic_launch.go:3: record saves a card without the write lock",
		},
		{
			name: "control-plane package grows",
			rel:  "internal/controlplane/answers.go",
			src:  "package controlplane\n" + strings.Repeat("// line\n", controlPlaneLineCeiling),
			want: "put the new code in its own package under internal/",
		},
		{
			name: "work read overwrites saved questions",
			rel:  "internal/project/team_workers.go",
			src:  "package project\nfunc finish(s *State) { s.Record.PersonQuestions = nil }\n",
			want: "write saved person questions through their delivery owner",
		},
		{
			name: "work read replaces questions without committing delivery",
			rel:  "internal/project/person_questions.go",
			src:  "package project\nfunc receive(s *State) { s.savePersonQuestions(ctx, remaining) }\n",
			want: "write saved person questions through their delivery owner",
		},
		{
			name: "direct Chorus presence use outside role availability",
			rel:  "internal/project/team_workers.go",
			src:  "package project\nfunc start(o observation) { o.present() }\n",
			want: "use role availability to decide whether an agent can act",
		},
		{
			name: "managed session write outside stop",
			rel:  "cmd/highbay/status.go",
			src:  "package main\nfunc status(s state) { s.RecordStoppedManagedTerminals(nil) }\n",
			want: "only project stop and down may record CLI-managed terminal ends",
		},
		{
			name: "preposition-suffixed Goa type name",
			rel:  "design/build.go",
			src:  `package design` + "\n" + `var _ = Type("SetAsideChangeFrom", func() {})` + "\n",
			want: `Goa type "SetAsideChangeFrom" must be a domain noun`,
		},
		{
			name: "method-named non-envelope Goa type name",
			rel:  "design/build.go",
			src:  `package design` + "\n" + `var _ = Service("s", func() { Method("add_to_build", func() {}) })` + "\n" + `var _ = Type("AddToBuildBase", func() {})` + "\n",
			want: `Goa type "AddToBuildBase" must be a domain noun`,
		},
		{
			name: "container-suffixed Goa type name",
			rel:  "design/updates.go",
			src:  `package design` + "\n" + `var _ = Type("DesignUpdateItem", func() {})` + "\n",
			want: `Goa type "DesignUpdateItem" must be a domain noun`,
		},
		{
			name: "OneOf missing explicit TypeName",
			rel:  "design/union.go",
			src:  `package design` + "\n" + `var _ = Type("BuildRequest", func() { OneOf("base", "desc", func() {}) })` + "\n",
			want: `OneOf must declare an explicit domain TypeName(...)`,
		},
		{
			name: "unaliased generated package import",
			rel:  "internal/project/bad.go",
			src:  `package project` + "\n" + `import "github.com/goadesign/highbay/gen/highbay"` + "\n" + `var _ = highbay.TeamSnapshot{}` + "\n",
			want: `alias generated package "github.com/goadesign/highbay/gen/highbay" with a gen* prefix`,
		},
		{
			name: "handwritten http.NewRequest in internal domain package",
			rel:  "internal/project/http.go",
			src:  `package project` + "\n" + `import "net/http"` + "\n" + `func call() { _, _ = http.NewRequest("GET", "http://localhost", nil) }` + "\n",
			want: `call downstream services through generated clients instead of http.NewRequest`,
		},
		{
			name: "workspace selects saved merge history itself",
			rel:  "internal/controlplane/workspace_overview.go",
			src:  "package controlplane\nfunc workspaceOverview(state projectBuilds) int { return len(state.Finished) }\n",
			want: "read landed changes through projectBuilds.mergedAgreements",
		},
		{
			name: "drawing repair selects a finished target itself",
			rel:  "internal/controlplane/architecture_repair.go",
			src:  "package controlplane\nfunc (state projectBuilds) architectureRepairLanding() int { return len(state.Finished) }\n",
			want: "read landed changes through projectBuilds.landedTargets",
		},
		{
			name: "handwritten file over 1000 lines",
			rel:  "internal/project/bloated.go",
			src:  "package project\n" + strings.Repeat("// line\n", 1005),
			want: `exceeds 1000-line handwritten Go ceiling`,
		},
		{
			name: "handwritten file named like a generated one",
			rel:  "internal/project/bloated_gen.go",
			src:  "package project\n" + strings.Repeat("// line\n", 1005),
			want: `exceeds 1000-line handwritten Go ceiling`,
		},
		{
			name: "production code importing internal/uxplayer",
			rel:  "cmd/highbay/bad.go",
			src:  `package main` + "\n" + `import _ "github.com/goadesign/highbay/internal/uxplayer"` + "\n",
			want: `production code must not import development harness "github.com/goadesign/highbay/internal/uxplayer"`,
		},
		{
			name: "internal production package importing internal/uxplayer",
			rel:  "internal/project/bad.go",
			src:  `package project` + "\n" + `import _ "github.com/goadesign/highbay/internal/uxplayer"` + "\n",
			want: `production code must not import development harness "github.com/goadesign/highbay/internal/uxplayer"`,
		},
		{
			name: "browser-only test the browser job does not select",
			rel:  "internal/controlplane/views_plan_browser_test.go",
			src: "//go:build browser && linux\n\npackage controlplane\nimport tt \"testing\"\n" +
				"func TestViewsPageKeepsPlanReachable(t *tt.T) {}\n",
			want: "TestViewsPageKeepsPlanReachable compiles only with the browser tag",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, tc.rel, tc.src)
			err := checkDir(root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
