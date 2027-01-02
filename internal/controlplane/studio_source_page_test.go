package controlplane

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageGoaSourceReadsSavedRevision follows Contracts into an older
// proposal after a later revision has saved a different version of the file.
func TestViewsPageGoaSourceReadsSavedRevision(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{})
	const file = "design/orders.go"
	const first = `package design

import . "goa.design/goa/v3/dsl"

var _ = Service("orders", func() {
	Method("Lookup", func() {})
})
`
	evaluated := baseStudioSystemEval()
	contract := evaluated.ServiceContracts[0]
	contract.ServiceKey = "orders"
	contract.Title = "Orders"
	contract.Methods = []*genhighbay.StudioMethod{{
		Name: "Lookup", Kind: "http", ExposureKey: "http/Lookup", DocSymbol: "orders.Lookup",
		Access: []*genhighbay.StudioContractAccess{}, Callers: []*genhighbay.StudioMethodCaller{}, Errors: []*genhighbay.StudioContractError{},
		Wire: &genhighbay.StudioMethodWire{
			Routes:        []*genhighbay.StudioMethodRoute{{Verb: "GET", Path: "/orders"}},
			RequestFields: []*genhighbay.StudioWireField{}, Responses: []*genhighbay.StudioWireResponse{},
		},
	}}
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("f", 32), "orders", evaluated,
		map[string]string{file: first})
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Record a new order.", &genhighbay.ProposeChangePayload{
		ChangeID: "orders", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	record, found, err := cp.cards.load(card.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	prior := record.revisionInForce()
	second := strings.Replace(first, `Method("Lookup"`, `Method("Find"`, 1)
	record.designCommit = saveDesignFixture(t, cp, map[string]string{
		"go.mod": "module example.com/studio\n",
		file:     second,
	})
	record.dependencyReview, err = fixtureDependencyChanges(
		cp, t.Context(), cp.currentWorkspaceDir(), record.designCommit, record.madeFrom,
	)
	require.NoError(t, err)
	next := *record.card
	next.RequestRevision, err = computeCanonicalRevisionWithEvidence(
		&next, record.owner, record.designCommit, record.designDeps, record.stories, nil, nil,
		record.dependencyReview, record.architectureReview.revisionIdentity(record.baselineCommit), record.madeFrom,
	)
	require.NoError(t, err)
	record.card = &next
	record.rememberDesign(prior)
	require.NoError(t, cp.cards.save(record))
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": prior.card.RequestRevision,
		"guide":         pageGuide,
		"wrongRevision": strings.Repeat("0", 64),
	}, `
const design = { change: input.change, revision: input.revision, version: "saved" };
const contracts = new URLSearchParams({ ...design, view: "contracts", service: "orders", exposure: "http/Lookup" });
const page = await openPage(origin, { link: input.link, search: "?" + contracts });
try {
  await until(() => page.$(".ct-pane"), "the saved contract did not open");
} catch (error) {
  throw new Error(error.message + ": " + page.status() + " " + page.text("main").slice(0, 500));
}
const source = page.$$(".ct-pane a").find((link) => link.textContent.trim() === "Source");
expect(source?.href.includes("method=Lookup"), "the contract did not address its exact Goa method");
expect(!page.requests.some(({ path }) => path === "/studio/source-index"), "Contracts fetched source before opening it");
source.click();
await until(() => page.$('.goa-source-line[data-selected="true"]')?.textContent.includes('Method("Lookup"'),
  "the saved contract did not jump to Lookup in the archived source");
expect(!page.text(".goa-source-code").includes('Method("Find"'), "current source replaced the archived source");
expect(!page.$(".goa-source textarea"), "the saved source was editable");

const savedAddress = page.win.location.search;
const reopened = await openPage(origin, { search: savedAddress, storage: page.win.localStorage });
await until(() => reopened.$('.goa-source-line[data-selected="true"]')?.textContent.includes('Method("Lookup"'),
  "the exact saved source did not open again");

const linkedRequest = page.requests.find(({ path }) => path === "/studio/source-index");
const readSource = async (change_id, request_revision) => page.win.fetch(origin + "/studio/source-index", {
  method: "POST", headers: { Authorization: linkedRequest.headers.Authorization, "Content-Type": "application/json" },
  body: JSON.stringify({ target: { type: "revision", value: { change_id, request_revision } } }),
});
const missing = await readSource(input.change, input.wrongRevision);
expect(missing.status === 409, "an unknown saved revision silently opened current source");
const unknown = await readSource("unknown-orders-change", input.revision);
expect(unknown.status === 404, "an unknown change did not return not found");
`)
}
