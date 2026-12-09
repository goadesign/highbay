// This file prepares terminal observations for display outside a terminal.
package hc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// PrintableText keeps what a terminal shows as text: escape sequences, control
// characters and invalid bytes are dropped, newlines are kept and tabs become spaces.
func PrintableText(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		i += size
		switch {
		case r == '\x1b':
			i = skipEscapeSequence(text, i)
		case r == '\n':
			out.WriteByte('\n')
		case r == '\t':
			out.WriteByte(' ')
		case r == utf8.RuneError && size == 1:
			// An invalid byte is not text and is dropped.
		case unicode.IsPrint(r):
			out.WriteRune(r)
		}
	}
	return out.String()
}

// skipEscapeSequence returns the index just past the escape sequence whose ESC precedes
// index i: a control sequence (ESC [), a control string ended by BEL or ESC \ (ESC ] P X ^ _),
// or ESC with intermediates and a final byte. A newline always ends a sequence and is kept.
func skipEscapeSequence(text string, i int) int {
	if i >= len(text) {
		return i
	}
	switch text[i] {
	case '[':
		for i++; i < len(text) && text[i] >= 0x20 && text[i] <= 0x3f; i++ {
		}
		if i < len(text) && text[i] >= 0x40 && text[i] <= 0x7e {
			i++
		}
		return i
	case ']', 'P', 'X', '^', '_':
		for i++; i < len(text); i++ {
			switch {
			case text[i] == '\a':
				return i + 1
			case text[i] == '\x1b' && i+1 < len(text) && text[i+1] == '\\':
				return i + 2
			case text[i] == '\x1b', text[i] == '\n':
				return i
			}
		}
		return i
	}
	for i < len(text) && text[i] >= 0x20 && text[i] <= 0x2f {
		i++
	}
	if i < len(text) && text[i] >= 0x30 && text[i] <= 0x7e {
		i++
	}
	return i
}
