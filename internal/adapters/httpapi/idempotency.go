package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Idempotent record creates (spec S1 §6.6). A create request may carry an
// Idempotency-Key header. The server then derives the record id from the
// authenticated actor, the project, the record kind and the key instead of
// drawing a random one, so a repeated request meets the primary key of the
// first write. The server keeps no idempotency table: the record is the
// memory. A replay writes nothing and answers 200 with the stored record and
// Idempotent-Replay: true.
const (
	// IdempotencyKeyHeader is the optional request header of a record create.
	IdempotencyKeyHeader = "Idempotency-Key"
	// IdempotentReplayHeader marks a response that returns an earlier write.
	IdempotentReplayHeader = "Idempotent-Replay"
	// idempotencyIDBytes is the digest length kept in a derived id; it matches
	// the 12 random bytes of a generated id ("<kind>_<24 hex>").
	idempotencyIDBytes = 12
	// idempotencyDomain separates this derivation from any other use of the
	// same inputs.
	idempotencyDomain = "lv24-brain/idempotency/v1"
)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// requestIdempotencyKey returns the request's Idempotency-Key, "" when the
// header is absent. A malformed or repeated header answers 400 and returns
// false.
func requestIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	values := r.Header.Values(IdempotencyKeyHeader)
	if len(values) == 0 {
		return "", true
	}
	if len(values) > 1 || !idempotencyKeyPattern.MatchString(values[0]) {
		writeErrorCode(w, http.StatusBadRequest, "invalid_idempotency_key",
			"Idempotency-Key must be one value of 1-128 characters from A-Z, a-z, 0-9, '.', '_', ':' and '-'")
		return "", false
	}
	return values[0], true
}

// idempotentRecordID derives the record id of a keyed create, or returns ""
// without a key (the store then generates a random id). The actor and the
// project are part of the input, so one actor's key can never address another
// actor's record or a record of another project.
func idempotentRecordID(ctx context.Context, kind, projectID, key string) string {
	if key == "" {
		return ""
	}
	input := strings.Join([]string{idempotencyDomain, ports.ActorIDFromContext(ctx), projectID, kind, key}, "\x00")
	sum := sha256.Sum256([]byte(input))
	return kind + "_" + hex.EncodeToString(sum[:idempotencyIDBytes])
}

// storedReplay returns the record a keyed create already wrote, when it
// exists in the same project. A missing record, a read failure or a record of
// another project is not a replay.
func storedReplay[T any](ctx context.Context, id, projectID string, get func(context.Context, string) (T, error), project func(T) string) (T, bool) {
	var zero T
	if id == "" {
		return zero, false
	}
	record, err := get(ctx, id)
	if err != nil || project(record) != projectID {
		return zero, false
	}
	return record, true
}

// conflictReplay turns the primary-key conflict of a keyed create that lost
// a race with its own earlier attempt into a replay.
func conflictReplay[T any](ctx context.Context, err error, id, projectID string, get func(context.Context, string) (T, error), project func(T) string) (T, bool) {
	var zero T
	if id == "" || !errors.Is(err, domain.ErrConflict) {
		return zero, false
	}
	return storedReplay(ctx, id, projectID, get, project)
}

// writeReplay answers a repeated keyed create with the stored record.
func writeReplay(w http.ResponseWriter, record any) {
	w.Header().Set(IdempotentReplayHeader, "true")
	writeJSON(w, http.StatusOK, record)
}

func noteProject(record NoteRecord) string         { return record.ProjectID }
func decisionProject(record DecisionRecord) string { return record.ProjectID }
func attemptProject(record AttemptRecord) string   { return record.ProjectID }
func handoffProject(record HandoffRecord) string   { return record.ProjectID }
