// This file tests the record boundary of a streamed Git tree.
package gitread

import (
	"bufio"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadTreeEntriesRejectsMalformedRecords verifies that a partial entry or
// invalid object metadata cannot enter a caller's tree.
func TestReadTreeEntriesRejectsMalformedRecords(t *testing.T) {
	t.Parallel()
	oid := strings.Repeat("1", 40)
	valid := "100644 blob " + oid + "\tmodule/first\x00"
	cases := []struct {
		name string
		last string
		want string
	}{
		{"missing terminator", "100644 blob " + oid + "\tmodule/last", "EOF"},
		{"wrong object type", "100755 tree " + oid + "\tmodule/last\x00", "without a blob"},
		{"wrong mode", "040000 tree " + oid + "\tmodule/last\x00", "invalid file mode"},
		{"bad object ID", "160000 commit not-an-id\tmodule/last\x00", "invalid object ID"},
		{"outside prefix", "100644 blob " + oid + "\tmodule-sibling/last\x00", "invalid tree entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			records := bufio.NewReader(strings.NewReader(valid + tc.last))
			var seen []TreeEntry
			err := readTreeEntries(records, "module/", func(entry TreeEntry) { seen = append(seen, entry) })
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, []TreeEntry{{Path: "first", Mode: "100644", ObjectID: oid}}, seen)
		})
	}
}
