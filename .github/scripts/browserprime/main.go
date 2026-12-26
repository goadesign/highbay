// Command browserprime compiles the generated modules used by the browser
// journeys. The repository's own go test -c cannot see these temporary modules.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/uxplayer"
)

// main runs from the checkout root with the browser archive's cache directories.
func main() {
	if err := prime(); err != nil {
		fmt.Fprintln(os.Stderr, "browserprime:", err)
		os.Exit(1)
	}
}

// prime keeps only Go's module and package caches after both builds.
func prime() (err error) {
	scratch, err := os.MkdirTemp("", "highbay-browser-prime-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	dir := filepath.Join(scratch, "project")
	if err := uxplayer.PrepareVerificationFixture(context.Background(), ".", dir, os.Getenv("GOCACHE")); err != nil {
		return err
	}

	// Compile with verification's flags. Any missing download must fail
	// preparation before Integration restores the archive for offline builds.
	for _, module := range []string{dir, filepath.Join(dir, gomod.TestModuleDir)} {
		cmd := exec.Command("go", "build", "-mod=readonly", "./...")
		cmd.Dir = module
		cmd.Env = append(designeval.GoEnv(), "GOPROXY=off")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("compile %s: %w", module, err)
		}
	}
	return nil
}
