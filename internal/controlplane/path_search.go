// This file selects the page of changed paths that match the owner's search in
// Build's file listings: the Builder's working copy and a finished service's
// commits. A continuation belongs to one listing and one search, so it never
// continues a different list.
package controlplane

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// pathSearch is one listing's search and the position a continuation reached.
type pathSearch struct {
	// text is the lowercase search text, empty when every path matches.
	text string
	// scope binds a continuation to the listing's identity and the search.
	scope string
	// offset counts the matches earlier pages showed.
	offset int
}

// filePageSize bounds the number of path names in one browser response.
const filePageSize = 50

// newPathSearch reads the search and continuation for the listing named by
// listing. A continuation from another listing or search is a conflict, and
// one that does not parse is unprocessable.
func newPathSearch(listing string, query, cursor *string) (pathSearch, error) {
	search := pathSearch{}
	if query != nil {
		search.text = strings.ToLower(*query)
	}
	scope := sha256.Sum256([]byte(listing + "\x00" + search.text))
	search.scope = hex.EncodeToString(scope[:])
	if cursor == nil {
		return search, nil
	}
	encoded, value, ok := strings.Cut(*cursor, ".")
	offset, err := strconv.Atoi(value)
	if !ok || len(encoded) != len(search.scope) || err != nil || offset < 1 {
		return pathSearch{}, genhighbay.MakeUnprocessable(errors.New("Open the list again to start a new search."))
	}
	if encoded != search.scope {
		return pathSearch{}, genhighbay.MakeConflict(errors.New("The list or its search changed. Reopen the list."))
	}
	search.offset = offset
	return search, nil
}

// gitPathKey preserves a path's exact bytes in browser selections.
func gitPathKey(path string) genhighbay.GitPathKey {
	return genhighbay.GitPathKey(base64.RawURLEncoding.EncodeToString([]byte(path)))
}

// matches keeps a path whose label or exact path contains the search. A path
// that is not UTF-8 is searched by its label alone, so a typed U+FFFD never
// matches a bad byte.
func (s pathSearch) matches(path, label string) bool {
	return strings.Contains(strings.ToLower(label), s.text) ||
		utf8.ValidString(path) && strings.Contains(strings.ToLower(path), s.text)
}

// onPage reports whether the match numbered total, counting from one, belongs
// on this page when the page already holds shown paths.
func (s pathSearch) onPage(total, shown int) bool {
	return total > s.offset && shown < filePageSize
}

// next is the continuation after a page that showed shown of total matches,
// or nil when the page reached the last match.
func (s pathSearch) next(total, shown int) *string {
	position := s.offset + shown
	if position >= total {
		return nil
	}
	cursor := s.scope + "." + strconv.Itoa(position)
	return &cursor
}
