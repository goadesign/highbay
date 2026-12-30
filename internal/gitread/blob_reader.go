// This file streams objects selected by a committed tree through one Git process.
package gitread

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

type (
	// BlobReader streams blobs from one local repository without fetching.
	// Callers select regular entries from the committed tree before opening
	// their object IDs. Close each blob before opening the next, then close
	// the reader to release its subprocess.
	BlobReader struct {
		// ctx bounds every request and the subprocess lifetime.
		ctx context.Context
		// repo must name the local object database for the caller's tree.
		repo string
		// cmd and its two pipes belong to this reader after the first Open.
		cmd    *exec.Cmd
		input  io.WriteCloser
		output *bufio.Reader
		// active means the response body or separator is still unread.
		active bool
	}

	// gitBlob reads exactly one cat-file response body before the separator.
	gitBlob struct {
		source *BlobReader
		body   io.LimitedReader
	}
)

// ErrMissingObject marks a blob Git explicitly reported missing in its object database.
var ErrMissingObject = errors.New("Git object is missing")

// NewBlobReader creates a reader that starts Git on the first Open call.
func NewBlobReader(ctx context.Context, repo string) *BlobReader {
	return &BlobReader{ctx: ctx, repo: repo}
}

// Open streams the bytes for a full Git blob ID. An error leaves the caller
// responsible for closing the reader rather than continuing the session.
func (s *BlobReader) Open(oid string) (io.ReadCloser, error) {
	if !validObjectID(oid) {
		return nil, errors.New("invalid Git blob ID")
	}
	if s.active {
		return nil, errors.New("close the previous Git blob before reading another")
	}
	if err := s.start(); err != nil {
		return nil, s.readError(err)
	}
	s.active = true
	if _, err := fmt.Fprintln(s.input, oid); err != nil {
		return nil, fmt.Errorf("request Git blob %s: %w", oid, s.readError(err))
	}
	header, err := s.output.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("read Git blob %s: %w", oid, s.readError(err))
	}
	fields := strings.Fields(string(header))
	if len(fields) == 2 && fields[0] == oid && fields[1] == "missing" {
		s.active = false
		return nil, fmt.Errorf("Git blob %s: %w", oid, ErrMissingObject)
	}
	if len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
		return nil, fmt.Errorf("Git blob %s is missing or unreadable", oid)
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return nil, fmt.Errorf("Git blob %s has an invalid size", oid)
	}
	return &gitBlob{source: s, body: io.LimitedReader{R: s.output, N: size}}, nil
}

// Close releases Git. If a read ended early, it stops Git without waiting
// for the remainder of that blob to drain.
func (s *BlobReader) Close() error {
	if s.cmd == nil {
		return nil
	}
	if s.active {
		return errors.Join(errors.New("a Git blob was left open"), s.cmd.Process.Kill(), s.cmd.Wait())
	}
	return errors.Join(s.input.Close(), s.cmd.Wait())
}

// Read returns bytes from the current blob, up to the size Git has announced.
func (b *gitBlob) Read(data []byte) (int, error) {
	n, err := b.body.Read(data)
	return n, b.source.readError(err)
}

// Close consumes Git's separator and releases the source for its next read.
func (b *gitBlob) Close() error {
	if _, err := io.CopyN(io.Discard, &b.body, b.body.N); err != nil {
		return b.source.readError(err)
	}
	separator, err := b.source.output.ReadByte()
	if err != nil {
		return b.source.readError(err)
	}
	if separator != '\n' {
		return errors.New("Git did not terminate the blob")
	}
	b.source.active = false
	return nil
}

// readError preserves the context cause when Git's pipe closes on cancellation.
func (s *BlobReader) readError(err error) error {
	if cause := s.ctx.Err(); err != nil && cause != nil {
		return cause
	}
	return err
}

// start opens the operation's one streaming Git subprocess.
func (s *BlobReader) start() error {
	if s.cmd != nil {
		return nil
	}
	cmd := Command(s.ctx, s.repo, "cat-file", "--batch")
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Join(err, input.Close())
	}
	if err := cmd.Start(); err != nil {
		return errors.Join(err, input.Close(), output.Close())
	}
	s.input, s.output, s.cmd = input, bufio.NewReader(output), cmd
	return nil
}

// validObjectID accepts full SHA-1 and SHA-256 IDs emitted by Git.
func validObjectID(oid string) bool {
	return (len(oid) == 40 || len(oid) == 64) && strings.IndexFunc(oid, func(c rune) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	}) < 0
}
