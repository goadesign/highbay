// This file completes the process tests on Linux, where no process runs from
// a private copy.
package selfexe

// lockInherited reports false: on Linux no process holds a copy's lock.
func lockInherited() bool { return false }
