// Package gomod defines directory replacement paths in Highbay module snapshots.
package gomod

import (
	"io/fs"
	"strings"
)

// Entry identifies a direct child of a module source directory without
// reading its contents or following a symbolic link.
type Entry struct {
	Name string
	Type fs.FileMode
}

// EvaluatorDir is reserved for the temporary design evaluator.
const EvaluatorDir = "highbay_designeval"

// LocalReplacementDir returns a clean module-relative replacement directory
// such as "platform" for "./platform". The root and evaluator paths are reserved.
func LocalReplacementDir(target string) (string, bool) {
	dir, relative := strings.CutPrefix(target, "./")
	if !relative || dir == "." || !fs.ValidPath(dir) || strings.ContainsAny(dir, "\\\x00") ||
		dir == EvaluatorDir || strings.HasPrefix(dir, EvaluatorDir+"/") {
		return "", false
	}
	return dir, true
}
