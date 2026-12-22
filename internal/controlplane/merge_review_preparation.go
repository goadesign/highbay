// This file retains one immutable Git comparison for each eligible merge offer.
// The project owner serializes access to a slot and retires it with its build.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// mergeReviewPreparation identifies the Git objects a browser can review.
	mergeReviewPreparation struct {
		// ID binds current preparation inputs and the complete resulting tree.
		ID string `json:"id"`
		// Inputs distinguishes an equivalent request from a stale preparation.
		Inputs string `json:"inputs"`
		// Store is the generated folder in the project-owned slot.
		Store string `json:"store"`
		// Tree is the exact proposed integration tree in Store.
		Tree string `json:"tree"`
		// DesignPath names the generated design record when the merge writes one.
		DesignPath string `json:"design_path,omitempty"`
	}

	// mergeReviewInputs contains the sources the existing renderer and Git merge
	// read. The slot is separately scoped to this build and verification target.
	mergeReviewInputs struct {
		repo     string
		prefix   string
		branch   string
		base     string
		evidence mergedDesignEvidence
		layouts  map[string]json.RawMessage
		// recovery names the unresolved previous write this offer supersedes.
		recovery genhighbay.MergeReviewID
	}
)

const (
	// mergeReviewPreparationFile points to the immutable objects prepared in a slot.
	mergeReviewPreparationFile = "review.json"
	// mergeReviewRecordLimit reserves space for the tree, identity and its one
	// optional repository-relative document path.
	mergeReviewRecordLimit = 16 << 10
)

// prepareMergeReview reuses the same review ID and object store for equivalent
// inputs. Only a successful, current preparation replaces the previous one.
// The caller holds the offer's turn and owns the slot under private storage.
func prepareMergeReview(
	ctx context.Context, slot string, inputs mergeReviewInputs,
) (_ mergeReviewPreparation, _ mergeComparison, retErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	if err := checkMergeTip(ctx, inputs.repo, inputs.branch, inputs.base); err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	source, err := mergeReviewSourceKey(ctx, inputs)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	root, err := os.OpenRoot(slot)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	previous, err := readMergeReviewPreparation(root)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	if strings.HasPrefix(previous.Inputs, source+".") {
		key, err := mergeReviewInputKey(ctx, inputs, source, previous.DesignPath)
		if err != nil {
			return mergeReviewPreparation{}, mergeComparison{}, err
		}
		if previous.Inputs == key {
			if err := checkMergeTip(ctx, inputs.repo, inputs.branch, inputs.base); err != nil {
				return mergeReviewPreparation{}, mergeComparison{}, err
			}
			return previous, previous.comparison(slot, inputs.base), nil
		}
	}
	comparison, err := prepareMergeComparison(ctx, inputs.repo, inputs.prefix, inputs.branch,
		inputs.base, slot, inputs.evidence, inputs.layouts)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	published := false
	defer func() {
		if !published {
			retErr = errors.Join(retErr, root.RemoveAll(filepath.Base(comparison.repo)))
		}
	}()
	key, err := mergeReviewInputKey(ctx, inputs, source, comparison.designPath)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	next := mergeReviewPreparation{
		ID:         mergeReviewID(key, comparison.tree),
		Inputs:     key,
		Store:      filepath.Base(comparison.repo),
		Tree:       comparison.tree,
		DesignPath: comparison.designPath,
	}
	data, err := json.Marshal(next)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	if len(data) > mergeReviewRecordLimit {
		return mergeReviewPreparation{}, mergeComparison{}, errors.New("the merge review record is too large")
	}
	dir, err := root.Open(".")
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	if err := checkMergeTip(ctx, inputs.repo, inputs.branch, inputs.base); err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	published, err = writeAtomic(int(dir.Fd()), mergeReviewPreparationFile, data, false)
	if err != nil {
		return mergeReviewPreparation{}, mergeComparison{}, err
	}
	if previous.Store != "" {
		if err := root.RemoveAll(previous.Store); err != nil {
			return next, comparison, fmt.Errorf("retire the previous merge comparison: %w", err)
		}
	}
	return next, comparison, nil
}

// readMergeReviewPreparation reads the slot's current artifact. An empty result
// means there is no preparation yet. A malformed record never selects a path.
func readMergeReviewPreparation(root *os.Root) (mergeReviewPreparation, error) {
	file, err := root.OpenFile(mergeReviewPreparationFile,
		os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return mergeReviewPreparation{}, nil
	}
	if err != nil {
		return mergeReviewPreparation{}, err
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() {
		return mergeReviewPreparation{}, errors.Join(
			errors.New("the saved merge review is not a regular file"), statErr, file.Close())
	}
	data, err := io.ReadAll(io.LimitReader(file, mergeReviewRecordLimit+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return mergeReviewPreparation{}, err
	}
	var record mergeReviewPreparation
	if len(data) > mergeReviewRecordLimit || json.Unmarshal(data, &record) != nil {
		return mergeReviewPreparation{}, errors.New("the saved merge review could not be read")
	}
	suffix, ok := strings.CutPrefix(record.Store, "merge-comparison-")
	if !ok || suffix == "" || strings.ContainsAny(suffix, "/\\") ||
		!commitIDPattern.MatchString(record.Tree) || len(record.Inputs) != sha256.Size*4+1 ||
		record.ID != mergeReviewID(record.Inputs, record.Tree) {
		return mergeReviewPreparation{}, errors.New("the saved merge review has an invalid identity")
	}
	store, err := root.Lstat(record.Store)
	if err != nil {
		return mergeReviewPreparation{}, fmt.Errorf("open the saved merge comparison: %w", err)
	}
	if !store.IsDir() {
		return mergeReviewPreparation{}, errors.New("the saved merge comparison is not a directory")
	}
	return record, nil
}

// comparison binds the exact before and after objects to the private slot.
func (r mergeReviewPreparation) comparison(slot, base string) mergeComparison {
	return mergeComparison{
		repo: filepath.Join(slot, r.Store), base: base, tree: r.Tree, designPath: r.DesignPath,
	}
}

// mergeReviewSourceKey identifies the exact Git and run inputs that select
// the merged file tree before Highbay writes its report and layout.
func mergeReviewSourceKey(ctx context.Context, inputs mergeReviewInputs) (string, error) {
	ff, err := readMergeConfig(ctx, inputs.repo, "--get", "merge.ff")
	if err != nil {
		return "", err
	}
	run := inputs.evidence.run.Request
	key := sha256.New()
	for _, value := range []string{
		inputs.repo, inputs.prefix, inputs.branch, inputs.base, ff, string(inputs.recovery),
		run.Owner, run.RunID, run.Plan.CandidateCommit, run.Plan.SuiteCommit,
		inputs.evidence.run.State.Report.Digest,
	} {
		fmt.Fprintf(key, "%q\n", value)
	}
	return hex.EncodeToString(key.Sum(nil)), nil
}

// mergeReviewInputKey adds the layout and generated review bytes to the
// source key. A result with no design document does not need Git identity.
func mergeReviewInputKey(
	ctx context.Context, inputs mergeReviewInputs, source, designPath string,
) (string, error) {
	var rendered []byte
	if designPath != "" {
		who, err := runGitRead(ctx, inputs.repo, "var", "GIT_COMMITTER_IDENT")
		if err != nil {
			return "", err
		}
		name, _, _ := strings.Cut(string(who), " <")
		rendered, err = renderMergedDesign(nil, inputs.evidence, name, inputs.base)
		if err != nil {
			return "", err
		}
	}
	var layout []byte
	if len(inputs.layouts) != 0 {
		var err error
		layout, err = json.Marshal(inputs.layouts)
		if err != nil {
			return "", err
		}
	}
	key := sha256.New()
	fmt.Fprintf(key, "%q\n%q\n%q", designPath, layout, rendered)
	return source + "." + hex.EncodeToString(key.Sum(nil)), nil
}

// mergeReviewID includes the computed tree so losing and regenerating a slot
// cannot make an earlier review authorize a different result.
func mergeReviewID(inputs, tree string) string {
	digest := sha256.Sum256([]byte(inputs + "\x00" + tree))
	return hex.EncodeToString(digest[:])
}
