// This file tells the machine a terminal address names.

package hc

import "strings"

// IsLocal reports whether address names a terminal on the Herdr Core the
// client is connected to, such as "t7", rather than one on a machine that
// core added with `hc machine add`, which the core lists, routes and reports
// events for as "studio/t7". An empty address names no terminal.
func IsLocal(address string) bool {
	return address != "" && !strings.ContainsRune(address, '/')
}
