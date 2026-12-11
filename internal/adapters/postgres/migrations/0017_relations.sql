-- 0017_relations.sql - typed relations between knowledge records on the
-- server (S4 §8). Forward-only migration: there is intentionally no down
-- migration. Every statement is idempotent so a partially applied run can be
-- repeated.
--
-- In local and git mode a relation lives in the frontmatter of its source
-- record; on the server it is a row. from_kind/from_id is the record that
-- carries the relation, to_kind/to_id the related record of the same project.
-- type is the verb (domain.RelationKind), status pending | accepted |
-- rejected. verdict holds the judge metadata ({"judgedAt", "verdictBy"}),
-- empty for an unjudged relation. created_by is the user who wrote the row.
--
-- There is no foreign key to the four knowledge tables (a relation may point
-- at any of them): a read joins both ends through the reader's visibility
-- filter, so a relation whose end was deleted or is hidden is not returned.
--
-- Locks: the table is new; nothing existing is locked. lock_timeout matches
-- 0013-0016 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS relations (
    id bigserial PRIMARY KEY,
    project_id text NOT NULL,
    from_kind text NOT NULL,
    from_id text NOT NULL,
    to_kind text NOT NULL,
    to_id text NOT NULL,
    type text NOT NULL,
    status text NOT NULL,
    reason text NOT NULL DEFAULT '',
    confidence double precision NOT NULL DEFAULT 0,
    verdict jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CONSTRAINT relations_status_check CHECK (status IN ('pending', 'accepted', 'rejected')),
    CONSTRAINT relations_kind_check CHECK (
        from_kind IN ('note', 'decision', 'attempt', 'handoff') AND
        to_kind IN ('note', 'decision', 'attempt', 'handoff')),
    CONSTRAINT relations_confidence_check CHECK (confidence >= 0 AND confidence <= 1),
    -- The verbs of domain.RelationKind; a test compares the two lists.
    CONSTRAINT relations_type_check CHECK (type IN ('relates_to', 'supersedes', 'conflicts_with',
        'compatible', 'scoped', 'depends_on', 'implements', 'blocks', 'evidences', 'contradicts',
        'not_conflict'))
);
-- One row per (source, target, verb), as a frontmatter relation list.
CREATE UNIQUE INDEX IF NOT EXISTS relations_pair_idx ON relations (from_id, to_id, type);
-- GET /v1/relations?project=, ordered by source and target.
CREATE INDEX IF NOT EXISTS relations_project_idx ON relations (project_id, from_id, to_id);
-- GET /v1/relations?target=, the backlinks of one record, and the delete of
-- the rows pointing at a deleted record.
CREATE INDEX IF NOT EXISTS relations_target_idx ON relations (to_id);
