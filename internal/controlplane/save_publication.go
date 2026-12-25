// This file classifies the result of a save that publishes a new file by
// renaming it into place and then flushes its directory: whether the new
// file is the one every later read returns.
package controlplane

type (
	// unflushedSaveError is a save's result when its rename published the new
	// file, so every later read returns it, but flushing the directory after
	// the rename failed: until a later flush of that directory succeeds, a
	// crash of the machine can bring back the earlier file. The save returns
	// it as its own result, never joined with another error, and callers read
	// it with savePublished.
	unflushedSaveError struct {
		// err is the directory flush's failure.
		err error
	}

	// keptComparisonError is the result of a build record save that closed a
	// build when the new record is in place and its directory flush
	// succeeded, so a crash keeps it too, but the closed build's private merge
	// comparison could not be removed. The comparison stays until the
	// server's next start removes it. The save returns it as its own result,
	// never joined with another error, and callers read it with
	// savePublished.
	keptComparisonError struct {
		// err is the removal's failure.
		err error
	}
)

// Error says that the new file is in place and that its directory flush
// failed.
func (e *unflushedSaveError) Error() string {
	return "the new file is in place, but flushing its directory failed: " + e.err.Error()
}

// Unwrap returns the directory flush's failure.
func (e *unflushedSaveError) Unwrap() error {
	return e.err
}

// Error says that the build closed and that its private merge comparison is
// still there.
func (e *keptComparisonError) Error() string {
	return "the build closed but its private merge comparison could not be removed: " + e.err.Error()
}

// Unwrap returns the removal's failure.
func (e *keptComparisonError) Unwrap() error {
	return e.err
}

// savePublished reports whether err, the direct result of a save that
// returns unflushedSaveError or keptComparisonError, left the new file in
// place: no error, a failed directory flush after the rename, or a closed
// build's comparison kept after the flush. Any other error, such as a failure
// before the rename, left the earlier file. It reads only that direct result,
// so an error joined with it does not count.
func savePublished(err error) bool {
	switch err.(type) {
	case nil, *unflushedSaveError, *keptComparisonError:
		return true
	default:
		return false
	}
}
