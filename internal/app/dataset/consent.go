package dataset

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ErrConsent is the sentinel every consent refusal wraps. It wraps
// domain.ErrForbidden, so a surface maps it like any other refusal.
var ErrConsent = fmt.Errorf("%w: dataset consent missing", domain.ErrForbidden)

// ErrNoConsent is returned when a build gets no consent at all: the core
// fails closed instead of reading every project.
var ErrNoConsent = errors.New("dataset: no consent policy given")

// Consent says what a build may read (spec S6 §7). The local CLI passes the
// projects whose registry entry says `dataset: allow`; the server passes
// functions over its user consent. The core never decides consent itself.
type Consent struct {
	// Basis names the setting the decision came from, for example
	// "project-registry" or "server-user-consent". It is written to the
	// manifest and the card.
	Basis string
	// Allow reports whether a project may be read. Nil allows nothing.
	Allow func(projectID string) bool
	// AllowRecord admits one record of an allowed project, given its owner
	// and visibility as the source reports them (see OwnershipLister). Nil
	// admits every record. When it is set, a record whose owner or
	// visibility the source does not report is excluded: consent fails
	// closed.
	AllowRecord func(ref domain.DatasetSourceRef, owner, visibility string) bool
	// StrictSubjects are owner ids whose records were admitted under a wider
	// consent (organisation consent on a server). Every example that uses
	// one of their records is scrubbed in strict mode, whatever the build's
	// own mode.
	StrictSubjects []string
	// Subjects are opaque ids (server user ids) whose data the consent
	// covers. They are written to the manifest; never pass names.
	Subjects []string
}

// AllowProjects is the consent of an explicit allow-list.
func AllowProjects(basis string, projectIDs ...string) Consent {
	allowed := slices.Clone(projectIDs)
	return Consent{Basis: basis, Allow: func(id string) bool { return slices.Contains(allowed, id) }}
}

func (c Consent) allows(projectID string) bool {
	return c.Allow != nil && c.Allow(projectID)
}

// ConsentError reports a refused build. Denied lists only the projects the
// caller named itself; when the caller named none, the error carries the
// number of projects without consent and no ids.
type ConsentError struct {
	Denied      []string
	Unconsented int
}

func (e *ConsentError) Error() string {
	if len(e.Denied) > 0 {
		return fmt.Sprintf("%v for project(s) %s", ErrConsent, strings.Join(e.Denied, ", "))
	}
	return fmt.Sprintf("%v: none of the %d project(s) allows datasets", ErrConsent, e.Unconsented)
}

// Unwrap makes errors.Is(err, ErrConsent) and errors.Is(err,
// domain.ErrForbidden) true.
func (e *ConsentError) Unwrap() error { return ErrConsent }
