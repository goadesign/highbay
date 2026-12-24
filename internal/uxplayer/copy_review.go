// This file stops a fixture Builder on a real dirty checkout and observes
// the notice produced by the owner's browser recheck.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// copyReviewBranch keeps the fixture owner's work separate from the build.
	copyReviewBranch = "keep-library-notes"
	// copyReviewFile is the file the Builder finds on the other branch.
	copyReviewFile = "library-notes.txt"
	// copyReviewFileCount exceeds the five-name sample shown in Build.
	copyReviewFileCount = 15
)

// blockBuilderWorkingCopy records a review on the Builder's existing
// assignment, then observes the terminal between turns.
func blockBuilderWorkingCopy(ctx context.Context, ws *workspace) error {
	worker, err := fixtureCopyReviewBuilder(ws)
	if err != nil {
		return err
	}
	if _, err := command(ctx, worker.folder, "git", "switch", "-c", copyReviewBranch); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(worker.folder, copyReviewFile), []byte("Keep these notes.\n"), 0o600); err != nil {
		return err
	}
	_, err = worker.api.GetBuilderAssignment()(ctx, nil)
	var refusal *genhighbay.CopyOffBranch
	if !errors.As(err, &refusal) || refusal.UncommittedCount != 1 {
		return fmt.Errorf("expected a Builder refusal for one path: %w", err)
	}
	if err := ws.setTerminalStatus(worker.handle, "done"); err != nil {
		return err
	}
	ws.run.summary = "The Builder's copy holds one file for the person to review."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
			_, ok := item.Request.AsWorkingCopyReview()
			return ok
		})
	})
}

// expandBuilderCopyReview adds more files after the first observation so the
// owner's recheck must refresh the original review's evidence.
func expandBuilderCopyReview(_ context.Context, ws *workspace) error {
	worker, err := fixtureCopyReviewBuilder(ws)
	if err != nil {
		return err
	}
	for _, name := range copyReviewFollowupFiles() {
		path := filepath.Join(worker.folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte("Keep this note in "+name+".\n"), 0o600); err != nil {
			return err
		}
	}
	ws.run.summary = "More files appeared in the copy after the first check."
	return nil
}

// preserveExtraCopyFiles saves the extra fixture notes and leaves the first
// note for the next working-copy check to find.
func preserveExtraCopyFiles(ctx context.Context, ws *workspace) error {
	return preserveCopyFiles(ctx, ws, "Keep the additional notes", copyReviewFollowupFiles())
}

// preserveBuilderWorkingCopy saves the final note. The browser still needs
// to submit the owner's recheck before the Builder can resume.
func preserveBuilderWorkingCopy(ctx context.Context, ws *workspace) error {
	return preserveCopyFiles(ctx, ws, "Keep the library note", []string{copyReviewFile})
}

// preserveCopyFiles commits only the fixture paths the person decided to keep.
func preserveCopyFiles(ctx context.Context, ws *workspace, message string, files []string) error {
	worker, err := fixtureCopyReviewBuilder(ws)
	if err != nil {
		return err
	}
	paths := append([]string{"add", "--"}, files...)
	if _, err := command(ctx, worker.folder, "git", paths...); err != nil {
		return err
	}
	if _, err := command(ctx, worker.folder, "git", append([]string{"commit", "-m", message, "--"}, files...)...); err != nil {
		return err
	}
	ws.run.summary = "The person preserved the notes on their own branch."
	return nil
}

// readResumedBuilderCopy waits for the saved review to clear and Highbay's
// service notice to reach the same Builder before the worker reads again.
func readResumedBuilderCopy(ctx context.Context, ws *workspace) error {
	worker, err := fixtureCopyReviewBuilder(ws)
	if err != nil {
		return err
	}
	if err := awaitBuilderCopyNotice(ctx, ws, worker.handle); err != nil {
		return fmt.Errorf("observe the resumed Builder's notice: %w", err)
	}
	if _, err := worker.api.GetBuilderAssignment()(ctx, nil); err != nil {
		return err
	}
	if _, err := command(ctx, worker.folder, "git", "show", copyReviewBranch+":"+copyReviewFile); err != nil {
		return fmt.Errorf("read the notes preserved by the owner: %w", err)
	}
	ws.run.summary = "The same Builder resumed and the person's notes stayed on their branch."
	return nil
}

// awaitBuilderCopyNotice reads assignment notices from the full Project
// channel. The workspace's recent message preview excludes service posts.
func awaitBuilderCopyNotice(ctx context.Context, ws *workspace, handle string) error {
	for {
		view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
		if err != nil {
			return err
		}
		channel, err := invoke[genhighbay.TeamConversation](ctx, ws.user.GetTeamConversation(), nil)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(channel.Messages, func(message *genhighbay.TeamMessage) bool {
			return message.SenderRole == "service" &&
				strings.HasPrefix(message.Text, "@"+handle+" Highbay: your working copy passed the owner's recheck")
		}) {
			return nil
		}
		if _, err := ws.user.WaitForChanges()(ctx, &genhighbay.WaitForChangesPayload{Since: view.Version}); err != nil {
			return err
		}
	}
}

// copyReviewFollowupFiles names only the extra files owned by this fixture.
func copyReviewFollowupFiles() []string {
	files := make([]string, 0, copyReviewFileCount-1)
	for number := 1; number <= copyReviewFileCount-3; number++ {
		files = append(files, fmt.Sprintf("local-note-%02d.txt", number))
	}
	// These sort beyond the saved preview and have the same basename.
	return append(files, "review-a/rate.txt", "review-b/rate.txt")
}

// fixtureCopyReviewBuilder finds the one Builder in the two-service fixture.
func fixtureCopyReviewBuilder(ws *workspace) (scriptedWorker, error) {
	for _, worker := range ws.run.workers {
		if worker.role == "builder" {
			return worker, nil
		}
	}
	return scriptedWorker{}, errors.New("the copy review fixture has no Builder")
}
