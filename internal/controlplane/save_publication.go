// This file classifies the result of a save that publishes a new file by
// renaming it into place and then flushes its directory: whether the new
// file is the one every later read returns, and whether a failed save or
// read failed in storage, so that a later try can succeed.
package controlplane

import "errors"

// storageError is a read or save of a saved file that failed in storage:
// reading the file, or opening, writing, syncing, closing or renaming its new
// copy before the rename published it. The file kept its earlier content, and
// a later try can succeed once storage recovers, for example after space is
// freed or access restored. Only the store that owns the file wraps a failure
// in it, and never a missing file, content that fails to decode or validate,
// or a failed flush after the rename (unflushedSaveError).
type storageError struct {
	// err is the storage failure.
	err error
}

// unflushedSaveError is a save's result when its rename published the new
// file, so every later read returns it, but flushing the directory after the
// rename failed: until a later flush of that directory succeeds, a crash of
// the machine can bring back the earlier file. The save returns it as its own
// result, never joined with another error, and callers read it with
// savePublished.
type unflushedSaveError struct {
	// err is the directory flush's failure.
	err error
}

// Error says that the new file is in place and that its directory flush
// failed.
func (e *unflushedSaveError) Error() string {
	return "the new file is in place, but flushing its directory failed: " + e.err.Error()
}

// Unwrap returns the directory flush's failure.
func (e *unflushedSaveError) Unwrap() error {
	return e.err
}

// Error returns the storage failure's own text.
func (e *storageError) Error() string {
	return e.err.Error()
}

// Unwrap returns the storage failure.
func (e *storageError) Unwrap() error {
	return e.err
}

// savePublished reports whether err, the direct result of a save that
// returns unflushedSaveError, left the new file in place: no error, or a
// failed directory flush after the rename. Any other error, such as a failure
// before the rename, left the earlier file. It reads only that direct result,
// so an error joined with it does not count.
func savePublished(err error) bool {
	if err == nil {
		return true
	}
	_, unflushed := err.(*unflushedSaveError)
	return unflushed
}

// storageFailed reports whether err is or wraps a storageError: the read or
// save failed in storage, so a later try can succeed. Callers retry a save
// only when it also left the earlier file (!savePublished(err)).
func storageFailed(err error) bool {
	var failure *storageError
	return errors.As(err, &failure)
}
