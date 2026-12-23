// This file renders attached message context as literal text for Chorus
// delivery and the Project channel's Markdown renderer.
package project

import "strings"

// literalMessageQuote renders saved words as inert text in both Chorus's raw
// mention scan and the browser's Markdown renderer.
func literalMessageQuote(text string) string {
	return literalMessageMarkdown(text, "> ")
}

// literalMessageIdentifier shows ordinary identifiers as code. A code span
// displays character references verbatim and cannot safely contain arbitrary
// delimiters or line breaks, so those identifiers use literal Markdown text.
func literalMessageIdentifier(identifier string) string {
	if strings.ContainsAny(identifier, "@`\r\n") {
		return literalMessageMarkdown(identifier, "")
	}
	return "`" + identifier + "`"
}

// literalMessageMarkdown preserves literal text and line breaks. The prefix
// selects the line's Markdown structure, such as a block quote.
func literalMessageMarkdown(text, linePrefix string) string {
	var literal strings.Builder
	literal.WriteString(linePrefix)
	indent := true
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	for _, char := range text {
		switch {
		case char == '&':
			literal.WriteString("&amp;")
		case char == '@':
			literal.WriteString("&#64;")
		case char == '\n':
			literal.WriteString("  \n")
			literal.WriteString(linePrefix)
		case indent && char == ' ':
			literal.WriteString("&#32;")
		case indent && char == '\t':
			literal.WriteString("&#9;")
		default:
			// Inside a quote, the renderer keeps numbered text on the same line.
			if strings.ContainsRune("\\`*_{}[]<>=#+-.!~|^:", char) || (char == ')' && linePrefix == "") {
				literal.WriteByte('\\')
			}
			literal.WriteRune(char)
		}
		// Leading indentation can turn a line into a code block, where
		// Markdown renderers no longer decode entities or backslash escapes.
		indent = char == '\n' || (indent && (char == ' ' || char == '\t'))
	}
	return literal.String()
}
