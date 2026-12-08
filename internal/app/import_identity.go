package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Identity of a memory item against the records of the whole data directory
// (follow-up F1 of spec S8). The memory digest and `brain unify report` ask
// one question per item: is the item's external id (or one of its legacy
// forms) already carried by a record, and where. The answer is a disposition,
// never a title or a project name, so a record of another project, a
// protected project or a personal record never leaks through a report: only
// counters leave this file.

// importIdentity is where an item's external id is already known.
type importIdentity int

const (
	// identityNew: no live record and no trashed record carries the id.
	identityNew importIdentity = iota
	// identityLiveInProject: a live record of the digest's project carries it.
	identityLiveInProject
	// identityLiveElsewhere: only live records of other projects carry it.
	identityLiveElsewhere
	// identityTrashOnly: no live record carries it, but a trashed record of
	// some project does (a record removed after its import: trashed by hand,
	// archived, or absorbed by a merge whose survivor was removed later).
	identityTrashOnly
)

// ErrIdentityMapUnavailable marks a digest or report that refused to run
// because the identity map cannot answer: without it every memory imported
// earlier would be proposed again. The message says how to fix it.
var ErrIdentityMapUnavailable = errors.New("the identity map cannot recognise memories imported earlier")

// identityResolver answers identity questions for one digest or report run.
// The readiness check and the trash listing run once per run, on first use.
type identityResolver struct {
	app       *App
	projectID string
	checked   bool
	trash     map[string]bool
}

func newIdentityResolver(a *App, projectID string) *identityResolver {
	return &identityResolver{app: a, projectID: projectID}
}

// classify returns the disposition of one external id. An empty id is new.
func (r *identityResolver) classify(ctx context.Context, externalID string) (importIdentity, error) {
	if strings.TrimSpace(externalID) == "" {
		return identityNew, nil
	}
	if !r.checked {
		if err := r.app.checkIdentityMap(ctx); err != nil {
			return identityNew, err
		}
		r.checked = true
	}
	ids := identityForms(externalID)
	live, err := r.app.liveIdentity(ctx, r.projectID, ids)
	if err != nil || live != identityNew {
		return live, err
	}
	trash, err := r.trashIDs(ctx)
	if err != nil {
		return identityNew, err
	}
	for _, id := range ids {
		if trash[id] {
			return identityTrashOnly, nil
		}
	}
	return identityNew, nil
}

// identityForms is the external id and its legacy forms (engram:<sync id>).
func identityForms(externalID string) []string {
	return append([]string{externalID}, domain.LegacyExternalIDs(externalID)...)
}

// liveIdentity says whether live records carry any of ids: a record of
// projectID (identityLiveInProject), only records of other projects
// (identityLiveElsewhere) or none (identityNew). The project is asked first
// with the project-scoped lookup when the index offers one, so a match in it
// is never cut off by the bound on matches in projects sorted before it.
func (a *App) liveIdentity(ctx context.Context, projectID string, ids []string) (importIdentity, error) {
	scoped, hasScoped := a.deps.Index.(ports.ExternalIDProjectIndex)
	elsewhere := false
	for _, id := range ids {
		if domain.ValidateExternalID("externalId", id) != nil {
			continue
		}
		if hasScoped {
			inProject, err := scoped.FindByExternalIDInProject(ctx, projectID, "", id)
			if err != nil {
				return identityNew, fmt.Errorf("look up imported records: %w", err)
			}
			if len(inProject) > 0 {
				return identityLiveInProject, nil
			}
		}
		matches, err := a.FindByExternalID(ctx, "", id)
		if errors.Is(err, domain.ErrValidation) {
			continue
		}
		if err != nil {
			return identityNew, fmt.Errorf("look up imported records: %w", err)
		}
		for _, match := range matches {
			if match.ProjectID == projectID {
				return identityLiveInProject, nil
			}
			elsewhere = true
		}
	}
	if elsewhere {
		return identityLiveElsewhere, nil
	}
	return identityNew, nil
}

// trashIDs loads, once, the external ids every trashed note, decision and
// attempt of every registered project still carries. A store without a trash
// (server mode) has none.
func (r *identityResolver) trashIDs(ctx context.Context) (map[string]bool, error) {
	if r.trash != nil {
		return r.trash, nil
	}
	ids := map[string]bool{}
	editor, ok := r.app.deps.Store.(ports.RecordEditor)
	if !ok {
		r.trash = ids
		return ids, nil
	}
	projects, err := r.app.deps.Store.ListProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("list projects for the trash lookup: %w", err)
	}
	for _, project := range projects {
		trashed, err := editor.ListTrash(ctx, project.ID)
		if err != nil {
			return nil, fmt.Errorf("list the trash of a project: %w", err)
		}
		for _, record := range trashed {
			for _, origin := range record.Origins {
				ids[origin.ID] = true
			}
		}
	}
	r.trash = ids
	return ids, nil
}

// checkIdentityMap refuses a lookup that would silently find nothing: no
// search index with an identity map, or an index the engine does not hold
// complete for the data directory (never built, emptied by a schema
// upgrade, or built before the git HEAD moved). A pending repair alone
// (index/dirty) is repaired here, as a search would repair it. Item 5 of
// follow-up F1: failing loudly is chosen over building the index silently,
// because the report and verify promise to write nothing.
func (a *App) checkIdentityMap(ctx context.Context) error {
	if _, ok := a.deps.Index.(ports.ExternalIDIndex); !ok {
		return fmt.Errorf("%w: no local search index with an identity map is open; run the command on the machine that owns "+
			"the data directory and build the index with brain index --rebuild", ErrIdentityMapUnavailable)
	}
	status, err := a.IndexStatus(ctx)
	if err != nil {
		return fmt.Errorf("%w: the index status could not be read: %v", ErrIdentityMapUnavailable, err)
	}
	if status.Stale && status.OnlyRepairPending() {
		if err := a.repairIndexIfDirty(ctx, indexRepairWait); err != nil {
			return fmt.Errorf("%w: the pending index repair failed (%v); run brain index --rebuild", ErrIdentityMapUnavailable, err)
		}
		if status, err = a.IndexStatus(ctx); err != nil {
			return fmt.Errorf("%w: the index status could not be read: %v", ErrIdentityMapUnavailable, err)
		}
	}
	if status.Stale {
		return fmt.Errorf("%w: the search index %s; run brain index --rebuild and try again",
			ErrIdentityMapUnavailable, indexStaleReason(status))
	}
	return nil
}

// indexStaleReason names why IndexStatus calls the index stale.
func indexStaleReason(status IndexStatus) string {
	switch {
	case status.Generation == "":
		return "was never built (or a schema upgrade emptied it)"
	case status.RepairPending:
		return "is waiting for a repair"
	default:
		return "is older than the data directory (its git HEAD moved since the last reindex)"
	}
}
