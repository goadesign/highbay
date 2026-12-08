// This file parses, strips, updates, and carries Highbay-generated Markdown
// blocks under docs/design/. Every generated block uses one strict marker pair:
//
//	<!-- highbay:generated <name> -->
//	...
//	<!-- /highbay:generated -->
//
// Generated blocks are server-owned derived sections rather than authored
// design prose, so version hashing ignores valid blocks while malformed,
// unclosed, nested, or duplicate markers are rejected as errors.
package designversion

import (
	"errors"
	"fmt"
	"strings"
)

const (
	generatedMarkerOpen  = "<!-- highbay:generated "
	generatedMarkerClose = "<!-- /highbay:generated -->"
)

// ErrInvalidGeneratedMarkdown marks a Markdown design document whose Highbay
// generated-block markers are unclosed, stray, nested, duplicated, or unnamed.
var ErrInvalidGeneratedMarkdown = errors.New("invalid Highbay generated block")

// GeneratedBlock is one validated Highbay-generated section in a Markdown
// design document, including its opening and closing comment markers.
type GeneratedBlock struct {
	// Name identifies the block within the document (for example "verification"
	// or "decisions"). Each block name is unique per document.
	Name string
	// Raw is the LF-normalized substring from the opening marker through the
	// closing marker inclusive.
	Raw string
	// Start and End are byte offsets of Raw inside the LF-normalized document.
	Start int
	End   int
}

// ParseGeneratedBlocks validates every Highbay generated-block marker in
// markdown and returns the blocks in source order. Unclosed opening tags,
// stray closing markers, empty or whitespace-containing names, nested opening
// markers, and duplicate block names return an error.
func ParseGeneratedBlocks(markdown string) ([]GeneratedBlock, error) {
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	var blocks []GeneratedBlock
	seen := map[string]bool{}
	pos := 0
	for pos < len(normalized) {
		openRel := strings.Index(normalized[pos:], generatedMarkerOpen)
		closeRel := strings.Index(normalized[pos:], generatedMarkerClose)
		if openRel == -1 && closeRel == -1 {
			return blocks, nil
		}
		if closeRel != -1 && (openRel == -1 || closeRel < openRel) {
			return nil, fmt.Errorf("%w: the design document has an unexpected closing generated marker", ErrInvalidGeneratedMarkdown)
		}
		start := pos + openRel
		nameStart := start + len(generatedMarkerOpen)
		tagEndRel := strings.Index(normalized[nameStart:], " -->")
		if tagEndRel == -1 {
			return nil, fmt.Errorf("%w: the design document has an unclosed generated opening marker", ErrInvalidGeneratedMarkdown)
		}
		name := normalized[nameStart : nameStart+tagEndRel]
		if name == "" || strings.ContainsAny(name, " \t\r\n") || strings.Contains(name, "<!--") || strings.Contains(name, "-->") {
			return nil, fmt.Errorf("%w: the design document has an invalid generated block name %q", ErrInvalidGeneratedMarkdown, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: the design document has duplicate generated block %q", ErrInvalidGeneratedMarkdown, name)
		}
		seen[name] = true
		bodyStart := nameStart + tagEndRel + len(" -->")
		nextOpen := strings.Index(normalized[bodyStart:], generatedMarkerOpen)
		bodyClose := strings.Index(normalized[bodyStart:], generatedMarkerClose)
		if bodyClose == -1 {
			return nil, fmt.Errorf("%w: the design document has an unclosed generated block %q", ErrInvalidGeneratedMarkdown, name)
		}
		if nextOpen != -1 && nextOpen < bodyClose {
			return nil, fmt.Errorf("%w: the design document has nested generated block inside %q", ErrInvalidGeneratedMarkdown, name)
		}
		end := bodyStart + bodyClose + len(generatedMarkerClose)
		blocks = append(blocks, GeneratedBlock{
			Name:  name,
			Raw:   normalized[start:end],
			Start: start,
			End:   end,
		})
		pos = end
	}
	return blocks, nil
}

// GeneratedBlockRaws returns every validated generated block's raw text in
// source order, returning an error if any marker is malformed or duplicated.
func GeneratedBlockRaws(markdown string) ([]string, error) {
	blocks, err := ParseGeneratedBlocks(markdown)
	if err != nil {
		return nil, err
	}
	raws := make([]string, len(blocks))
	for i, block := range blocks {
		raws[i] = block.Raw
	}
	return raws, nil
}

// StripGeneratedMarkdown removes every validated Highbay generated block from
// markdown and normalizes the surrounding block separator so adding, updating,
// or removing generated blocks never changes the authored text.
func StripGeneratedMarkdown(markdown string) (string, error) {
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	blocks, err := ParseGeneratedBlocks(normalized)
	if err != nil {
		return "", err
	}
	if len(blocks) == 0 {
		return normalizeTrailingNewline(normalized), nil
	}
	var out strings.Builder
	cursor := 0
	for _, block := range blocks {
		cutStart := block.Start
		cutEnd := block.End
		// Consume the blank-line separator that ReplaceGeneratedMarkdown adds
		// around a standalone generated block without disturbing other authored
		// blank lines.
		atLineStart := cutStart == 0 || normalized[cutStart-1] == '\n'
		atLineEnd := cutEnd == len(normalized) || normalized[cutEnd] == '\n'
		if atLineStart && atLineEnd {
			if cutEnd < len(normalized) && normalized[cutEnd] == '\n' {
				cutEnd++
			}
			if cutStart >= cursor+1 && normalized[cutStart-1] == '\n' {
				if cutStart == cursor+1 && cursor == 0 {
					// Keep leading newline only when authored text preceded it.
				} else if cutStart >= 2 && normalized[cutStart-2] == '\n' {
					cutStart--
				}
			} else if cutStart == 0 && cutEnd < len(normalized) && normalized[cutEnd] == '\n' {
				cutEnd++
			}
		}
		if cutStart < cursor {
			cutStart = cursor
		}
		out.WriteString(normalized[cursor:cutStart])
		cursor = cutEnd
	}
	out.WriteString(normalized[cursor:])
	return normalizeTrailingNewline(out.String()), nil
}

// ReplaceGeneratedMarkdown replaces the named generated block in document with
// content while preserving all authored bytes around it. When no block with
// name exists yet, the new block is inserted immediately after afterHeading
// when non-empty and present, or appended at the end of document otherwise.
func ReplaceGeneratedMarkdown(document, name, content, afterHeading string) (string, error) {
	if name == "" || strings.ContainsAny(name, " \t\r\n") || strings.Contains(name, "<!--") || strings.Contains(name, "-->") {
		return "", fmt.Errorf("invalid generated block name %q", name)
	}
	normalized := strings.ReplaceAll(document, "\r\n", "\n")
	blocks, err := ParseGeneratedBlocks(normalized)
	if err != nil {
		return "", err
	}
	generated := generatedMarkerOpen + name + " -->\n" + strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n")) + "\n" + generatedMarkerClose
	return replaceGeneratedRaw(normalized, blocks, name, generated, afterHeading), nil
}

// CarryGeneratedMarkdown preserves every validated generated block present in
// source inside target while keeping target's authored prose and any generated
// blocks that appear only in target.
func CarryGeneratedMarkdown(target, source string) (string, error) {
	normalizedTarget := strings.ReplaceAll(target, "\r\n", "\n")
	if _, err := ParseGeneratedBlocks(normalizedTarget); err != nil {
		return "", err
	}
	sourceBlocks, err := ParseGeneratedBlocks(source)
	if err != nil {
		return "", err
	}
	result := normalizedTarget
	for _, block := range sourceBlocks {
		blocks, err := ParseGeneratedBlocks(result)
		if err != nil {
			return "", err
		}
		anchor := ""
		if block.Name == "decisions" {
			const heading = "## Decision log\n"
			authored, err := StripGeneratedMarkdown(result)
			if err != nil {
				return "", err
			}
			if strings.HasPrefix(authored, heading) || strings.Contains(authored, "\n"+heading) {
				anchor = heading
			}
		}
		result = replaceGeneratedRaw(result, blocks, block.Name, block.Raw, anchor)
	}
	return result, nil
}

// replaceGeneratedRaw swaps an existing named block in normalized or inserts
// raw after afterHeading / at the end of normalized.
func replaceGeneratedRaw(normalized string, blocks []GeneratedBlock, name, raw, afterHeading string) string {
	for _, block := range blocks {
		if block.Name == name {
			return normalized[:block.Start] + raw + normalized[block.End:]
		}
	}
	if afterHeading != "" && strings.Contains(normalized, afterHeading) {
		return strings.Replace(normalized, afterHeading, afterHeading+"\n"+raw+"\n", 1)
	}
	trimmed := strings.TrimRight(normalized, "\n")
	if trimmed == "" {
		return raw + "\n"
	}
	return trimmed + "\n\n" + raw + "\n"
}

// normalizeTrailingNewline canonicalizes trailing newlines on authored Markdown
// so appending a generated block at EOF never changes authored text that
// originally lacked a final newline.
func normalizeTrailingNewline(text string) string {
	trimmed := strings.TrimRight(text, "\n")
	if trimmed == "" {
		return ""
	}
	return trimmed + "\n"
}
