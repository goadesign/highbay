// This file formats concise, rune-bounded plain-English Before and After
// summaries for StudioChangeItem diffs across flows, decisions, examples,
// service contracts, agent tools, Pulse topology, and Markdown specifications.
package controlplane

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// jsonSchemaSummaryView decodes the top-level fields and local definitions of
	// an evaluated Goa or Goa-AI JSON Schema needed for human-readable summaries.
	jsonSchemaSummaryView struct {
		// Ref is a local JSON Pointer reference ("#/definitions/..." or "#/$defs/...").
		Ref string `json:"$ref"`
		// Definitions holds Goa draft-04/07 named type schemas.
		Definitions map[string]jsonSchemaSummaryView `json:"definitions"`
		// Defs holds Goa-AI draft 2020-12 named type schemas.
		Defs map[string]jsonSchemaSummaryView `json:"$defs"`
		// Type is the JSON Schema primitive or container type ("object", "array", "string", etc.).
		Type string `json:"type"`
		// Properties maps object field names to nested JSON Schema definitions.
		Properties map[string]jsonSchemaFieldView `json:"properties"`
		// Required lists required object field names.
		Required []string `json:"required"`
		// Items describes array element schemas when Type is "array".
		Items *jsonSchemaFieldView `json:"items"`
		// MinLength is the minimum string length constraint when positive.
		MinLength *int `json:"minLength"`
		// MaxLength is the maximum string length constraint when positive.
		MaxLength *int `json:"maxLength"`
		// Minimum is the minimum numeric bound when present.
		Minimum *float64 `json:"minimum"`
		// Maximum is the maximum numeric bound when present.
		Maximum *float64 `json:"maximum"`
		// Pattern is the regular expression constraint when non-empty.
		Pattern string `json:"pattern"`
		// Enum lists allowed literal values when constrained.
		Enum []any `json:"enum"`
	}

	// jsonSchemaFieldView decodes one property or array element schema.
	jsonSchemaFieldView struct {
		// Ref is a local JSON Pointer reference when the field points to a named type.
		Ref string `json:"$ref"`
		// Type is the JSON Schema type name.
		Type string `json:"type"`
		// Items describes nested array items when Type is "array".
		Items *jsonSchemaFieldView `json:"items"`
		// MinLength is the minimum string length constraint when positive.
		MinLength *int `json:"minLength"`
		// MaxLength is the maximum string length constraint when positive.
		MaxLength *int `json:"maxLength"`
		// Minimum is the minimum numeric bound when present.
		Minimum *float64 `json:"minimum"`
		// Maximum is the maximum numeric bound when present.
		Maximum *float64 `json:"maximum"`
		// Pattern is the regular expression constraint when non-empty.
		Pattern string `json:"pattern"`
		// Enum lists allowed literal values when constrained.
		Enum []any `json:"enum"`
	}

	// methodDeclarationView decodes compiler-emitted Service:<svc>/Method:<m> JSON.
	methodDeclarationView struct {
		// Description is the method description when declared.
		Description string `json:"description"`
		// Payload is the request schema wrapper (or raw schema in compact fixtures).
		Payload json.RawMessage `json:"payload"`
		// StreamingPayload is the client-stream schema wrapper when declared.
		StreamingPayload json.RawMessage `json:"streaming_payload"`
		// Result is the response schema wrapper.
		Result json.RawMessage `json:"result"`
		// StreamingResult is the server-stream schema wrapper when declared.
		StreamingResult json.RawMessage `json:"streaming_result"`
		// Errors lists declared method errors.
		Errors []struct {
			// Name is the Goa error name.
			Name string `json:"name"`
		} `json:"errors"`
	}

	// typeDeclarationView decodes compiler-emitted Type:<Name> JSON for Pulse payloads.
	typeDeclarationView struct {
		// Name is the Goa user type name.
		Name string `json:"name"`
		// Schema is the evaluated schema wrapper of the type.
		Schema json.RawMessage `json:"schema"`
	}
)

const (
	// maxStudioChangeSummaryRunes bounds StudioChangeItem.Before and After well
	// inside the Goa contract's MaxLength(2000) while keeping UI lines readable.
	maxStudioChangeSummaryRunes = 600
	// maxMarkdownDiffLines bounds exact LCS table allocation on Markdown files.
	maxMarkdownDiffLines = 400
	// maxMarkdownExcerptLines caps how many changed lines join into one excerpt.
	maxMarkdownExcerptLines = 4
)

// studioChangeBeforeAfter computes rune-bounded Before and After strings for
// one StudioChangeItem, preferring concise primary summaries and falling back
// to secondary schema/step details when primary summaries match.
func studioChangeBeforeAfter(
	beforeEntry, afterEntry *studioDiffEntry,
	changeKind, displayTitle string,
) (beforeText, afterText string) {
	switch changeKind {
	case "added":
		if afterEntry == nil {
			return "", ""
		}
		if afterEntry.kind == "doc" {
			return "", truncateStudioChangeSummary(summarizeSingleMarkdownDoc(afterEntry.docText))
		}
		if s := truncateStudioChangeSummary(afterEntry.summary); s != "" && s != displayTitle {
			return "", s
		}
		if d := truncateStudioChangeSummary(afterEntry.detail); d != "" && d != displayTitle {
			return "", d
		}
		return "", ""

	case "removed":
		if beforeEntry == nil {
			return "", ""
		}
		if beforeEntry.kind == "doc" {
			return truncateStudioChangeSummary(summarizeSingleMarkdownDoc(beforeEntry.docText)), ""
		}
		if s := truncateStudioChangeSummary(beforeEntry.summary); s != "" && s != displayTitle {
			return s, ""
		}
		if d := truncateStudioChangeSummary(beforeEntry.detail); d != "" && d != displayTitle {
			return d, ""
		}
		return "", ""

	case "changed":
		if beforeEntry == nil || afterEntry == nil {
			return "", ""
		}
		if afterEntry.kind == "doc" {
			rem, add := diffMarkdownExcerpt(beforeEntry.docText, afterEntry.docText)
			return truncateStudioChangeSummary(rem), truncateStudioChangeSummary(add)
		}
		bSum := truncateStudioChangeSummary(beforeEntry.summary)
		aSum := truncateStudioChangeSummary(afterEntry.summary)
		if bSum != aSum {
			return bSum, aSum
		}
		bDet := truncateStudioChangeSummary(beforeEntry.detail)
		aDet := truncateStudioChangeSummary(afterEntry.detail)
		if bDet != aDet {
			return bDet, aDet
		}
		if beforeEntry.title != afterEntry.title {
			return truncateStudioChangeSummary(beforeEntry.title), truncateStudioChangeSummary(afterEntry.title)
		}
		return "", ""
	}
	return "", ""
}

// truncateStudioChangeSummary trims whitespace and truncates s to at most
// maxStudioChangeSummaryRunes Unicode code points without splitting UTF-8 runes.
func truncateStudioChangeSummary(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if utf8.RuneCountInString(trimmed) <= maxStudioChangeSummaryRunes {
		return trimmed
	}
	runes := []rune(trimmed)
	return strings.TrimSpace(string(runes[:maxStudioChangeSummaryRunes-1])) + "…"
}

// summarizeStudioArea formats container placement, owned state, and description.
func summarizeStudioArea(area *genhighbay.StudioAreaItem) string {
	var parts []string
	if area.ContainerKey != nil && *area.ContainerKey != "" {
		parts = append(parts, "in "+*area.ContainerKey)
	}
	if len(area.OwnedState) > 0 {
		parts = append(parts, "state: "+strings.Join(area.OwnedState, ", "))
	}
	if area.Description != nil && strings.TrimSpace(*area.Description) != "" {
		parts = append(parts, strings.TrimSpace(*area.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioFlow formats step/branch structure and completion state.
func summarizeStudioFlow(flow *genhighbay.StudioFlowItem) string {
	stepKeys := make([]string, 0, len(flow.Steps))
	for _, st := range flow.Steps {
		if st != nil && st.Key != "" {
			stepKeys = append(stepKeys, st.Key)
		}
	}
	var parts []string
	if len(stepKeys) > 0 {
		parts = append(parts, fmt.Sprintf("%d steps (%s)", len(stepKeys), strings.Join(stepKeys, " -> ")))
	} else {
		parts = append(parts, "0 steps")
	}
	if len(flow.Branches) > 0 {
		parts = append(parts, fmt.Sprintf("%d branches", len(flow.Branches)))
	}
	if !flow.Complete {
		parts = append(parts, "unfinished")
	}
	if flow.Description != nil && strings.TrimSpace(*flow.Description) != "" {
		parts = append(parts, strings.TrimSpace(*flow.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioStep formats step kind, area/agent placement, summary, and contract operations.
func summarizeStudioStep(step *genhighbay.StudioFlowStepItem) string {
	var parts []string
	head := step.Kind
	if step.AreaKey != nil && *step.AreaKey != "" {
		head += " in " + *step.AreaKey
	}
	if step.ByAgent != nil && *step.ByAgent != "" {
		head += " by " + *step.ByAgent
	}
	parts = append(parts, head+": "+strings.TrimSpace(step.Summary))
	if len(step.After) > 0 {
		parts = append(parts, "after "+strings.Join(step.After, ", "))
	}
	var ops []string
	for _, call := range step.Calls {
		if call != nil {
			ops = append(ops, call.ServiceKey+"."+call.Operation)
		}
	}
	for _, pub := range step.Publishes {
		if pub != nil {
			ops = append(ops, "publishes "+pub.StreamKey+"."+pub.Topic)
		}
	}
	for _, disp := range step.Dispatches {
		if disp != nil {
			ops = append(ops, "dispatches "+disp.PoolKey+"."+disp.JobType)
		}
	}
	for _, proc := range step.Processes {
		if proc != nil {
			ops = append(ops, "processes "+proc.PoolKey+"."+proc.JobType)
		}
	}
	if len(ops) > 0 {
		parts = append(parts, strings.Join(ops, ", "))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioStepDetail formats secondary step attributes (confirmation, outcome, branch, context, description).
func summarizeStudioStepDetail(step *genhighbay.StudioFlowStepItem) string {
	var parts []string
	if step.BranchLabel != nil && *step.BranchLabel != "" {
		parts = append(parts, "branch: "+*step.BranchLabel)
	}
	if step.When != nil && *step.When != "" {
		parts = append(parts, "when: "+*step.When)
	}
	if step.Sees != nil && strings.TrimSpace(*step.Sees) != "" {
		parts = append(parts, "sees: "+strings.TrimSpace(*step.Sees))
	}
	if step.RequiresConfirmation {
		parts = append(parts, "requires confirmation")
	}
	if step.IsOutcome {
		parts = append(parts, "outcome")
	}
	if step.Description != nil && strings.TrimSpace(*step.Description) != "" {
		parts = append(parts, strings.TrimSpace(*step.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioBranch formats the ordered step keys of an alternative branch.
func summarizeStudioBranch(br *genhighbay.StudioFlowBranchItem) string {
	if len(br.StepKeys) == 0 {
		return "no steps"
	}
	return "steps: " + strings.Join(br.StepKeys, " -> ")
}

// summarizeStudioDecision formats the prompt and declared option labels/markers.
func summarizeStudioDecision(dec *genhighbay.StudioDecisionItem) string {
	opts := make([]string, 0, len(dec.Options))
	for _, opt := range dec.Options {
		if opt == nil || opt.Label == "" {
			continue
		}
		label := opt.Label
		switch {
		case opt.Draft:
			label += " [draft]"
		case opt.NoStructuralChange:
			label += " [no structural change]"
		case len(opt.Deltas) > 0:
			label += fmt.Sprintf(" (%d deltas)", len(opt.Deltas))
		}
		opts = append(opts, label)
	}
	var parts []string
	if strings.TrimSpace(dec.Prompt) != "" {
		parts = append(parts, strings.TrimSpace(dec.Prompt))
	}
	if len(opts) > 0 {
		parts = append(parts, "options: "+strings.Join(opts, " | "))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioDecisionDetail formats step anchor, linked finding, architect view, and option tradeoffs.
func summarizeStudioDecisionDetail(dec *genhighbay.StudioDecisionItem) string {
	var parts []string
	if dec.StepKey != nil && *dec.StepKey != "" {
		parts = append(parts, "step: "+*dec.StepKey)
	}
	if dec.AddressesFindingID != nil && *dec.AddressesFindingID != "" {
		parts = append(parts, "addresses: "+*dec.AddressesFindingID)
	}
	if dec.ArchitectView != nil && strings.TrimSpace(*dec.ArchitectView) != "" {
		parts = append(parts, "architect: "+strings.TrimSpace(*dec.ArchitectView))
	}
	for _, opt := range dec.Options {
		if opt == nil || opt.Label == "" {
			continue
		}
		var sub []string
		if opt.Summary != nil && strings.TrimSpace(*opt.Summary) != "" {
			sub = append(sub, strings.TrimSpace(*opt.Summary))
		}
		for _, d := range opt.Deltas {
			if d != nil {
				sub = append(sub, d.Op+":"+d.Target)
			}
		}
		if len(sub) > 0 {
			parts = append(parts, opt.Label+" ("+strings.Join(sub, ", ")+")")
		}
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioExample formats input -> expected outcome for a Flow Example.
func summarizeStudioExample(ex *genhighbay.StudioFlowExampleItem) string {
	summary := strings.TrimSpace(ex.Input) + " -> " + strings.TrimSpace(ex.Expect)
	if ex.VerificationKind == "model_judged" {
		summary += " (model-judged)"
	}
	return summary
}

// summarizeStudioExampleSteps formats sorted step_key=value cues for Example detail diffs.
func summarizeStudioExampleSteps(ex *genhighbay.StudioFlowExampleItem) string {
	if len(ex.StepValues) == 0 {
		return ""
	}
	keys := make([]string, 0, len(ex.StepValues))
	for k := range ex.StepValues {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+ex.StepValues[k])
	}
	return strings.Join(pairs, "; ")
}

// summarizeStudioServiceContract formats transports, areas, owned state, Pulse links, and description.
func summarizeStudioServiceContract(sc *genhighbay.StudioServiceContractItem) string {
	var parts []string
	if len(sc.Transports) > 0 {
		parts = append(parts, "transports: "+strings.Join(sc.Transports, ", "))
	}
	if len(sc.AreaKeys) > 0 {
		parts = append(parts, "areas: "+strings.Join(sc.AreaKeys, ", "))
	}
	if len(sc.OwnedState) > 0 {
		parts = append(parts, "state: "+strings.Join(sc.OwnedState, ", "))
	}
	if sc.Description != nil && strings.TrimSpace(*sc.Description) != "" {
		parts = append(parts, strings.TrimSpace(*sc.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioMethodExposures formats each protocol exposure's payload, result, errors, and description.
func summarizeStudioMethodExposures(exposures []*genhighbay.StudioMethodSummaryItem) string {
	items := make([]string, 0, len(exposures))
	for _, ex := range exposures {
		if ex == nil {
			continue
		}
		sig := ex.Kind
		if p := strings.TrimSpace(derefStr(ex.PayloadSummary)); p != "" {
			sig += " (" + p + ")"
		} else {
			sig += " ()"
		}
		if r := strings.TrimSpace(derefStr(ex.ResultSummary)); r != "" {
			sig += " -> " + r
		}
		if len(ex.Errors) > 0 {
			sig += " [errors: " + strings.Join(ex.Errors, ", ") + "]"
		}
		if d := strings.TrimSpace(derefStr(ex.Description)); d != "" {
			sig += " — " + d
		}
		items = append(items, sig)
	}
	return strings.Join(items, "; ")
}

// summarizeMethodDeclaration formats field types and validations from compiler-emitted methodDecl JSON.
func summarizeMethodDeclaration(declJSON string) string {
	if strings.TrimSpace(declJSON) == "" {
		return ""
	}
	var decl methodDeclarationView
	if err := json.Unmarshal([]byte(declJSON), &decl); err != nil {
		return ""
	}
	var parts []string
	if p := summarizeJSONSchemaRaw(decl.Payload); p != "" && p != "null" {
		parts = append(parts, "payload: "+p)
	}
	if sp := summarizeJSONSchemaRaw(decl.StreamingPayload); sp != "" && sp != "null" {
		parts = append(parts, "stream payload: "+sp)
	}
	if r := summarizeJSONSchemaRaw(decl.Result); r != "" && r != "null" {
		parts = append(parts, "result: "+r)
	}
	if sr := summarizeJSONSchemaRaw(decl.StreamingResult); sr != "" && sr != "null" {
		parts = append(parts, "stream result: "+sr)
	}
	if len(decl.Errors) > 0 {
		errs := make([]string, 0, len(decl.Errors))
		for _, e := range decl.Errors {
			if e.Name != "" {
				errs = append(errs, e.Name)
			}
		}
		if len(errs) > 0 {
			parts = append(parts, "errors: "+strings.Join(errs, ", "))
		}
	}
	return strings.Join(parts, " -> ")
}

// summarizeAgentPolicy formats RunPolicy execution bounds, compression, and caching flags.
func summarizeAgentPolicy(ag *genhighbay.AgentPolicyItem) string {
	parts := []string{
		fmt.Sprintf("max %ds", ag.MaxExecutionSeconds),
		fmt.Sprintf("%d tool calls", ag.MaxToolCalls),
		fmt.Sprintf("%d recovery turns", ag.MaxRecoveryTurns),
	}
	if ag.CompressAtTurns > 0 || ag.KeepRecentTurns > 0 {
		parts = append(parts, fmt.Sprintf("compress at %d turns (keep %d)", ag.CompressAtTurns, ag.KeepRecentTurns))
	}
	if ag.CacheAfterSystem || ag.CacheAfterTools {
		var caches []string
		if ag.CacheAfterSystem {
			caches = append(caches, "system")
		}
		if ag.CacheAfterTools {
			caches = append(caches, "tools")
		}
		parts = append(parts, "cache: "+strings.Join(caches, "+"))
	}
	return strings.Join(parts, " · ")
}

// summarizeToolContract formats consumer-bound or provider model inputs, injected fields, and execution flags.
func summarizeToolContract(tc *genhighbay.ToolContractItem) string {
	var parts []string
	argsRaw := tc.ArgsSchema
	injected := tc.InjectedFields
	if tc.InputBinding != nil && tc.InputBinding.ArgsSchema != "" {
		argsRaw = tc.InputBinding.ArgsSchema
		injected = tc.InputBinding.InjectedFields
	}
	if argsRaw != "" {
		if args := summarizeJSONSchemaRaw(json.RawMessage(argsRaw)); args != "" && args != "null" {
			parts = append(parts, "inputs: "+args)
		}
	}
	if len(injected) > 0 {
		parts = append(parts, "injected: "+strings.Join(injected, ", "))
	}
	if tc.BoundedResult {
		parts = append(parts, "bounded result")
	}
	if tc.RequiresConfirmation {
		parts = append(parts, "requires confirmation")
	}
	if tc.RequiresUI {
		parts = append(parts, "requires UI")
	}
	return strings.Join(parts, " · ")
}

// summarizeToolContractDetail formats return schema, toolset route, and description when primary tool inputs match.
func summarizeToolContractDetail(tc *genhighbay.ToolContractItem) string {
	var parts []string
	if tc.ReturnSchema != "" {
		if ret := summarizeJSONSchemaRaw(json.RawMessage(tc.ReturnSchema)); ret != "" && ret != "null" {
			parts = append(parts, "returns: "+ret)
		}
	}
	if tc.Toolset != "" {
		parts = append(parts, "toolset: "+tc.Toolset)
	}
	if strings.TrimSpace(tc.Description) != "" {
		parts = append(parts, strings.TrimSpace(tc.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeClientPackage formats target, protocol kind, and bound operations.
func summarizeClientPackage(cl *genhighbay.StudioClientPackageItem) string {
	s := cl.Kind + " -> " + cl.TargetKey
	if len(cl.Operations) > 0 {
		s += " (" + strings.Join(cl.Operations, ", ") + ")"
	}
	return s
}

// summarizePulseStream formats retention and sorted topic -> payload bindings.
func summarizePulseStream(st *genhighbay.StudioPulseStreamItem) string {
	keys := make([]string, 0, len(st.Topics))
	for k := range st.Topics {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	topics := make([]string, 0, len(keys))
	for _, k := range keys {
		topics = append(topics, k+" ("+st.Topics[k]+")")
	}
	var parts []string
	if st.Unbounded {
		parts = append(parts, "unbounded retention")
	} else {
		parts = append(parts, fmt.Sprintf("max %d events", st.MaxLen))
	}
	if len(topics) > 0 {
		parts = append(parts, "topics: "+strings.Join(topics, ", "))
	}
	if st.Description != nil && strings.TrimSpace(*st.Description) != "" {
		parts = append(parts, strings.TrimSpace(*st.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizePulsePool formats queue capacity, recovery grace, and sorted job -> payload bindings.
func summarizePulsePool(pl *genhighbay.StudioPulsePoolItem) string {
	keys := make([]string, 0, len(pl.Jobs))
	for k := range pl.Jobs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	jobs := make([]string, 0, len(keys))
	for _, k := range keys {
		jobs = append(jobs, k+" ("+pl.Jobs[k]+")")
	}
	parts := []string{fmt.Sprintf("max %d queued", pl.MaxQueuedJobs)}
	if pl.RecoveryGrace != nil && *pl.RecoveryGrace != "" {
		parts = append(parts, "grace "+*pl.RecoveryGrace)
	}
	if len(jobs) > 0 {
		parts = append(parts, "jobs: "+strings.Join(jobs, ", "))
	}
	if pl.Description != nil && strings.TrimSpace(*pl.Description) != "" {
		parts = append(parts, strings.TrimSpace(*pl.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeTypeDeclarationMap formats sorted topic/job payload schemas when a Type changes.
func summarizeTypeDeclarationMap(decls map[string]string) string {
	if len(decls) == 0 {
		return ""
	}
	keys := make([]string, 0, len(decls))
	for k := range decls {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	items := make([]string, 0, len(keys))
	for _, k := range keys {
		raw := strings.TrimSpace(decls[k])
		if raw == "" {
			continue
		}
		var td typeDeclarationView
		if json.Unmarshal([]byte(raw), &td) == nil && len(td.Schema) > 0 {
			if fields := summarizeJSONSchemaRaw(td.Schema); fields != "" {
				items = append(items, k+": "+fields)
				continue
			}
		}
		if fallback := summarizeJSONSchemaRaw(json.RawMessage(raw)); fallback != "" {
			items = append(items, k+": "+fallback)
			continue
		}
		items = append(items, k)
	}
	return strings.Join(items, "; ")
}

// summarizeJSONSchemaRaw unwraps schemaDecl {"schema": ...} wrappers when
// present, resolves local $ref definitions, and formats fields and constraints.
func summarizeJSONSchemaRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	unwrapped := raw
	var wrapper struct {
		Schema json.RawMessage `json:"schema"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Schema) > 0 {
		unwrapped = wrapper.Schema
	}
	var s jsonSchemaSummaryView
	if json.Unmarshal(unwrapped, &s) == nil {
		if formatted := summarizeJSONSchemaView(s, s.Definitions, s.Defs, 0); formatted != "" {
			return formatted
		}
	}
	var generic map[string]any
	if json.Unmarshal(unwrapped, &generic) == nil && len(generic) > 0 {
		keys := make([]string, 0, len(generic))
		for k := range generic {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, fmt.Sprintf("%s=%v", k, generic[k]))
		}
		return strings.Join(pairs, ", ")
	}
	return ""
}

// summarizeJSONSchemaView formats object properties or scalar/array types with local $ref resolution.
func summarizeJSONSchemaView(
	s jsonSchemaSummaryView,
	definitions, defs map[string]jsonSchemaSummaryView,
	depth int,
) string {
	if depth > 3 {
		return ""
	}
	if s.Ref != "" {
		if target, name, ok := lookupLocalSchemaRef(s.Ref, definitions, defs); ok {
			if inner := summarizeJSONSchemaView(target, cmpMap(target.Definitions, definitions), cmpMap(target.Defs, defs), depth+1); inner != "" {
				if depth == 0 {
					return inner
				}
				return name + "{" + inner + "}"
			}
			return name
		}
	}
	if len(s.Properties) > 0 {
		req := make(map[string]bool, len(s.Required))
		for _, r := range s.Required {
			req[r] = true
		}
		names := make([]string, 0, len(s.Properties))
		for name := range s.Properties {
			names = append(names, name)
		}
		slices.Sort(names)
		fields := make([]string, 0, len(names))
		for _, name := range names {
			label := name
			if req[name] {
				label += "*"
			}
			if fDesc := describeSchemaField(s.Properties[name], definitions, defs, depth+1); fDesc != "" {
				label += " (" + fDesc + ")"
			}
			fields = append(fields, label)
		}
		return strings.Join(fields, ", ")
	}
	if s.Type == "array" && s.Items != nil {
		elem := cmp.Or(describeSchemaField(*s.Items, definitions, defs, depth+1), "item")
		return "[]" + elem
	}
	return describeSchemaField(
		jsonSchemaFieldView{
			Type:      s.Type,
			MinLength: s.MinLength,
			MaxLength: s.MaxLength,
			Minimum:   s.Minimum,
			Maximum:   s.Maximum,
			Pattern:   s.Pattern,
			Enum:      s.Enum,
		},
		definitions,
		defs,
		depth+1,
	)
}

// describeSchemaField formats type, local $ref targets, and validation constraints for one JSON Schema field.
func describeSchemaField(
	f jsonSchemaFieldView,
	definitions, defs map[string]jsonSchemaSummaryView,
	depth int,
) string {
	if f.Ref != "" {
		if target, name, ok := lookupLocalSchemaRef(f.Ref, definitions, defs); ok {
			if depth <= 3 {
				if inner := summarizeJSONSchemaView(target, cmpMap(target.Definitions, definitions), cmpMap(target.Defs, defs), depth+1); inner != "" {
					return name + "{" + inner + "}"
				}
			}
			return name
		}
	}
	if f.Type == "array" && f.Items != nil {
		elem := cmp.Or(describeSchemaField(*f.Items, definitions, defs, depth+1), "item")
		return "[]" + elem
	}
	var quals []string
	if f.Type != "" {
		quals = append(quals, f.Type)
	}
	if f.MinLength != nil {
		quals = append(quals, fmt.Sprintf("minLength=%d", *f.MinLength))
	}
	if f.MaxLength != nil {
		quals = append(quals, fmt.Sprintf("maxLength=%d", *f.MaxLength))
	}
	if f.Minimum != nil {
		quals = append(quals, fmt.Sprintf("min=%g", *f.Minimum))
	}
	if f.Maximum != nil {
		quals = append(quals, fmt.Sprintf("max=%g", *f.Maximum))
	}
	if f.Pattern != "" {
		quals = append(quals, "pattern="+f.Pattern)
	}
	if len(f.Enum) > 0 {
		vals := make([]string, 0, len(f.Enum))
		for _, v := range f.Enum {
			vals = append(vals, fmt.Sprint(v))
		}
		quals = append(quals, "enum="+strings.Join(vals, "|"))
	}
	return strings.Join(quals, ", ")
}

// lookupLocalSchemaRef resolves "#/definitions/<Name>" or "#/$defs/<Name>".
func lookupLocalSchemaRef(
	ref string,
	definitions, defs map[string]jsonSchemaSummaryView,
) (jsonSchemaSummaryView, string, bool) {
	if name, ok := strings.CutPrefix(ref, "#/definitions/"); ok && name != "" {
		if target, exists := definitions[name]; exists {
			return target, name, true
		}
		return jsonSchemaSummaryView{}, name, true
	}
	if name, ok := strings.CutPrefix(ref, "#/$defs/"); ok && name != "" {
		if target, exists := defs[name]; exists {
			return target, name, true
		}
		return jsonSchemaSummaryView{}, name, true
	}
	return jsonSchemaSummaryView{}, "", false
}

// cmpMap returns primary when non-empty, otherwise fallback.
func cmpMap(primary, fallback map[string]jsonSchemaSummaryView) map[string]jsonSchemaSummaryView {
	if len(primary) > 0 {
		return primary
	}
	return fallback
}

// summarizeSingleMarkdownDoc extracts the first non-heading prose lines of a
// Markdown file, falling back to the first heading title when no body lines exist.
func summarizeSingleMarkdownDoc(content string) string {
	var picked []string
	var firstHeading string
	for _, raw := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if firstHeading == "" {
				firstHeading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			}
			continue
		}
		picked = append(picked, line)
		if len(picked) == 2 {
			break
		}
	}
	if len(picked) > 0 {
		return strings.Join(picked, " ")
	}
	return firstHeading
}

// diffMarkdownExcerpt computes concise removed and added line excerpts between
// beforeText and afterText using exact line-level longest common subsequence.
func diffMarkdownExcerpt(beforeText, afterText string) (removed, added string) {
	bLines := nonEmptyTrimmedLines(beforeText)
	aLines := nonEmptyTrimmedLines(afterText)
	if len(bLines) > maxMarkdownDiffLines || len(aLines) > maxMarkdownDiffLines {
		bSet := make(map[string]bool, len(bLines))
		for _, l := range bLines {
			bSet[l] = true
		}
		aSet := make(map[string]bool, len(aLines))
		for _, l := range aLines {
			aSet[l] = true
		}
		var rem, add []string
		for _, l := range bLines {
			if !aSet[l] {
				rem = append(rem, l)
			}
		}
		for _, l := range aLines {
			if !bSet[l] {
				add = append(add, l)
			}
		}
		return joinMarkdownDiffLines(rem), joinMarkdownDiffLines(add)
	}

	n, m := len(bLines), len(aLines)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if bLines[i] == aLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var rem, add []string
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case bLines[i] == aLines[j]:
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			rem = append(rem, bLines[i])
			i++
		default:
			add = append(add, aLines[j])
			j++
		}
	}
	for ; i < n; i++ {
		rem = append(rem, bLines[i])
	}
	for ; j < m; j++ {
		add = append(add, aLines[j])
	}
	if len(rem) == 0 && len(add) == 0 && beforeText != afterText {
		return "whitespace or blank-line formatting", "updated whitespace or blank-line formatting"
	}
	return joinMarkdownDiffLines(rem), joinMarkdownDiffLines(add)
}

// nonEmptyTrimmedLines splits text into trimmed non-blank lines.
func nonEmptyTrimmedLines(text string) []string {
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// joinMarkdownDiffLines joins up to maxMarkdownExcerptLines lines with a count suffix.
func joinMarkdownDiffLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	if len(lines) <= maxMarkdownExcerptLines {
		return strings.Join(lines, " · ")
	}
	return fmt.Sprintf(
		"%s (+%d more lines)",
		strings.Join(lines[:maxMarkdownExcerptLines], " · "),
		len(lines)-maxMarkdownExcerptLines,
	)
}
