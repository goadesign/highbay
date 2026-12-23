// Discover lists a bounded page from the paths that a finding or check names.
package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// adoptionFileSearch binds a position to one authorized file set and query.
type adoptionFileSearch struct {
	key    string
	query  string
	offset int64
}

// adoptionFilePageSize limits the number of paths handed to the reader at once.
const adoptionFilePageSize = 15

// newAdoptionFileSearch checks that a cursor belongs to the supplied file set
// and applied search. The fixed-size key keeps long queries out of the cursor.
func newAdoptionFileSearch(scope string, query, cursor *string) (adoptionFileSearch, error) {
	var search adoptionFileSearch
	if query != nil {
		search.query = strings.ToLower(*query)
	}
	digest := sha256.Sum256([]byte(scope + "\x00" + search.query))
	search.key = hex.EncodeToString(digest[:])
	if cursor != nil {
		key, offset, err := decodeCursor(*cursor)
		if err != nil || key != search.key || offset%adoptionFilePageSize != 0 {
			return adoptionFileSearch{}, genhighbay.MakeUnprocessable(
				errors.New("the cursor is invalid or belongs to another file list or search"))
		}
		search.offset = offset
	}
	return search, nil
}

// matches accepts a literal query in the exact path or the label shown in Discover.
func (s adoptionFileSearch) matches(path string) bool {
	return strings.Contains(strings.ToLower(path), s.query) ||
		strings.Contains(strings.ToLower(workingCopyDisplayName(path)), s.query)
}

// onPage admits the match numbered total, counting from one, to the bounded page.
func (s adoptionFileSearch) onPage(total, shown int) bool {
	return int64(total) > s.offset && shown < adoptionFilePageSize
}

// cursors gives the neighboring pages after the entire selection was counted.
// A first page with no matches is valid. A nonzero offset beyond it is not.
func (s adoptionFileSearch) cursors(total, shown int) (previous, next *string, err error) {
	if s.offset != 0 && s.offset >= int64(total) {
		return nil, nil, genhighbay.MakeUnprocessable(errors.New("the cursor is past the end of the matching files"))
	}
	if s.offset > 0 {
		previous = new(encodeCursor(s.key, s.offset-adoptionFilePageSize))
	}
	if end := s.offset + int64(shown); end < int64(total) {
		next = new(encodeCursor(s.key, end))
	}
	return previous, next, nil
}
