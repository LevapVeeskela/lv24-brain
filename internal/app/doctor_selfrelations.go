package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// doctorSelfRelations reports records whose stored relation list names the
// record itself. A merge of engine 0.32 and older could write one (the
// survivor's relation to a duplicate it absorbed); older engines then hid
// the whole file, newer ones ignore the relation on read. With fix, each such
// record's relation list is rewritten without it (atomic write, index update
// and one journal line per record); a second run finds nothing. An older
// engine skipped the whole file that held such a relation, so the index can
// miss every record of that file: the fix marks the index dirty, and the next
// identity check or search reindexes.
func (a *App) doctorSelfRelations(ctx context.Context, fix bool) DoctorCheck {
	const name = "self-relations"
	scanner, ok := a.deps.Store.(ports.SelfRelationScanner)
	if !ok || a.cfg.Mode == config.ModeServer {
		return DoctorCheck{Name: name, Status: doctorOK, Message: "not checked for this store"}
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return DoctorCheck{Name: name, Status: doctorFail, Message: err.Error()}
	}
	var found, fixed []string
	for _, project := range projects {
		refs, err := scanner.SelfRelations(ctx, project.ID)
		if err != nil {
			return DoctorCheck{Name: name, Status: doctorFail, Message: project.ID + ": " + err.Error()}
		}
		for _, ref := range refs {
			found = append(found, project.ID+"/"+ref.ID)
		}
		if !fix || len(refs) == 0 {
			continue
		}
		repaired, err := a.removeSelfRelations(ctx, project.ID, refs)
		fixed = append(fixed, repaired...)
		if err != nil {
			return DoctorCheck{Name: name, Status: doctorFail, Code: "self-relation",
				Message: fmt.Sprintf("removed %d of %d self relations, then: %v", len(fixed), len(found), err)}
		}
	}
	switch {
	case len(found) == 0:
		return DoctorCheck{Name: name, Status: doctorOK, Message: "no record relates to itself"}
	case fix:
		return DoctorCheck{Name: name, Status: doctorOK, Code: "self-relation",
			Message: fmt.Sprintf("removed the relation to itself from %d records: %s; the index is marked for repair "+
				"(the next search completes it), or run brain index --rebuild", len(fixed), listedProblems(fixed))}
	}
	return DoctorCheck{Name: name, Status: doctorWarn, Code: "self-relation",
		Message: fmt.Sprintf("%d records store a relation to themselves (left by a merge of engine 0.32 or older; reads ignore it, "+
			"older engines hide the whole file, so the index may be missing the other records of those files): %s; "+
			"run brain doctor --fix, then brain index --rebuild", len(found), listedProblems(found))}
}

// removeSelfRelations rewrites the relation list of each named record with
// the list the read path returns (which already leaves the self relation
// out). It returns the records it rewrote. Each repair marks the index dirty:
// the other records of the repaired file may never have been indexed.
func (a *App) removeSelfRelations(ctx context.Context, projectID string, refs []ports.SelfRelationRef) ([]string, error) {
	setter, ok := a.deps.Store.(ports.RecordRelationSetter)
	if !ok {
		return nil, notImplemented("doctor: rewrite relations")
	}
	records, err := a.projectRecords(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var fixed []string
	for _, ref := range refs {
		record, ok := findRecordIn(records, ref.ID)
		if !ok {
			return fixed, fmt.Errorf("%s/%s: the record is not listed", projectID, ref.ID)
		}
		relations := record.Relations()
		changed, err := setter.SetRecordRelations(ctx, projectID, ref.Kind, ref.ID, relations)
		if err != nil {
			return fixed, fmt.Errorf("%s/%s: %w", projectID, ref.ID, err)
		}
		if !changed {
			continue
		}
		fixed = append(fixed, projectID+"/"+ref.ID)
		a.markIndexDirty()
		if err := a.upsertIndex(ctx, recordDocument(record.SetRelations(relations))); err != nil {
			return fixed, fmt.Errorf("%s/%s was repaired but the search index update failed: %w", projectID, ref.ID, err)
		}
		if err := a.journalWrite(ctx, JournalRelation, projectID, ref.ID,
			ref.ID+" relation to itself removed by brain doctor --fix"); err != nil {
			return fixed, fmt.Errorf("%s/%s was repaired but the journal append failed: %w", projectID, ref.ID, err)
		}
	}
	return fixed, nil
}

// listedProblems names at most maxListedProblems entries.
func listedProblems(entries []string) string {
	listed := strings.Join(entries[:min(len(entries), maxListedProblems)], ", ")
	if len(entries) > maxListedProblems {
		listed += fmt.Sprintf(", … %d more", len(entries)-maxListedProblems)
	}
	return listed
}
