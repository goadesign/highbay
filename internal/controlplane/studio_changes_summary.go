// This file formats concise, rune-bounded plain-English Before and After
// summaries for StudioChange diffs across flows, decisions, examples,
// service contracts, Pulse topology, and Markdown specifications.
package controlplane

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// maxStudioChangeSummaryRunes bounds StudioChange.Before and After well
	// inside the Goa contract's MaxLength(2000) while keeping UI lines readable.
	maxStudioChangeSummaryRunes = 600
	// diffPairLeadingContextRunes keeps leading context before the first differing
	// rune when two >600-rune summaries share a long common prefix.
	diffPairLeadingContextRunes = 120
	// maxMarkdownDiffLines bounds exact LCS table allocation on Markdown windows.
	maxMarkdownDiffLines = 400
	// maxMarkdownExcerptLines caps how many changed lines join into one excerpt.
	maxMarkdownExcerptLines = 4
)

// studioChangeBeforeAfter computes rune-bounded Before and After strings for
// one StudioChange, comparing full trimmed text before windowing so
// non-empty changed pairs never collapse to identical truncated prefixes.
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
		if s := strings.TrimSpace(afterEntry.summary); s != "" && s != displayTitle {
			return "", truncateStudioChangeSummary(s)
		}
		if d := strings.TrimSpace(afterEntry.detail); d != "" && d != displayTitle {
			return "", truncateStudioChangeSummary(d)
		}
		return "", ""

	case "removed":
		if beforeEntry == nil {
			return "", ""
		}
		if beforeEntry.kind == "doc" {
			return truncateStudioChangeSummary(summarizeSingleMarkdownDoc(beforeEntry.docText)), ""
		}
		if s := strings.TrimSpace(beforeEntry.summary); s != "" && s != displayTitle {
			return truncateStudioChangeSummary(s), ""
		}
		if d := strings.TrimSpace(beforeEntry.detail); d != "" && d != displayTitle {
			return truncateStudioChangeSummary(d), ""
		}
		return "", ""

	case "changed":
		if beforeEntry == nil || afterEntry == nil {
			return "", ""
		}
		if afterEntry.kind == "doc" {
			rem, add := diffMarkdownExcerpt(beforeEntry.docText, afterEntry.docText)
			return truncateDiffPair(rem, add)
		}
		if strings.TrimSpace(beforeEntry.summary) != strings.TrimSpace(afterEntry.summary) {
			return truncateDiffPair(beforeEntry.summary, afterEntry.summary)
		}
		if strings.TrimSpace(beforeEntry.detail) != strings.TrimSpace(afterEntry.detail) {
			return truncateDiffPair(beforeEntry.detail, afterEntry.detail)
		}
		if strings.TrimSpace(beforeEntry.title) != strings.TrimSpace(afterEntry.title) {
			return truncateDiffPair(beforeEntry.title, afterEntry.title)
		}
		return "", ""
	}
	return "", ""
}

// truncateDiffPair bounds rawBefore and rawAfter to maxStudioChangeSummaryRunes.
// When both are non-empty, differ, and share a common prefix longer than the
// truncation limit, both strings are windowed around the first differing rune
// so Before != After holds by construction.
func truncateDiffPair(rawBefore, rawAfter string) (string, string) {
	bTrim := strings.TrimSpace(rawBefore)
	aTrim := strings.TrimSpace(rawAfter)
	if bTrim == "" || aTrim == "" {
		return truncateStudioChangeSummary(bTrim), truncateStudioChangeSummary(aTrim)
	}
	if bTrim == aTrim {
		return "", ""
	}
	bShort := truncateStudioChangeSummary(bTrim)
	aShort := truncateStudioChangeSummary(aTrim)
	if bShort != aShort {
		return bShort, aShort
	}
	bRunes := []rune(bTrim)
	aRunes := []rune(aTrim)
	diffIdx := 0
	limit := min(len(bRunes), len(aRunes))
	for diffIdx < limit && bRunes[diffIdx] == aRunes[diffIdx] {
		diffIdx++
	}
	start := max(1, diffIdx-diffPairLeadingContextRunes)
	return sliceRuneWindow(bRunes, start), sliceRuneWindow(aRunes, start)
}

// sliceRuneWindow extracts a rune window starting at start (> 0) with leading
// and optional trailing ellipses bounded to maxStudioChangeSummaryRunes runes.
func sliceRuneWindow(runes []rune, start int) string {
	if start >= len(runes) {
		start = max(1, len(runes)-diffPairLeadingContextRunes)
	}
	rem := runes[start:]
	if len(rem) <= maxStudioChangeSummaryRunes-1 {
		return "…" + string(rem)
	}
	return "…" + string(rem[:maxStudioChangeSummaryRunes-2]) + "…"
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

// summarizeStudioArea formats enclosing Story, container placement, owned state, and description.
func summarizeStudioArea(area *genhighbay.StudioArea) string {
	var parts []string
	if story := strings.TrimSpace(area.Story); story != "" {
		parts = append(parts, "story: "+story)
	}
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

// summarizeStudioFlow formats enclosing Story, step/branch structure, and completion state.
func summarizeStudioFlow(flow *genhighbay.StudioFlow) string {
	stepKeys := make([]string, 0, len(flow.Steps))
	for _, st := range flow.Steps {
		if st != nil && st.Key != "" {
			stepKeys = append(stepKeys, st.Key)
		}
	}
	var parts []string
	if story := strings.TrimSpace(flow.Story); story != "" {
		parts = append(parts, "story: "+story)
	}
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

// summarizeStudioStep formats step kind, actor/area/agent placement, summary,
// contract operations, confirmation gate, and terminal outcome state.
func summarizeStudioStep(step *genhighbay.StudioFlowStep) string {
	var parts []string
	head := step.Kind
	if step.ActorKey != nil && *step.ActorKey != "" {
		head += " (" + *step.ActorKey + ")"
	}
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
	if len(step.UsesTools) > 0 {
		parts = append(parts, "runs "+strings.Join(step.UsesTools, ", "))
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
	if step.RequiresConfirmation {
		parts = append(parts, "requires confirmation")
	}
	if step.IsOutcome {
		parts = append(parts, "outcome")
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioStepDetail formats secondary step attributes (chapter, branch, when, sees, description).
func summarizeStudioStepDetail(step *genhighbay.StudioFlowStep) string {
	var parts []string
	if step.Chapter != nil && strings.TrimSpace(*step.Chapter) != "" {
		parts = append(parts, "chapter: "+strings.TrimSpace(*step.Chapter))
	}
	if step.BranchLabel != nil && *step.BranchLabel != "" {
		parts = append(parts, "branch: "+*step.BranchLabel)
	}
	if step.When != nil && *step.When != "" {
		parts = append(parts, "when: "+*step.When)
	}
	if step.Sees != nil && strings.TrimSpace(*step.Sees) != "" {
		parts = append(parts, "sees: "+strings.TrimSpace(*step.Sees))
	}
	if step.Description != nil && strings.TrimSpace(*step.Description) != "" {
		parts = append(parts, strings.TrimSpace(*step.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioBranch formats the ordered step keys of an alternative branch.
func summarizeStudioBranch(br *genhighbay.StudioFlowBranch) string {
	if len(br.StepKeys) == 0 {
		return "no steps"
	}
	return "steps: " + strings.Join(br.StepKeys, " -> ")
}

// summarizeStudioDecision formats the prompt and declared option labels/markers.
func summarizeStudioDecision(dec *genhighbay.StudioDecision) string {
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

// summarizeStudioDecisionDetail formats step anchor, linked finding, architect view, and full option deltas.
func summarizeStudioDecisionDetail(dec *genhighbay.StudioDecision) string {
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
				sub = append(sub, summarizeProposedDelta(d))
			}
		}
		if len(sub) > 0 {
			parts = append(parts, opt.Label+" ("+strings.Join(sub, ", ")+")")
		}
	}
	return strings.Join(parts, " · ")
}

// summarizeProposedDelta formats all structural target, transport, kind, and summary fields on a delta.
func summarizeProposedDelta(d *genhighbay.StudioProposedDelta) string {
	s := d.Op + ":" + d.Target
	if d.Detail != nil && *d.Detail != "" {
		s += "->" + *d.Detail
	}
	if d.Operation != nil && *d.Operation != "" {
		s += "." + *d.Operation
	}
	if d.Transport != nil && *d.Transport != "" {
		s += " [" + *d.Transport + "]"
	}
	if d.ContainerKind != nil && *d.ContainerKind != "" {
		s += " (" + *d.ContainerKind + ")"
	}
	if d.Summary != nil && strings.TrimSpace(*d.Summary) != "" {
		s += " — " + strings.TrimSpace(*d.Summary)
	}
	return s
}

// summarizeStudioExample formats input -> expected outcome for a Flow Example.
func summarizeStudioExample(ex *genhighbay.StudioFlowExample) string {
	summary := strings.TrimSpace(ex.Input) + " -> " + strings.TrimSpace(ex.Expect)
	if ex.VerificationKind == "model_judged" {
		summary += " (model-judged)"
	}
	return summary
}

// summarizeStudioExampleSteps formats sorted step_key=value cues for Example detail diffs.
func summarizeStudioExampleSteps(ex *genhighbay.StudioFlowExample) string {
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
func summarizeStudioServiceContract(sc *genhighbay.StudioServiceContract) string {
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
	var pulseOps []string
	for _, pub := range sc.Publishes {
		if pub != nil {
			pulseOps = append(pulseOps, "publishes "+pub.StreamKey+"."+pub.Topic)
		}
	}
	for _, sub := range sc.Subscribes {
		if sub != nil {
			pulseOps = append(pulseOps, "subscribes "+sub.StreamKey+"."+sub.Topic)
		}
	}
	for _, disp := range sc.Dispatches {
		if disp != nil {
			pulseOps = append(pulseOps, "dispatches "+disp.PoolKey+"."+disp.JobType)
		}
	}
	for _, proc := range sc.Processes {
		if proc != nil {
			pulseOps = append(pulseOps, "processes "+proc.PoolKey+"."+proc.JobType)
		}
	}
	if len(pulseOps) > 0 {
		parts = append(parts, strings.Join(pulseOps, ", "))
	}
	if sc.Description != nil && strings.TrimSpace(*sc.Description) != "" {
		parts = append(parts, strings.TrimSpace(*sc.Description))
	}
	return strings.Join(parts, " · ")
}

// summarizeStudioMethodExposures formats each protocol exposure's payload, result, errors, and description.
func summarizeStudioMethodExposures(
	exposures []*genhighbay.StudioMethod, types []*genhighbay.StudioContractType,
) string {
	named := make(map[string]*genhighbay.StudioContractType, len(types))
	for _, typ := range types {
		named[typ.TypeKey] = typ
	}
	items := make([]string, 0, len(exposures))
	for _, ex := range exposures {
		sig := ex.Kind + " (" + summarizeStudioValue(ex.Payload, named) + ")"
		result := ex.Result
		if ex.StreamingResult != nil {
			result = ex.StreamingResult
		}
		if result != nil {
			sig += " -> " + summarizeStudioValue(result, named)
		}
		if len(ex.Errors) > 0 {
			errNames := make([]string, 0, len(ex.Errors))
			for _, declared := range ex.Errors {
				errNames = append(errNames, declared.Name)
			}
			sig += " [errors: " + strings.Join(errNames, ", ") + "]"
		}
		if d := strings.TrimSpace(derefStr(ex.Description)); d != "" {
			sig += " — " + d
		}
		items = append(items, sig)
	}
	return strings.Join(items, "; ")
}

// summarizeStudioValue derives the compact Before/After label from the same value shown in Contracts.
func summarizeStudioValue(
	value *genhighbay.StudioContractValue, named map[string]*genhighbay.StudioContractType,
) string {
	if value == nil {
		return ""
	}
	label := value.Type
	if typ := named[derefStr(value.TypeKey)]; typ != nil {
		label, value = typ.Name, typ.Value
	}
	if value.Type == "object" && len(value.Fields) > 0 {
		fields := make([]string, 0, len(value.Fields))
		for _, field := range value.Fields {
			fields = append(fields, field.Name)
		}
		return strings.Join(fields, ", ")
	}
	return label
}

// summarizeAgentPolicy formats RunPolicy execution bounds, compression, and caching flags.
func summarizeAgentPolicy(ag *genhighbay.AgentPolicy) string {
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

// summarizeClientPackage formats target, protocol kind, and bound operations.
func summarizeClientPackage(cl *genhighbay.StudioClientPackage) string {
	s := cl.Kind + " -> " + cl.TargetKey
	if len(cl.Operations) > 0 {
		s += " (" + strings.Join(cl.Operations, ", ") + ")"
	}
	return s
}

// summarizePulseStream formats retention and sorted topic -> payload bindings.
func summarizePulseStream(st *genhighbay.StudioPulseStream) string {
	keys := make([]string, 0, len(st.Topics))
	for k := range st.Topics {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	topics := make([]string, 0, len(keys))
	for _, k := range keys {
		topics = append(topics, k+" ("+st.Topics[k].TypeName+")")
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
func summarizePulsePool(pl *genhighbay.StudioPulsePool) string {
	keys := make([]string, 0, len(pl.Jobs))
	for k := range pl.Jobs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	jobs := make([]string, 0, len(keys))
	for _, k := range keys {
		jobs = append(jobs, k+" ("+pl.Jobs[k].TypeName+")")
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

// diffMarkdownExcerpt strips identical leading and trailing lines and computes
// concise removed and added line excerpts using exact line-level LCS on windows
// up to maxMarkdownDiffLines.
func diffMarkdownExcerpt(beforeText, afterText string) (removed, added string) {
	bLines := nonEmptyTrimmedLines(beforeText)
	aLines := nonEmptyTrimmedLines(afterText)

	prefix := 0
	for prefix < len(bLines) && prefix < len(aLines) && bLines[prefix] == aLines[prefix] {
		prefix++
	}
	bEnd := len(bLines)
	aEnd := len(aLines)
	for bEnd > prefix && aEnd > prefix && bLines[bEnd-1] == aLines[aEnd-1] {
		bEnd--
		aEnd--
	}
	bMid := bLines[prefix:bEnd]
	aMid := aLines[prefix:aEnd]
	if len(bMid) == 0 && len(aMid) == 0 {
		if beforeText != afterText {
			return "whitespace or blank-line formatting", "updated whitespace or blank-line formatting"
		}
		return "", ""
	}

	if len(bMid) > maxMarkdownDiffLines || len(aMid) > maxMarkdownDiffLines {
		bSet := make(map[string]bool, len(bMid))
		for _, l := range bMid {
			bSet[l] = true
		}
		aSet := make(map[string]bool, len(aMid))
		for _, l := range aMid {
			aSet[l] = true
		}
		var rem, add []string
		for _, l := range bMid {
			if !aSet[l] {
				rem = append(rem, l)
			}
		}
		for _, l := range aMid {
			if !bSet[l] {
				add = append(add, l)
			}
		}
		if len(rem) == 0 && len(add) == 0 {
			return joinMarkdownDiffLines(bMid), joinMarkdownDiffLines(aMid)
		}
		return joinMarkdownDiffLines(rem), joinMarkdownDiffLines(add)
	}

	n, m := len(bMid), len(aMid)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if bMid[i] == aMid[j] {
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
		case bMid[i] == aMid[j]:
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			rem = append(rem, bMid[i])
			i++
		default:
			add = append(add, aMid[j])
			j++
		}
	}
	for ; i < n; i++ {
		rem = append(rem, bMid[i])
	}
	for ; j < m; j++ {
		add = append(add, aMid[j])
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
