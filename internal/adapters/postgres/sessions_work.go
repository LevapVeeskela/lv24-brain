package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions (S4 §6.2, migration 0015). The upsert rules live in
// ports.PlanWorkSessionPut and run here under a row lock, so the owner and
// the machine of a session never change and a status never moves backwards,
// whatever the concurrency. Reads apply the reader of the context like the
// knowledge reads (visibility.go): a private session is visible to its owner
// and to readers of other users' private records only.

const workSessionColumns = `id, user_id, machine_id, coalesce(project_id, ''), harness, native_id, status,
	started_at, ended_at, coalesce(end_reason, ''), git, counters, coalesce(model, ''), coalesce(capture, ''),
	coalesce(outcome, ''), coalesce(outcome_note, ''), coalesce(summary, ''), visibility, updated_at,
	machine_label, journal_user, schema_version`

// errWorkSessionInsertRace: another transaction inserted the same new id
// first; the upsert is retried once and then takes the update path.
var errWorkSessionInsertRace = errors.New("work session insert race")

func scanWorkSession(row rowScanner) (ports.WorkSession, error) {
	var (
		session                    ports.WorkSession
		ended                      *time.Time
		gitRaw, countersRaw        []byte
		status, endReason, capture string
		visibility                 string
	)
	err := row.Scan(&session.ID, &session.UserID, &session.MachineID, &session.ProjectID, &session.Harness,
		&session.NativeID, &status, &session.StartedAt, &ended, &endReason, &gitRaw, &countersRaw,
		&session.Model, &capture, &session.Outcome, &session.OutcomeNote, &session.Summary, &visibility,
		&session.UpdatedAt, &session.Machine, &session.User, &session.SchemaVersion)
	if err != nil {
		return ports.WorkSession{}, err
	}
	session.Status = domain.SessionStatus(status)
	session.EndReason = domain.SessionEndReason(endReason)
	session.Capture = domain.CaptureLevel(capture)
	session.Visibility = domain.Visibility(visibility)
	session.StartedAt = session.StartedAt.UTC()
	session.UpdatedAt = session.UpdatedAt.UTC()
	if ended != nil {
		session.EndedAt = ended.UTC()
	}
	if session.Git, err = unmarshalJSON(gitRaw, domain.SessionGit{}); err != nil {
		return ports.WorkSession{}, err
	}
	if session.Counters, err = unmarshalJSON(countersRaw, domain.SessionCounters{}); err != nil {
		return ports.WorkSession{}, err
	}
	return session, nil
}

// PutWorkSession applies one idempotent upsert (ports.PlanWorkSessionPut) in
// a transaction that holds the session row.
func (s *Store) PutWorkSession(ctx context.Context, put ports.WorkSessionPut) (ports.WorkSession, bool, error) {
	session, created, err := s.putWorkSessionOnce(ctx, put)
	if errors.Is(err, errWorkSessionInsertRace) {
		session, created, err = s.putWorkSessionOnce(ctx, put)
	}
	return session, created, err
}

func (s *Store) putWorkSessionOnce(ctx context.Context, put ports.WorkSessionPut) (ports.WorkSession, bool, error) {
	var (
		result  ports.WorkSession
		created bool
	)
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var stored *ports.WorkSession
		current, err := scanWorkSession(tx.QueryRow(ctx,
			`SELECT `+workSessionColumns+` FROM work_sessions WHERE id = $1 FOR UPDATE`, put.Session.ID))
		switch {
		case err == nil:
			stored = &current
		case !errors.Is(err, pgx.ErrNoRows):
			return mapPgError("lock work session", err)
		}
		next, write, err := ports.PlanWorkSessionPut(stored, put)
		if err != nil {
			return err
		}
		result = next
		if !write {
			return nil
		}
		if stored == nil {
			created = true
			return insertWorkSession(ctx, tx, next)
		}
		return updateWorkSession(ctx, tx, next)
	})
	if err != nil {
		return ports.WorkSession{}, false, err
	}
	return result, created, nil
}

// workSessionValues are the column values of a session in the order of
// workSessionWriteColumns.
func workSessionValues(session ports.WorkSession) ([]any, error) {
	git, err := marshalJSON(session.Git)
	if err != nil {
		return nil, err
	}
	counters, err := marshalJSON(session.Counters)
	if err != nil {
		return nil, err
	}
	var ended *time.Time
	if !session.EndedAt.IsZero() {
		at := databaseTime(session.EndedAt)
		ended = &at
	}
	return []any{
		session.ID, session.UserID, session.MachineID, session.ProjectID, session.Harness, session.NativeID,
		string(session.Status), databaseTime(session.StartedAt), ended, string(session.EndReason), git, counters,
		session.Model, string(session.Capture), session.Outcome, session.OutcomeNote, session.Summary,
		string(session.Visibility), databaseTime(session.UpdatedAt), session.Machine, session.User, session.SchemaVersion,
	}, nil
}

const workSessionWriteColumns = `id, user_id, machine_id, project_id, harness, native_id, status, started_at,
	ended_at, end_reason, git, counters, model, capture, outcome, outcome_note, summary, visibility, updated_at,
	machine_label, journal_user, schema_version`

func insertWorkSession(ctx context.Context, tx pgx.Tx, session ports.WorkSession) error {
	values, err := workSessionValues(session)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO work_sessions (`+workSessionWriteColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)
		ON CONFLICT (id) DO NOTHING`, values...)
	if err != nil {
		return mapPgError("insert work session", err)
	}
	if tag.RowsAffected() == 0 {
		return errWorkSessionInsertRace
	}
	return nil
}

// updateWorkSession rewrites every column except the fixed ones: id,
// user_id, machine_id, project_id, harness, native_id and started_at.
func updateWorkSession(ctx context.Context, tx pgx.Tx, session ports.WorkSession) error {
	values, err := workSessionValues(session)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE work_sessions SET
		status = $7, ended_at = $9, end_reason = $10, git = $11, counters = $12, model = $13, capture = $14,
		outcome = $15, outcome_note = $16, summary = $17, visibility = $18, updated_at = $19,
		machine_label = $20, journal_user = $21, schema_version = $22
		WHERE id = $1 AND user_id = $2 AND machine_id = $3 AND project_id = $4 AND harness = $5
		  AND native_id = $6 AND started_at = $8`, values...)
	return mapPgError("update work session", err)
}

// workSessionVisibility returns the predicate hiding the private sessions the
// reader may not see (the work_sessions form of visibilityClause), appending
// its parameter to args, or "" when the reader sees every session.
func workSessionVisibility(ctx context.Context, args *[]any) string {
	reader := ports.RecordReaderFromContext(ctx)
	if !reader.FiltersPrivate() {
		return ""
	}
	owner := reader.OwnerID()
	if owner == "" {
		return "visibility <> 'private'"
	}
	*args = append(*args, owner)
	return fmt.Sprintf("(visibility <> 'private' OR user_id = $%d)", len(*args))
}

// GetWorkSession loads one session through the reader's filter.
func (s *Store) GetWorkSession(ctx context.Context, id string) (ports.WorkSession, error) {
	args := []any{id}
	query := `SELECT ` + workSessionColumns + ` FROM work_sessions WHERE id = $1`
	if clause := workSessionVisibility(ctx, &args); clause != "" {
		query += " AND " + clause
	}
	session, err := scanWorkSession(s.pool.QueryRow(ctx, query, args...))
	if err != nil {
		return ports.WorkSession{}, mapPgError("read work session", err)
	}
	return session, nil
}

// WorkSessionOwner returns the owner and machine of a session, unfiltered.
func (s *Store) WorkSessionOwner(ctx context.Context, id string) (string, string, error) {
	var userID, machineID string
	err := s.pool.QueryRow(ctx, `SELECT user_id, machine_id FROM work_sessions WHERE id = $1`, id).Scan(&userID, &machineID)
	if err != nil {
		return "", "", mapPgError("read work session owner", err)
	}
	return userID, machineID, nil
}

// ListWorkSessions returns sessions newest start first, then id.
func (s *Store) ListWorkSessions(ctx context.Context, filter ports.WorkSessionFilter) ([]ports.WorkSession, error) {
	var (
		args       []any
		conditions []string
	)
	add := func(format string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(format, len(args)))
	}
	if filter.UserID != "" {
		add("user_id = $%d", filter.UserID)
	}
	if filter.MachineID != "" {
		add("machine_id = $%d", filter.MachineID)
	}
	if filter.ProjectID != "" {
		add("project_id = $%d", filter.ProjectID)
	}
	if len(filter.AllowedProjects) > 0 {
		add("project_id = ANY($%d)", filter.AllowedProjects)
	}
	if len(filter.HiddenProjects) > 0 {
		args = append(args, filter.HiddenProjects, filter.Viewer)
		// coalesce: a project-less session (NULL) is never hidden; NOT (NULL = ANY) would be NULL.
		conditions = append(conditions, fmt.Sprintf("(NOT (coalesce(project_id, '') = ANY($%d)) OR user_id = $%d)", len(args)-1, len(args)))
	}
	if filter.Harness != "" {
		add("harness = $%d", filter.Harness)
	}
	if filter.Key != "" {
		add("right(id, length($%d)) = $%[1]d", "-"+filter.Harness+"-"+filter.Key)
	}
	if filter.Status != "" {
		add("status = $%d", string(filter.Status))
	}
	if !filter.Since.IsZero() {
		add("started_at >= $%d", databaseTime(filter.Since))
	}
	if !filter.Until.IsZero() {
		add("started_at <= $%d", databaseTime(filter.Until))
	}
	if filter.Outcome != "" {
		// outcome is nullable; a NULL never equals a value, which is right here.
		add("outcome = $%d", string(filter.Outcome))
	}
	if filter.NativeID != "" {
		add("native_id = $%d", filter.NativeID)
	}
	if !filter.UpdatedSince.IsZero() {
		add("updated_at >= $%d", databaseTime(filter.UpdatedSince))
	}
	if clause := workSessionVisibility(ctx, &args); clause != "" {
		conditions = append(conditions, clause)
	}
	query := `SELECT ` + workSessionColumns + ` FROM work_sessions`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	args = append(args, clampLimit(filter.Limit), normalizeOffset(filter.Offset))
	query += fmt.Sprintf(" ORDER BY started_at DESC, id LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list work sessions", err)
	}
	defer rows.Close()
	sessions := []ports.WorkSession{}
	for rows.Next() {
		session, err := scanWorkSession(rows)
		if err != nil {
			return nil, mapPgError("scan work session", err)
		}
		sessions = append(sessions, session)
	}
	return sessions, mapPgError("list work sessions", rows.Err())
}

// AppendWorkSessionEvents stores new events within the per-session limits.
// The session row is locked so concurrent uploads count the limits once.
func (s *Store) AppendWorkSessionEvents(ctx context.Context, sessionID string, events []ports.WorkSessionEvent) (ports.WorkSessionAppend, error) {
	var result ports.WorkSessionAppend
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM work_sessions WHERE id = $1 FOR UPDATE`, sessionID).Scan(&locked); err != nil {
			return mapPgError("lock work session", err)
		}
		existing, err := existingEventSeqs(ctx, tx, sessionID, events)
		if err != nil {
			return err
		}
		var count, size int64
		if err := tx.QueryRow(ctx,
			`SELECT count(*), coalesce(sum(octet_length(data::text)), 0) FROM session_events WHERE session_id = $1`,
			sessionID).Scan(&count, &size); err != nil {
			return mapPgError("count session events", err)
		}
		for _, event := range events {
			if existing[event.Seq] {
				result.Duplicates++
				continue
			}
			data, err := json.Marshal(event.SessionEvent)
			if err != nil {
				return fmt.Errorf("encode session event: %w", err)
			}
			if count >= ports.MaxWorkSessionEvents || size+int64(len(data)) > ports.MaxWorkSessionEventBytes {
				result.Dropped++
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO session_events (session_id, seq, at, event, data)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT (session_id, seq) DO NOTHING`,
				sessionID, event.Seq, databaseTime(event.At), string(event.Kind), data); err != nil {
				return mapPgError("insert session event", err)
			}
			existing[event.Seq] = true
			count++
			size += int64(len(data))
			result.Inserted++
		}
		return nil
	})
	if err != nil {
		return ports.WorkSessionAppend{}, err
	}
	return result, nil
}

func existingEventSeqs(ctx context.Context, tx pgx.Tx, sessionID string, events []ports.WorkSessionEvent) (map[int64]bool, error) {
	seqs := make([]int64, 0, len(events))
	for _, event := range events {
		seqs = append(seqs, event.Seq)
	}
	rows, err := tx.Query(ctx, `SELECT seq FROM session_events WHERE session_id = $1 AND seq = ANY($2)`, sessionID, seqs)
	if err != nil {
		return nil, mapPgError("read session event seqs", err)
	}
	defer rows.Close()
	existing := map[int64]bool{}
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, mapPgError("scan session event seq", err)
		}
		existing[seq] = true
	}
	return existing, mapPgError("read session event seqs", rows.Err())
}

// ListWorkSessionEvents returns events with seq > afterSeq in seq order.
func (s *Store) ListWorkSessionEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]ports.WorkSessionEvent, error) {
	if limit <= 0 || limit > ports.MaxWorkSessionEvents {
		limit = ports.MaxWorkSessionEvents
	}
	rows, err := s.pool.Query(ctx, `SELECT seq, at, event, data FROM session_events
		WHERE session_id = $1 AND seq > $2 ORDER BY seq LIMIT $3`, sessionID, afterSeq, limit)
	if err != nil {
		return nil, mapPgError("list session events", err)
	}
	defer rows.Close()
	events := []ports.WorkSessionEvent{}
	for rows.Next() {
		var (
			event ports.WorkSessionEvent
			kind  string
			at    time.Time
			data  []byte
		)
		if err := rows.Scan(&event.Seq, &at, &kind, &data); err != nil {
			return nil, mapPgError("scan session event", err)
		}
		if event.SessionEvent, err = unmarshalJSON(data, domain.SessionEvent{}); err != nil {
			return nil, err
		}
		event.At, event.Kind = at.UTC(), domain.SessionEventKind(kind)
		events = append(events, event)
	}
	return events, mapPgError("list session events", rows.Err())
}

// WorkSessionUsers returns the owners of sessions whose id or native id is ref
// within projectID (or project-less sessions).
func (s *Store) WorkSessionUsers(ctx context.Context, ref, projectID string) ([]string, error) {
	query := `SELECT DISTINCT user_id FROM work_sessions WHERE (id = $1 OR native_id = $1)`
	args := []any{ref}
	if projectID != "" {
		args = append(args, projectID)
		query += ` AND (coalesce(project_id, '') = '' OR project_id = $2)`
	}
	query += ` ORDER BY user_id`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("read session owners", err)
	}
	defer rows.Close()
	users := []string{}
	for rows.Next() {
		var user string
		if err := rows.Scan(&user); err != nil {
			return nil, mapPgError("scan session owner", err)
		}
		users = append(users, user)
	}
	return users, mapPgError("read session owners", rows.Err())
}

// sessionRecordSources are the knowledge tables and their title column.
var sessionRecordSources = []struct{ kind, table, title string }{
	{"attempt", "attempts", "title"},
	{"decision", "decisions", "title"},
	{"handoff", "handoffs", "summary"},
	{"note", "notes", "title"},
}

// ListSessionRecords returns the knowledge records whose session attribution
// is one of refs for ownerID (and projectID when non-empty), through the
// reader's visibility predicate, ordered by kind and id.
func (s *Store) ListSessionRecords(ctx context.Context, refs []string, ownerID, projectID string, limit int) ([]ports.SessionRecordRef, error) {
	reader := ports.RecordReaderFromContext(ctx)
	args := []any{refs, ownerID}
	projectClause := ""
	if projectID != "" {
		args = append(args, projectID)
		projectClause = fmt.Sprintf(" AND project_id = $%d", len(args))
	}
	parts := make([]string, 0, len(sessionRecordSources))
	for _, source := range sessionRecordSources {
		part := fmt.Sprintf(`SELECT '%s' AS kind, id, project_id, %s AS title, visibility, created_by FROM %s WHERE session = ANY($1) AND created_by = $2%s`,
			source.kind, source.title, source.table, projectClause)
		if clause := visibilityClause(reader, "", &args); clause != "" {
			part += " AND " + clause
		}
		parts = append(parts, part)
	}
	args = append(args, clampLimit(limit))
	query := strings.Join(parts, " UNION ALL ") + fmt.Sprintf(" ORDER BY kind, id LIMIT $%d", len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list session records", err)
	}
	defer rows.Close()
	records := []ports.SessionRecordRef{}
	for rows.Next() {
		var (
			record     ports.SessionRecordRef
			visibility string
		)
		if err := rows.Scan(&record.Kind, &record.ID, &record.ProjectID, &record.Title, &visibility, &record.CreatedBy); err != nil {
			return nil, mapPgError("scan session record", err)
		}
		record.Visibility = domain.Visibility(visibility).Effective()
		if record.Kind == "handoff" {
			record.Title = ports.SessionRecordTitle(record.Title)
		}
		records = append(records, record)
	}
	return records, mapPgError("list session records", rows.Err())
}
