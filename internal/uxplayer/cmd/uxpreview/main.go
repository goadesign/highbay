// Command uxpreview opens the real Highbay workspace on a synthetic,
// deterministically controlled project for an interactive browser review.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/goadesign/highbay/internal/uxplayer"
)

// main dispatches the preview and the private verification/check helper roles.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run owns the temporary project root and the interactive control loop.
func run(args []string) (err error) {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "fixture-check" {
		return uxplayer.FixtureCheck(os.Stdin, os.Stdout)
	}
	if len(args) == 4 && args[0] == "verify-run" {
		return uxplayer.FixtureVerification(args[1], args[2], args[3], self, os.Stdout, os.Stderr)
	}
	flags := flag.NewFlagSet("uxpreview", flag.ContinueOnError)
	name := flags.String("scenario", "build-turn-pause", "scenario: "+strings.Join(uxplayer.Names(), ", "))
	open := flags.Bool("open", false, "open the browser")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	source, err := os.Getwd()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	base := filepath.Join(cache, "highbay-uxpreview")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	root, err := os.MkdirTemp(base, "review-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	buildCache := filepath.Join(base, "go-cache")
	if err := os.MkdirAll(buildCache, 0o700); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	player, err := uxplayer.New(ctx, uxplayer.Config{
		Root: root, Source: source, BuildCache: buildCache, Executable: self,
	}, *name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, player.Close()) }()
	link, err := player.Link(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, link)
	fmt.Fprintln(os.Stderr, "Commands: step, state, reset, scenario <name>, link, quit")
	if *open {
		program := "xdg-open"
		if runtime.GOOS == "darwin" {
			program = "open"
		}
		if err := exec.CommandContext(ctx, program, link).Run(); err != nil {
			return fmt.Errorf("open browser: %w", err)
		}
	}
	lines := make(chan string)
	go readCommands(ctx, os.Stdin, lines)
	for {
		select {
		case <-ctx.Done():
			return nil
		case command, ok := <-lines:
			if !ok {
				lines = nil // also supports an automated driver with no stdin
				continue
			}
			if strings.TrimSpace(command) == "quit" {
				return nil
			}
			if err := control(ctx, player, command); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
	}
}

// readCommands feeds the interactive lines without blocking signal handling.
func readCommands(ctx context.Context, input io.Reader, lines chan<- string) {
	defer close(lines)
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		select {
		case lines <- scanner.Text():
		case <-ctx.Done():
			return
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

// control runs the same milestone operations available to the browser harness.
func control(ctx context.Context, player *uxplayer.Player, command string) error {
	word, rest, _ := strings.Cut(strings.TrimSpace(command), " ")
	var state uxplayer.State
	var err error
	switch word {
	case "":
		return nil
	case "step":
		state, err = player.Advance(ctx)
	case "reset", "scenario":
		state, err = player.Switch(ctx, strings.TrimSpace(rest))
	case "state":
		state, err = player.Current(ctx)
	case "link":
		var link string
		link, err = player.Link(ctx)
		if err == nil {
			fmt.Fprintln(os.Stdout, link)
		}
		return err
	default:
		return fmt.Errorf("unknown command %q", word)
	}
	if err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(state); err != nil {
		return err
	}
	if word == "reset" || word == "scenario" {
		link, err := player.Link(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, link)
	}
	return nil
}
