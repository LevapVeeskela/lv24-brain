package httpapi

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Session transcripts (S4 §6.2): a redacted, gzip-compressed JSONL upload of
// a session at capture level full, at most ports.MaxTranscriptCompressedBytes
// on the wire and ports.MaxTranscriptDecompressedBytes inflated. One file per
// session under Config.TranscriptDir, named only from the validated session
// id, written to a temporary file and renamed; never stored in Postgres.

const (
	transcriptDisabledCode    = "transcript_upload_disabled"
	transcriptNotGzipCode     = "transcript_not_gzip"
	transcriptTooLargeCode    = "transcript_too_large"
	transcriptUnavailableCode = "transcript_storage_unavailable"
	transcriptFileSuffix      = ".jsonl.gz"
	transcriptDirMode         = 0o700
	transcriptFileMode        = 0o600
)

var (
	errTranscriptNotGzip  = errors.New("transcript is not gzip")
	errTranscriptTooLarge = errors.New("transcript is too large")
	// transcriptMaxCompressed and transcriptMaxDecompressed are the upload
	// limits; variables only so tests can lower them.
	transcriptMaxCompressed   int64 = ports.MaxTranscriptCompressedBytes
	transcriptMaxDecompressed int64 = ports.MaxTranscriptDecompressedBytes
)

// transcriptPath returns the file of a session transcript. The id must pass
// domain.IsSessionID (lowercase letters, digits and dashes only), so the
// name has no separator; the result is checked to stay inside dir anyway.
func transcriptPath(dir, sessionID string) (string, error) {
	if !domain.IsSessionID(sessionID) {
		return "", fmt.Errorf("transcript: %q is not a session id", sessionID)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("transcript: resolve directory: %w", err)
	}
	path := filepath.Join(root, sessionID+transcriptFileSuffix)
	if filepath.Dir(path) != root || strings.ContainsAny(sessionID, `/\:`) {
		return "", fmt.Errorf("transcript: %q leaves the transcript directory", sessionID)
	}
	return path, nil
}

type transcriptResponse struct {
	SessionID         string `json:"sessionId"`
	Bytes             int64  `json:"bytes"`
	DecompressedBytes int64  `json:"decompressedBytes"`
	Replaced          bool   `json:"replaced"`
}

// postSessionTranscript is POST /v1/sessions/{id}/transcript. The owning
// machine may replace an earlier upload.
func (a *API) postSessionTranscript(w http.ResponseWriter, r *http.Request) {
	machineID, ok := requireMachine(w, r)
	if !ok {
		return
	}
	id, ok := sessionPathID(w, r)
	if !ok {
		return
	}
	if !a.requireOwnedSession(w, r, id, machineID) {
		return
	}
	if !a.capturePolicy(r).TranscriptUpload {
		writeErrorCode(w, http.StatusForbidden, transcriptDisabledCode, "the server does not accept transcript uploads")
		return
	}
	session, err := a.store.GetWorkSession(r.Context(), id)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	if session.Capture != domain.CaptureFull {
		writeErrorCode(w, http.StatusBadRequest, captureLevelExceededCode, "a transcript needs a session captured at level full")
		return
	}
	if strings.TrimSpace(a.cfg.TranscriptDir) == "" {
		writeErrorCode(w, http.StatusServiceUnavailable, transcriptUnavailableCode, "the server has no transcript directory")
		return
	}
	path, err := transcriptPath(a.cfg.TranscriptDir, id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	response, err := a.storeTranscript(w, r, id, path)
	switch {
	case errors.Is(err, errBodyTooLarge), errors.Is(err, errTranscriptTooLarge):
		writeErrorCode(w, http.StatusRequestEntityTooLarge, transcriptTooLargeCode, "the transcript exceeds the size limit")
	case errors.Is(err, errTranscriptNotGzip):
		writeErrorCode(w, http.StatusBadRequest, transcriptNotGzipCode, "the transcript body must be gzip")
	case err != nil:
		a.writeError(w, r, err)
	default:
		response.SessionID = id
		writeJSON(w, http.StatusCreated, response)
	}
}

// lockTranscript serializes the critical section of transcript publishing
// (stat, rename, chmod) per session id using a 64-way FNV-1a stripe.
func (a *API) lockTranscript(sessionID string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(sessionID))
	mu := &a.transcriptLocks[h.Sum32()%uint32(len(a.transcriptLocks))]
	mu.Lock()
	return mu.Unlock
}

// storeTranscript streams the body to a temporary file next to path while
// inflating it to count the decompressed size, then renames it into place.
// Nothing is buffered whole; any failure removes the temporary file.
func (a *API) storeTranscript(w http.ResponseWriter, r *http.Request, sessionID, path string) (response transcriptResponse, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, transcriptDirMode); err != nil {
		return response, fmt.Errorf("transcript: create directory: %w", err)
	}
	temp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return response, fmt.Errorf("transcript: create temporary file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = temp.Close()
			_ = os.Remove(temp.Name())
		}
	}()
	body := http.MaxBytesReader(w, r.Body, transcriptMaxCompressed)
	counted := &countingWriter{w: temp}
	// The gzip reader reads through buffered, so whatever it read ahead
	// past the end of the stream is still visible there.
	buffered := bufio.NewReader(io.TeeReader(body, counted))
	inflated, err := inflateCount(buffered)
	if err != nil {
		return response, err
	}
	// Trailing bytes after the gzip stream are refused, not stored.
	if buffered.Buffered() > 0 {
		return response, errTranscriptNotGzip
	}
	if extra, readErr := io.Copy(counted, body); readErr != nil || extra > 0 {
		if readErr != nil {
			return response, transcriptReadError(readErr)
		}
		return response, errTranscriptNotGzip
	}
	// CreateTemp already makes the file 0600; Chmod only fails where modes
	// do not exist (Windows), where the directory keeps other users out.
	_ = temp.Chmod(transcriptFileMode)
	if err = temp.Sync(); err != nil {
		return response, fmt.Errorf("transcript: sync: %w", err)
	}
	if err = temp.Close(); err != nil {
		return response, fmt.Errorf("transcript: close: %w", err)
	}
	unlock := a.lockTranscript(sessionID)
	defer unlock()
	_, statErr := os.Stat(path)
	if err = os.Rename(temp.Name(), path); err != nil {
		return response, fmt.Errorf("transcript: rename: %w", err)
	}
	_ = os.Chmod(path, transcriptFileMode)
	return transcriptResponse{Bytes: counted.n, DecompressedBytes: inflated, Replaced: statErr == nil}, nil
}

// inflateCount reads a gzip stream to its end and returns its decompressed
// size, refusing more than ports.MaxTranscriptDecompressedBytes.
func inflateCount(source io.Reader) (int64, error) {
	reader, err := gzip.NewReader(source)
	if err != nil {
		return 0, transcriptReadError(err)
	}
	reader.Multistream(false)
	n, err := io.Copy(io.Discard, io.LimitReader(reader, transcriptMaxDecompressed+1))
	if err != nil {
		return 0, transcriptReadError(err)
	}
	if n > transcriptMaxDecompressed {
		return 0, errTranscriptTooLarge
	}
	if err := reader.Close(); err != nil {
		return 0, transcriptReadError(err)
	}
	return n, nil
}

// transcriptReadError classifies a read failure of the upload.
func transcriptReadError(err error) error {
	var maxErr *http.MaxBytesError
	switch {
	case errors.As(err, &maxErr):
		return errBodyTooLarge
	case errors.Is(err, gzip.ErrHeader), errors.Is(err, gzip.ErrChecksum),
		errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return errTranscriptNotGzip
	default:
		if strings.Contains(err.Error(), "flate") {
			return errTranscriptNotGzip
		}
		return fmt.Errorf("transcript: read body: %w", err)
	}
}

// countingWriter counts the bytes written through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
