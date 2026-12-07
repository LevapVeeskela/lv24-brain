package domain

import (
	"fmt"
	"strings"
)

// Visibility says who may read one server record (S4 §5). It is a property
// of the stored row, separate from the project ACL:
//
//   - private: the owner (created_by) and callers allowed to read other
//     users' private records (admins and superadmins, audited);
//   - project: today's rule, the global role plus the project ACL;
//   - org: any authenticated user, regardless of the project ACL (a token's
//     project allow-list still applies).
//
// Rows written before visibility existed are project; an empty value is read
// as project.
type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityProject Visibility = "project"
	VisibilityOrg     Visibility = "org"
)

// Valid reports whether v is a known visibility.
func (v Visibility) Valid() bool {
	switch v {
	case VisibilityPrivate, VisibilityProject, VisibilityOrg:
		return true
	default:
		return false
	}
}

// Effective maps the empty value of a pre-visibility row to project.
func (v Visibility) Effective() Visibility {
	if v == "" {
		return VisibilityProject
	}
	return v
}

// Rank orders visibilities from narrowest (private, 0) to widest (org, 2).
// An unknown value ranks as private so it can never widen anything.
func (v Visibility) Rank() int {
	switch v.Effective() {
	case VisibilityProject:
		return 1
	case VisibilityOrg:
		return 2
	default:
		return 0
	}
}

// Wider reports whether v admits more readers than other.
func (v Visibility) Wider(other Visibility) bool { return v.Rank() > other.Rank() }

// ParseVisibility converts a textual visibility. An empty value is returned
// as "" so callers can apply their default.
func ParseVisibility(field, raw string) (Visibility, error) {
	value := Visibility(strings.TrimSpace(raw))
	if value == "" {
		return "", nil
	}
	if !value.Valid() {
		return "", NewValidationError(field, fmt.Sprintf("unknown visibility %q (private, project, org)", raw))
	}
	return value, nil
}

// RecordReader is the visibility half of every server read: who is reading
// and which private records that reader may see. The project ACL is the
// other half and is applied by the caller's project scope.
//
// The zero value is the fail-closed reader: it sees project and org records
// and no private ones.
type RecordReader struct {
	// UserID is the reading user ("" for an anonymous or system read).
	UserID string
	// OwnPrivate allows reading private records owned by UserID
	// (CapReadOwnPrivate).
	OwnPrivate bool
	// OthersPrivate allows reading every private record
	// (CapReadOthersPrivate; S4 §9 audits each such read).
	OthersPrivate bool
}

// SystemReader sees every record. It is for server-internal reads that act
// for nobody in particular; request handlers never use it.
func SystemReader() RecordReader { return RecordReader{OthersPrivate: true} }

// CanSee reports whether the reader may see a record with visibility v owned
// by owner. Project and org records are always visible here (the project ACL
// decides); a private record needs ownership or OthersPrivate. An unknown
// visibility is never visible.
func (r RecordReader) CanSee(v Visibility, owner string) bool {
	switch v.Effective() {
	case VisibilityProject, VisibilityOrg:
		return true
	case VisibilityPrivate:
		return r.OthersPrivate || r.ownsPrivate(owner)
	default:
		return false
	}
}

// ReadsOthersPrivate reports whether seeing this record is a read of another
// user's private data, the event S4 §9 records in access_audit.
func (r RecordReader) ReadsOthersPrivate(v Visibility, owner string) bool {
	return v.Effective() == VisibilityPrivate && !r.ownsPrivate(owner) && r.OthersPrivate
}

// FiltersPrivate reports whether the reader is denied at least some private
// records, so a store must apply the visibility predicate at all.
func (r RecordReader) FiltersPrivate() bool { return !r.OthersPrivate }

// OwnerID is the owner id a store compares created_by against, or "" when
// the reader may not see its own private records.
func (r RecordReader) OwnerID() string {
	if !r.OwnPrivate {
		return ""
	}
	return r.UserID
}

func (r RecordReader) ownsPrivate(owner string) bool {
	return r.OwnPrivate && r.UserID != "" && owner == r.UserID
}
