package sqliteindex

// schemaStatements create the document table, its FTS5 mirror and the triggers
// that keep both in sync. They are idempotent, so opening an existing index is
// safe.
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS documents (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		title TEXT NOT NULL,
		body TEXT NOT NULL,
		updated_at INTEGER NOT NULL,
		content_updated_at INTEGER NOT NULL DEFAULT 0,
		valid_from INTEGER NOT NULL DEFAULT 0,
		valid_to INTEGER,
		superseded_by TEXT,
		supersedes TEXT,
		status TEXT NOT NULL DEFAULT '',
		confidence REAL NOT NULL DEFAULT 0,
		subtype TEXT NOT NULL DEFAULT '',
		scope TEXT NOT NULL DEFAULT 'project',
		topic_key TEXT NOT NULL DEFAULT '',
		occurrences INTEGER NOT NULL DEFAULT 1,
		pinned INTEGER NOT NULL DEFAULT 0,
		origin TEXT NOT NULL DEFAULT '',
		trust TEXT NOT NULL DEFAULT '',
		content_hash TEXT NOT NULL DEFAULT '',
		stub INTEGER NOT NULL DEFAULT 0,
		priority TEXT NOT NULL DEFAULT 'normal',
		due_at INTEGER,
		due_date TEXT,
		machine TEXT NOT NULL DEFAULT '',
		started_at INTEGER,
		ended_at INTEGER,
		polarity TEXT NOT NULL DEFAULT '',
		helpful_up INTEGER NOT NULL DEFAULT 0,
		helpful_down INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS documents_project_idx ON documents(project_id)`,
	`CREATE INDEX IF NOT EXISTS documents_content_hash_idx ON documents(project_id, content_hash)`,
	`CREATE INDEX IF NOT EXISTS documents_valid_idx ON documents(kind, valid_to)`,
	`CREATE INDEX IF NOT EXISTS documents_superseded_idx ON documents(superseded_by)`,
	`CREATE INDEX IF NOT EXISTS documents_subtype_idx ON documents(project_id, subtype)`,
	`CREATE INDEX IF NOT EXISTS documents_scope_idx ON documents(project_id, scope)`,
	`CREATE INDEX IF NOT EXISTS documents_topic_idx ON documents(project_id, kind, topic_key)`,
	`CREATE INDEX IF NOT EXISTS documents_started_idx ON documents(project_id, kind, started_at)`,
	// meta stores index metadata written together with a completed reindex:
	// index_generation (content digest), indexed_from (git HEAD plus dirty
	// flag) and schema_version. It is derived data and is dropped with the
	// tables, so a schema rebuild cannot keep stale provenance.
	`CREATE TABLE IF NOT EXISTS meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	)`,
	// relations is the derived projection of the typed relation frontmatter.
	// source_id is the project-scoped document key ("<project>/<record>") so a
	// source can be joined to its document; the relation target stays a record
	// id, because relations never cross projects.
	`CREATE TABLE IF NOT EXISTS relations (
		source_id TEXT NOT NULL,
		project_id TEXT NOT NULL,
		target_id TEXT NOT NULL,
		relation TEXT NOT NULL,
		status TEXT NOT NULL,
		confidence REAL NOT NULL DEFAULT 0,
		reason TEXT NOT NULL DEFAULT '',
		judged_at INTEGER,
		verdict_by TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (source_id, target_id, relation)
	)`,
	`CREATE INDEX IF NOT EXISTS relations_project_idx ON relations(project_id)`,
	`CREATE INDEX IF NOT EXISTS relations_target_idx ON relations(project_id, target_id)`,
	`CREATE INDEX IF NOT EXISTS relations_status_idx ON relations(project_id, status)`,
	// external_ids is the identity map: the derived projection of every
	// external origin of a record (source.external_id plus the
	// source.external_ids list). record_key is the project-scoped document key,
	// like relations.source_id; first_seen is RFC 3339 UTC or '' when unknown.
	`CREATE TABLE IF NOT EXISTS external_ids (
		record_key TEXT NOT NULL,
		system TEXT NOT NULL,
		external_id TEXT NOT NULL,
		first_seen TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (record_key, system, external_id)
	)`,
	`CREATE INDEX IF NOT EXISTS external_ids_lookup_idx ON external_ids(external_id, system)`,
	`CREATE VIRTUAL TABLE IF NOT EXISTS documents_fts USING fts5(
		title,
		body,
		content='documents',
		content_rowid='rowid',
		tokenize='unicode61 remove_diacritics 2'
	)`,
	`CREATE TRIGGER IF NOT EXISTS documents_after_insert AFTER INSERT ON documents BEGIN
		INSERT INTO documents_fts(rowid, title, body) VALUES (new.rowid, new.title, new.body);
	END`,
	`CREATE TRIGGER IF NOT EXISTS documents_after_delete AFTER DELETE ON documents BEGIN
		INSERT INTO documents_fts(documents_fts, rowid, title, body)
		VALUES ('delete', old.rowid, old.title, old.body);
	END`,
	`CREATE TRIGGER IF NOT EXISTS documents_after_update AFTER UPDATE ON documents BEGIN
		INSERT INTO documents_fts(documents_fts, rowid, title, body)
		VALUES ('delete', old.rowid, old.title, old.body);
		INSERT INTO documents_fts(rowid, title, body) VALUES (new.rowid, new.title, new.body);
	END`,
	// document_fingerprints holds, per document, the digest of the exact row
	// and relation values this engine wrote (documentFingerprint). A reindex
	// compares it with the digest of the document it is about to write and
	// skips an unchanged one. It was added within schema version 11: an older
	// binary ignores the table, and the guard triggers below delete the
	// fingerprint of every documents row any binary inserts, updates or
	// deletes, so a write that did not refresh the fingerprint can only make
	// the next reindex rewrite that document, never skip it.
	`CREATE TABLE IF NOT EXISTS document_fingerprints (
		id TEXT PRIMARY KEY,
		fingerprint TEXT NOT NULL
	)`,
	`CREATE TRIGGER IF NOT EXISTS documents_fingerprint_insert AFTER INSERT ON documents BEGIN
		DELETE FROM document_fingerprints WHERE id = new.id;
	END`,
	`CREATE TRIGGER IF NOT EXISTS documents_fingerprint_update AFTER UPDATE ON documents BEGIN
		DELETE FROM document_fingerprints WHERE id = old.id OR id = new.id;
	END`,
	`CREATE TRIGGER IF NOT EXISTS documents_fingerprint_delete AFTER DELETE ON documents BEGIN
		DELETE FROM document_fingerprints WHERE id = old.id;
	END`,
}

// fingerprintGuardTriggers are the triggers that invalidate fingerprints. When
// any of them is missing at open (first open by this engine, or a schema
// rebuild by a binary that does not know them), no stored fingerprint can be
// trusted and the table is emptied.
var fingerprintGuardTriggers = []string{
	"documents_fingerprint_insert",
	"documents_fingerprint_update",
	"documents_fingerprint_delete",
}

const upsertFingerprintSQL = `INSERT INTO document_fingerprints (id, fingerprint) VALUES (?, ?)
ON CONFLICT(id) DO UPDATE SET fingerprint = excluded.fingerprint`

const upsertSQL = `INSERT INTO documents (id, project_id, kind, title, body, updated_at, content_updated_at, valid_from, valid_to, superseded_by, supersedes, status, confidence, subtype, scope, topic_key, occurrences, pinned, origin, trust, content_hash, stub, priority, due_at, due_date, machine, started_at, ended_at, polarity, helpful_up, helpful_down)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	project_id = excluded.project_id,
	kind = excluded.kind,
	title = excluded.title,
	body = excluded.body,
	updated_at = excluded.updated_at,
	content_updated_at = excluded.content_updated_at,
	valid_from = excluded.valid_from,
	valid_to = excluded.valid_to,
	superseded_by = excluded.superseded_by,
	supersedes = excluded.supersedes,
	status = excluded.status,
	confidence = excluded.confidence,
	subtype = excluded.subtype,
	scope = excluded.scope,
	topic_key = excluded.topic_key,
	occurrences = excluded.occurrences,
	pinned = excluded.pinned,
	origin = excluded.origin,
	trust = excluded.trust,
	content_hash = excluded.content_hash,
	stub = excluded.stub,
	priority = excluded.priority,
	due_at = excluded.due_at,
	due_date = excluded.due_date,
	machine = excluded.machine,
	started_at = excluded.started_at,
	ended_at = excluded.ended_at,
	polarity = excluded.polarity,
	helpful_up = excluded.helpful_up,
	helpful_down = excluded.helpful_down`

const upsertMetaSQL = `INSERT INTO meta (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`

const deleteSQL = `DELETE FROM documents WHERE id = ?`

const deleteRelationsSQL = `DELETE FROM relations WHERE source_id = ?`

const deleteExternalIDsSQL = `DELETE FROM external_ids WHERE record_key = ?`

const insertExternalIDSQL = `INSERT INTO external_ids (record_key, system, external_id, first_seen)
VALUES (?, ?, ?, ?)
ON CONFLICT(record_key, system, external_id) DO NOTHING`

const upsertRelationSQL = `INSERT INTO relations (source_id, project_id, target_id, relation, status, confidence, reason, judged_at, verdict_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(source_id, target_id, relation) DO UPDATE SET
	project_id = excluded.project_id,
	status = excluded.status,
	confidence = excluded.confidence,
	reason = excluded.reason,
	judged_at = excluded.judged_at,
	verdict_by = excluded.verdict_by`

// schemaVersion is stored in SQLite's user_version. Bump it when the document
// id scheme or the table layout changes: the index is derived data, so a
// mismatch drops it and the caller reindexes from the Markdown sources.
// Version 2 scopes record ids by project ("<projectID>/<recordID>").
// Version 3 adds temporal validity (valid_from, valid_to, superseded_by,
// supersedes) and its indexes.
// Version 4 adds the ranking inputs (decision status, author confidence).
// Version 5 adds the derived relations table for listings and backlinks.
// Version 6 adds the engram-compatible classification (subtype, scope,
// topic_key, occurrences) and its filters.
// Version 7 adds the pinned flag used by the pin ranking signal.
// Version 8 adds content_updated_at, the last text change: --since compares it
// so a review, snooze or validity write does not re-report the whole corpus.
// Version 9 projects the record provenance (origin, trust) so the ranking trust
// term scores the record instead of staying neutral; rows written before it
// keep empty values and rank as unknown trust.
// Version 10 adds the derived projection columns content_hash (normalized
// kind+title+body, used to collapse duplicates across clones) and stub (a
// low-signal record the retrieval hides by default), plus the meta table that
// records index_generation, indexed_from and schema_version.
// Version 11 adds the idea scheduling projection (priority, due_at as Unix
// milliseconds, due_date as a local YYYY-MM-DD string). Ideas do not write
// content_updated_at, so the reindex projects updated_at there.
// Version 12 adds the session projection (machine, started_at and ended_at as
// Unix nanoseconds, NULL when absent) and its start index; the session status
// reuses the status column. The rebuild drops document_fingerprints with the
// other tables and recreates its guard triggers, and the fingerprint covers
// the new columns because they are part of documentArgs.
// Version 13 adds the takeaway projection (polarity, helpful_up,
// helpful_down); a takeaway reuses status, scope, subtype (category),
// occurrences (seen), confidence, origin and trust. Like version 12 it is a
// drop-and-rebuild: the fingerprint table and its guard triggers are
// recreated, and fingerprint format fp3 covers the new columns.
// Version 14 adds the identity map: the external_ids table (record_key,
// system, external_id, first_seen) with an (external_id, system) lookup index
// that serves lookups with and without a system. Its rows are written and
// cleared with the document row. It is a drop-and-rebuild like version 13,
// and fingerprint format fp4 covers the origin rows.
const schemaVersion = 14

// dropStatements remove everything schemaStatements creates. Triggers go
// first because they reference the tables.
var dropStatements = []string{
	`DROP TRIGGER IF EXISTS documents_fingerprint_insert`,
	`DROP TRIGGER IF EXISTS documents_fingerprint_update`,
	`DROP TRIGGER IF EXISTS documents_fingerprint_delete`,
	`DROP TABLE IF EXISTS document_fingerprints`,
	`DROP TRIGGER IF EXISTS documents_after_insert`,
	`DROP TRIGGER IF EXISTS documents_after_delete`,
	`DROP TRIGGER IF EXISTS documents_after_update`,
	`DROP TABLE IF EXISTS relations`,
	`DROP TABLE IF EXISTS external_ids`,
	`DROP TABLE IF EXISTS documents_fts`,
	`DROP TABLE IF EXISTS documents`,
	`DROP TABLE IF EXISTS meta`,
}
