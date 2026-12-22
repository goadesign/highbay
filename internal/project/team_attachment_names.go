// This file sanitizes attachment names for display in Project channel and
// for files saved on disk by the conversation service.
package project

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// cleanAttachmentName strips directory components, control characters, and
// Markdown backticks from an uploaded filename before either name is shortened.
func cleanAttachmentName(raw string) string {
	slashNormalized := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	base := filepath.Base(slashNormalized)
	var b strings.Builder
	for _, r := range base {
		if r == '`' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "attachment"
	}
	return cleaned
}

// displayAttachmentName bounds the transcript label in characters. Shorten
// the stem first when the extension leaves room for part of the stem.
func displayAttachmentName(name string) string {
	const maxRunes = 80
	runes := []rune(name)
	if len(runes) <= maxRunes {
		return name
	}
	extension := filepath.Ext(name)
	if extensionRunes := utf8.RuneCountInString(extension); extensionRunes > 1 && extensionRunes < maxRunes {
		return string(runes[:maxRunes-extensionRunes]) + extension
	}
	return string(runes[:maxRunes])
}

// cleanSavedFileName restricts a filename leaf to portable ASCII identifier
// characters and strips leading dots so saved files never collide with temp files.
func cleanSavedFileName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.TrimLeft(b.String(), "._-")
	if cleaned == "" {
		return "attachment"
	}
	if len(cleaned) > 64 {
		ext := filepath.Ext(cleaned)
		if len(ext) > 0 && len(ext) <= 12 {
			return cleaned[:64-len(ext)] + ext
		}
		return cleaned[:64]
	}
	return cleaned
}
