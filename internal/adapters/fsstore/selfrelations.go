package fsstore

import (
	"context"
	"os"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var _ ports.SelfRelationScanner = (*Store)(nil)

// isSelfRelation reports a stored relation whose target is its own record.
// The read path ignores it (relationsFromFrontmatter); a merge of engine 0.32
// and older could leave one behind (rewriteMergeRelations).
func isSelfRelation(entry relationFrontmatter, selfID string) bool {
	return selfID != "" && strings.TrimSpace(entry.Target) == selfID
}

// selfRelationProbe reads only what the scan needs from a record header.
type selfRelationProbe struct {
	ID                   string `yaml:"id"`
	relationsFrontmatter `yaml:",inline"`
}

// SelfRelations lists the live records of one project whose file still
// stores a relation to the record itself. Reads ignore such a relation, so
// only the raw files show it; `brain doctor --fix` rewrites the relation list
// through SetRecordRelations. A file that cannot be read or parsed is
// skipped: the records check of doctor reports it.
func (s *Store) SelfRelations(ctx context.Context, projectID string) ([]ports.SelfRelationRef, error) {
	var out []ports.SelfRelationRef
	for _, kind := range []string{ports.RecordDecision, ports.RecordAttempt, ports.RecordHandoff} {
		found, err := s.selfRelationFiles(ctx, projectID, kind)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	notes, err := s.selfRelationNotes(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return append(out, notes...), nil
}

// selfRelationFiles scans the one-record-per-file kinds.
func (s *Store) selfRelationFiles(ctx context.Context, projectID, kind string) ([]ports.SelfRelationRef, error) {
	dir, err := s.recordDir(ctx, projectID, recordKindDirs[kind])
	if err != nil {
		return nil, err
	}
	paths, err := recordPaths(dir)
	if err != nil {
		return nil, err
	}
	var out []ports.SelfRelationRef
	for _, path := range paths {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var probe selfRelationProbe
		if _, err := markdown.Parse(raw, &probe); err != nil {
			continue
		}
		if hasSelfRelation(probe.relationsFrontmatter, strings.TrimSpace(probe.ID)) {
			out = append(out, ports.SelfRelationRef{Kind: kind, ID: strings.TrimSpace(probe.ID)})
		}
	}
	return out, nil
}

// selfRelationNotes scans the note markers of every daily notes file.
func (s *Store) selfRelationNotes(ctx context.Context, projectID string) ([]ports.SelfRelationRef, error) {
	dir, err := s.recordDir(ctx, projectID, notesDir)
	if err != nil {
		return nil, err
	}
	paths, err := recordPaths(dir)
	if err != nil {
		return nil, err
	}
	var out []ports.SelfRelationRef
	for _, path := range paths {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		_, lines, err := loadNoteFile(path)
		if err != nil {
			continue
		}
		for _, line := range lines {
			metadata, isMarker, err := parseNoteMarker(line)
			if err != nil || !isMarker {
				continue
			}
			if id := strings.TrimSpace(metadata.ID); hasSelfRelation(metadata.relationsFrontmatter, id) {
				out = append(out, ports.SelfRelationRef{Kind: ports.RecordNote, ID: id})
			}
		}
	}
	return out, nil
}

func hasSelfRelation(relations relationsFrontmatter, selfID string) bool {
	for _, entry := range relations.Relations {
		if isSelfRelation(entry, selfID) {
			return true
		}
	}
	return false
}
