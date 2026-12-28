// This file classifies the result of a save that publishes a new file by
// renaming it into place, flushes its directory and may then remove files
// that only the earlier file used: whether the new file is the one every
// later read returns, and whether a failed save or read failed in storage, so
// that a later try can succeed.
package controlplane

import "errors"

// storageError is a read or save of a saved file that failed in storage:
// reading the file, or opening, writing, syncing, closing or renaming its new
// copy before the rename published it. The file kept its earlier content, and
// a later try can succeed once storage recovers, for example after space is
// freed or access restored. Only the store that owns the file wraps a failure
// in it, and never a missing file, content that fails to decode or validate,
// a failed flush after the rename (unflushedSaveError), or a failed removal
// after the flush (leftoverFilesError).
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

// leftoverFilesError is a save's result when its rename published the new
// file and the directory flush made it survive a crash, but removing files
// that only the earlier file used then failed. Every later read returns the
// new file; the leftover files stay until a later removal succeeds. The save
// returns it as its own result, never joined with another error, and callers
// read it with savePublished.
type leftoverFilesError struct {
	// err is the removal's failure.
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

// Error says that the new file is in place and that removing files it no
// longer uses failed.
func (e *leftoverFilesError) Error() string {
	return "the new file is in place, but removing files it no longer uses failed: " + e.err.Error()
}

// Unwrap returns the removal's failure.
func (e *leftoverFilesError) Unwrap() error {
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
// returns unflushedSaveError or leftoverFilesError, left the new file in
// place: no error, a failed directory flush after the rename, or a failed
// removal of files the new file no longer uses. Any other error, such as a
// failure before the rename, left the earlier file. It reads only that direct
// result, so an error joined with it does not count.
func savePublished(err error) bool {
	switch err.(type) {
	case nil, *unflushedSaveError, *leftoverFilesError:
		return true
	}
	return false
}

// publishedSaveCaveat says, as a clause for the owner, what a save whose
// err is a published failure (savePublished) left unfinished: a failed flush
// can be undone by a restart of the computer, and leftover files stay until
// the next server start removes them.
func publishedSaveCaveat(err error) string {
	if _, unflushed := err.(*unflushedSaveError); unflushed {
		return "a disk error means restarting this computer can undo it"
	}
	return "Highbay couldn't remove files it no longer uses, which the next server start removes"
}

// storageFailed reports whether err is or wraps a storageError: the read or
// save failed in storage, so a later try can succeed. Callers retry a save
// only when it also left the earlier file (!savePublished(err)).
func storageFailed(err error) bool {
	var failure *storageError
	return errors.As(err, &failure)
}
