// This file implements read_check_output: bounded pages of one check
// operation's captured output, with an opaque code-owned cursor.
package controlplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sys/unix"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// browserCheckOutputBytes bounds one direct browser response before JSON
// encoding. The browser requests one page at a time and may read every page.
const browserCheckOutputBytes = 1 << 20

// browserCheckOutputKey identifies the authenticated owner's direct HTTP
// read. MCP calls use the smaller model-facing budget even for that owner.
type browserCheckOutputKey struct{}

// savedCheckOutput holds the opened original output and any appended import
// report. logEnd counts the original bytes before appending the report.
type savedCheckOutput struct {
	meta   outputMeta
	logEnd int64
	log    *os.File
	report *os.File
}

// opIDPattern is the shape of an operation ID: 32 lowercase hex digits.
var opIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ReadCheckOutput returns one page of an operation's captured UTF-8 output
// from the cursor, with the next cursor and original captured and dropped
// byte counts. Direct reads by the browser owner can receive up to 1 MiB
// per page. All other calls can receive up to 16 KiB.
// A saved output shorter than its accounting is an error, never an empty
// page. It requires an authenticated principal.
func (c *ControlPlane) ReadCheckOutput(ctx context.Context, p *genhighbay.ReadCheckOutputPayload) (res *genhighbay.CheckOutputPage, retErr error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if (p.OpID == nil) == (p.Cursor == nil) {
		return nil, genhighbay.MakeUnprocessable(errors.New("pass only op_id for the first page or only cursor for a later page"))
	}
	var opID string
	var offset int64
	if p.Cursor == nil {
		opID = *p.OpID
	} else {
		var err error
		opID, offset, err = decodeCursor(*p.Cursor)
		if err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
	}
	if principal.Kind == CallerTestRepair {
		if err := c.authorizeRepairOutput(ctx, opID); err != nil {
			return nil, err
		}
	}
	if principal.Kind == CallerLegacyCleanup {
		c.mu.RLock()
		feature, err := c.ownedLegacyCleanup(ctx)
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		candidate := feature.Delivery.Migration.Cleanup.Candidate
		if candidate == nil || candidate.ModuleCheck.OpID != opID {
			return nil, genhighbay.MakeNotFound(errors.New("this cleanup has no check with the requested operation ID"))
		}
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.read_check_output")
	span.SetAttributes(attribute.String("highbay.check.op_id", opID))
	defer func() { endCheckSpan(span, retErr) }()
	if !opIDPattern.MatchString(opID) || c.checkWorkDir == "" {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("no output exists for op_id %q", opID))
	}
	files, err := c.openSavedCheckOutput(ctx, filepath.Join(c.checkWorkDir, opID))
	if err != nil {
		return nil, err
	}
	if files == nil {
		return nil, genhighbay.MakeNotFound(fmt.Errorf("no output exists for op_id %q; it may still be running or was removed", opID))
	}
	defer files.close()
	meta := files.meta
	if offset > meta.Captured {
		return nil, genhighbay.MakeUnprocessable(errors.New("cursor is past the end of the output"))
	}
	pageBytes := maxCheckMessageBytes
	if browser, _ := ctx.Value(browserCheckOutputKey{}).(bool); browser {
		pageBytes = browserCheckOutputBytes
	}
	buf := make([]byte, min(int64(pageBytes), meta.Captured-offset))
	logBytes := min(int64(len(buf)), max(0, files.logEnd-offset))
	if logBytes > 0 {
		if n, err := files.log.ReadAt(buf[:logBytes], offset); int64(n) < logBytes {
			return nil, fmt.Errorf("the output of op_id %q ends before byte %d that its accounting records; its operation directory was changed: %w", opID, offset+logBytes, err)
		}
	}
	if int64(len(buf)) > logBytes {
		if _, err := files.report.ReadAt(buf[logBytes:], max(0, offset-files.logEnd)); err != nil {
			return nil, fmt.Errorf("read service import report of op_id %q: %w", opID, err)
		}
	}
	text, consumed := outputText(buf, offset+int64(len(buf)) == meta.Captured, pageBytes)
	page := &genhighbay.CheckOutputPage{Text: text, CapturedBytes: meta.Captured, DroppedBytes: meta.Dropped}
	if next := offset + int64(consumed); next < meta.Captured {
		cursor := encodeCursor(opID, next)
		page.NextCursor = &cursor
	}
	return page, nil
}

// openSavedCheckOutput inspects the original accounting and opens the files
// a log read would use, without reading their contents. Missing accounting
// means no log was saved. Damaged accounting or files return an error.
func (c *ControlPlane) openSavedCheckOutput(
	ctx context.Context, dir string,
) (_ *savedCheckOutput, retErr error) {
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.open_saved_check_output")
	span.SetAttributes(attribute.String("highbay.check.op_id", filepath.Base(dir)))
	defer func() { endCheckSpan(span, retErr) }()
	raw, found, err := readNoFollow(dir, outputMetaFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	opID := filepath.Base(dir)
	meta, err := decodeOutputMeta(raw)
	if err != nil {
		return nil, fmt.Errorf("decode the output accounting of op_id %q: %w", opID, err)
	}
	files := &savedCheckOutput{meta: meta, logEnd: meta.Captured}
	defer func() {
		if retErr != nil {
			files.close()
		}
	}()
	files.log, err = os.OpenFile(filepath.Join(dir, outputFile), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := files.log.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the output of op_id %q is not a regular file", opID)
	}
	if info.Size() < files.logEnd {
		return nil, fmt.Errorf("the output of op_id %q ends before byte %d that its accounting records; its operation directory was changed", opID, files.logEnd)
	}
	// An upgraded check has a report after its original last byte. Old
	// cursors retain their offsets even when the old log reached its cap.
	files.report, err = os.OpenFile(filepath.Join(dir, importReportFile), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err == nil {
		info, err := files.report.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > maxCheckLogBytes {
			return nil, errors.New("invalid service import report")
		}
		files.meta.Captured += info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return files, nil
}

// close releases the original log and optional report held for this read.
func (files *savedCheckOutput) close() {
	if files.log != nil {
		files.log.Close()
	}
	if files.report != nil {
		files.report.Close()
	}
}

// browserCheckOutput marks only the direct HTTP owner's call before the
// generated handler reads the page. It uses the trusted session principal.
func browserCheckOutput(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if principal, ok := PrincipalFromContext(r.Context()); ok && principal.Kind == CallerUser {
			r = r.WithContext(context.WithValue(r.Context(), browserCheckOutputKey{}, true))
		}
		next.ServeHTTP(w, r)
	})
}

// outputText converts raw capture bytes into at most limit bytes of UTF-8
// text, the text a caller receives, and returns it with the
// number of raw bytes it covers, where the next page starts. Each invalid
// byte becomes U+FFFD (3 bytes), as JSON encoding would make it, so the
// budget holds after transport. A character cut off at the end of raw is
// left for the next page unless atEnd. The first character always fits, so
// every page makes progress.
func outputText(raw []byte, atEnd bool, limit int) (string, int) {
	if len(raw) <= limit && utf8.Valid(raw) {
		return string(raw), len(raw)
	}
	var b strings.Builder
	b.Grow(min(len(raw), limit))
	i := 0
	for i < len(raw) {
		if !atEnd && !utf8.FullRune(raw[i:]) && i > 0 {
			break
		}
		r, size := utf8.DecodeRune(raw[i:])
		piece := string(raw[i : i+size])
		if r == utf8.RuneError && size == 1 {
			piece = string(utf8.RuneError)
		}
		if b.Len()+len(piece) > limit {
			break
		}
		b.WriteString(piece)
		i += size
	}
	return b.String(), i
}

// validText returns raw as valid UTF-8, each invalid byte replaced by
// U+FFFD as in outputText.
func validText(raw []byte) string {
	var b strings.Builder
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRune(raw[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.Write(raw[i : i+size])
		}
		i += size
	}
	return b.String()
}

// decodeOutputMeta strictly decodes a saved output accounting record: one
// JSON object with exactly the captured and dropped counts, both present
// and non-negative, and captured within the capture limit.
func decodeOutputMeta(raw []byte) (outputMeta, error) {
	var rec struct {
		Captured *int64 `json:"captured"`
		Dropped  *int64 `json:"dropped"`
	}
	if err := decodeObject(raw, &rec); err != nil {
		return outputMeta{}, err
	}
	switch {
	case rec.Captured == nil || rec.Dropped == nil:
		return outputMeta{}, errors.New("captured and dropped are required")
	case *rec.Captured < 0 || *rec.Dropped < 0 || *rec.Captured > maxCheckLogBytes:
		return outputMeta{}, fmt.Errorf("captured %d and dropped %d are out of range", *rec.Captured, *rec.Dropped)
	}
	return outputMeta{Captured: *rec.Captured, Dropped: *rec.Dropped}, nil
}

// decodeObject decodes raw, which must be exactly one JSON object
// (not null) with no trailing data, into v. Unknown fields are ignored:
// every record it reads is written only by the control plane into its
// private state folder, so a field a later build removed must not make
// the record unreadable.
func decodeObject(raw []byte, v any) error {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("the record is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the record")
	}
	return nil
}

// encodeCursor returns the opaque cursor for offset within operation id.
func encodeCursor(id string, offset int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id + ":" + strconv.FormatInt(offset, 10)))
}

// decodeCursor reads the referenced operation key and byte offset. Callers
// must authorize the referenced operation before they read any output.
func decodeCursor(cursor string) (string, int64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", 0, errors.New("cursor is malformed")
	}
	key, off, ok := strings.Cut(string(raw), ":")
	if !ok || key == "" {
		return "", 0, errors.New("cursor is malformed")
	}
	offset, err := strconv.ParseInt(off, 10, 64)
	if err != nil || offset < 0 {
		return "", 0, errors.New("cursor is malformed")
	}
	return key, offset, nil
}
