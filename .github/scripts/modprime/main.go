// Command modprime populates GOMODCACHE with the committed test module profiles
// and the synthetic test module closures and sum.golang.org verification tiles
// for the ordinary CI partitions before compiler-inputs saves the module
// archive. Real starter-template initialization (highbay init / scaffold.Init
// with scaffold.RunCommand) exercises networked first-run resolution and stays
// owned by the non-PR Full / starter and Full / generation jobs.
package main

import (
	"fmt"
	"os"

	"github.com/goadesign/highbay/internal/testmodule"
)

// main prepares the full compiler archive or just the modules for one root
// test profile.
func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = testmodule.PrimeCache()
	case len(os.Args) == 3 && os.Args[1] == "root":
		err = testmodule.PrimeRootTestModules(os.Args[2])
	default:
		fmt.Fprintln(os.Stderr, "usage: modprime [root declared|controlplane|project]")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "modprime:", err)
		os.Exit(1)
	}
}
