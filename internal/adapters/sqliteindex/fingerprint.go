package sqliteindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// fingerprintFormat versions the fingerprint encoding. Changing documentArgs,
// relationArgs or the encoding below must bump it, so fingerprints written by
// an older build no longer match and every document is rewritten once. fp2
// adds the session columns of schema version 12 (machine, started_at,
// ended_at); fp3 adds the takeaway columns of schema version 13 (polarity,
// helpful_up, helpful_down); fp4 adds the external origin rows of schema
// version 14.
const fingerprintFormat = "fp4"

// documentFingerprint digests exactly the values a write binds: the document
// row (documentArgs), every relation row (relationArgs) and every external
// origin row (externalIDArgs). Two documents with
// the same fingerprint produce the same stored rows, so a reindex may skip the
// second write.
func documentFingerprint(doc ports.Document, projection projectionColumns) string {
	hasher := sha256.New()
	write := func(values []any) {
		for _, value := range values {
			_, _ = hasher.Write([]byte(encodeFingerprintValue(value)))
			_, _ = hasher.Write([]byte{0x1f})
		}
		_, _ = hasher.Write([]byte{0x1e})
	}
	_, _ = hasher.Write([]byte(fingerprintFormat))
	write(documentArgs(doc, projection))
	_, _ = hasher.Write([]byte("relations:" + strconv.Itoa(len(doc.Relations))))
	for _, relation := range doc.Relations {
		write(relationArgs(doc, relation))
	}
	_, _ = hasher.Write([]byte("external_ids:" + strconv.Itoa(len(doc.ExternalIDs))))
	for _, origin := range doc.ExternalIDs {
		write(externalIDArgs(doc, origin))
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// encodeFingerprintValue renders one bound value with its type, so NULL, an
// empty string and a zero never collide, and a string's length delimits it.
func encodeFingerprintValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "n"
	case string:
		return "s" + strconv.Itoa(len(typed)) + ":" + typed
	case int:
		return "i" + strconv.Itoa(typed)
	case int64:
		return "i" + strconv.FormatInt(typed, 10)
	case float64:
		return "f" + strconv.FormatFloat(typed, 'g', -1, 64)
	case bool:
		return "b" + strconv.FormatBool(typed)
	default:
		return fmt.Sprintf("%T:%v", value, value)
	}
}

// UpsertChangedProjectionBatch is UpsertProjectionBatch that writes only the
// documents whose stored row differs from what the write would bind, and
// reports how many it wrote. An unchanged document keeps its row, its
// full-text entry and its relations untouched, so a reindex of an unchanged
// corpus is a read-only pass. A document without a valid fingerprint (new,
// written by a binary that does not record one, or written after the guard was
// lost) is always written.
func (i *Index) UpsertChangedProjectionBatch(ctx context.Context, docs []ports.Document, contentHashes []string, stubs []bool) (int, error) {
	if len(contentHashes) != len(docs) || len(stubs) != len(docs) {
		return 0, domain.NewValidationError("index.document.projection",
			fmt.Sprintf("projection has %d hashes and %d stubs for %d documents", len(contentHashes), len(stubs), len(docs)))
	}
	if len(docs) == 0 {
		return 0, nil
	}
	projections := make([]projectionColumns, len(docs))
	fingerprints := make([]string, len(docs))
	for idx, doc := range docs {
		if err := validateContentHash(contentHashes[idx]); err != nil {
			return 0, err
		}
		if err := validateDocument(doc); err != nil {
			return 0, err
		}
		if err := validateRelations(doc); err != nil {
			return 0, err
		}
		if err := validateExternalIDs(doc); err != nil {
			return 0, err
		}
		projections[idx] = projectionColumns{contentHash: contentHashes[idx], stub: stubs[idx]}
		fingerprints[idx] = documentFingerprint(doc, projections[idx])
	}
	written := 0
	err := retryOnBusy(ctx, busyTimeout, func() error {
		count, err := i.upsertChangedOnce(ctx, docs, projections, fingerprints)
		written = count
		return err
	})
	return written, err
}

// upsertChangedOnce reads the stored fingerprints and writes the changed
// documents in one transaction. A batch with nothing to write never takes the
// write lock: the read-only transaction is rolled back.
func (i *Index) upsertChangedOnce(ctx context.Context, docs []ports.Document, projections []projectionColumns, fingerprints []string) (int, error) {
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("sqliteindex: begin batch of %d documents: %w", len(docs), err)
	}
	defer func() { _ = tx.Rollback() }()
	stored, err := storedFingerprints(ctx, tx, docs)
	if err != nil {
		return 0, err
	}
	changed := make([]int, 0, len(docs))
	for idx, doc := range docs {
		if stored[doc.ID] != fingerprints[idx] {
			changed = append(changed, idx)
		}
	}
	if len(changed) == 0 {
		return 0, nil
	}
	writer, err := newStmtWriter(ctx, tx)
	if err != nil {
		return 0, err
	}
	for _, idx := range changed {
		if err := writeDocumentWithFingerprint(ctx, writer, docs[idx], projections[idx], fingerprints[idx]); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("sqliteindex: commit batch of %d documents: %w", len(changed), err)
	}
	return len(changed), nil
}

// queryer runs a read inside the batch transaction.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// storedFingerprints returns the fingerprint of every document of the batch
// that has a row. The join drops a fingerprint whose document is gone.
func storedFingerprints(ctx context.Context, tx queryer, docs []ports.Document) (map[string]string, error) {
	args := make([]any, len(docs))
	for idx, doc := range docs {
		args[idx] = doc.ID
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(docs)), ",")
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.fingerprint FROM document_fingerprints f
		JOIN documents d ON d.id = f.id WHERE f.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("sqliteindex: read fingerprints: %w", err)
	}
	defer func() { _ = rows.Close() }()
	stored := make(map[string]string, len(docs))
	for rows.Next() {
		var id, fingerprint string
		if err := rows.Scan(&id, &fingerprint); err != nil {
			return nil, fmt.Errorf("sqliteindex: read fingerprints: %w", err)
		}
		stored[id] = fingerprint
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqliteindex: read fingerprints: %w", err)
	}
	return stored, nil
}
