package domain

import (
	"fmt"
	"strings"
	"time"
)

const (
	// MaxExternalOrigins caps the further origins one record source may list
	// (the primary external id is not counted). A merge that would exceed it is
	// refused instead of silently dropping origins.
	MaxExternalOrigins = 32

	// UnknownOriginSystem is the system of a primary origin whose system
	// cannot be derived: no connection id and an id without a "<slug>:"
	// prefix (a URL or a plain id).
	UnknownOriginSystem = "unknown"
)

// ExternalOrigin is one place outside the brain a record is known under: the
// store or connection (System) and the id it uses there. FirstSeen is the UTC
// instant, in whole seconds, the origin was first seen; zero means unknown,
// which is the case for origins derived from records written before origins
// existed.
type ExternalOrigin struct {
	System    string    `json:"system"`
	ID        string    `json:"id"`
	FirstSeen time.Time `json:"firstSeen,omitzero"`
}

// Validate checks one origin. field names the origin in errors.
func (o ExternalOrigin) Validate(field string) error {
	if err := ValidateOriginSystem(field+".system", o.System); err != nil {
		return err
	}
	if err := ValidateExternalID(field+".id", o.ID); err != nil {
		return err
	}
	if !o.FirstSeen.IsZero() {
		if _, offset := o.FirstSeen.Zone(); offset != 0 || o.FirstSeen.Nanosecond() != 0 {
			return NewValidationError(field+".firstSeen", "must be a UTC instant in whole seconds")
		}
	}
	return nil
}

// key identifies an origin for de-duplication.
func (o ExternalOrigin) key() string {
	return o.System + "\x1f" + o.ID
}

// normalized returns the origin with FirstSeen in UTC whole seconds.
func (o ExternalOrigin) normalized() ExternalOrigin {
	o.FirstSeen = NormalizeOriginTime(o.FirstSeen)
	return o
}

// NormalizeOriginTime renders an origin instant in UTC whole seconds; the zero
// time stays zero.
func NormalizeOriginTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at.UTC().Truncate(time.Second)
}

// ValidateOriginSystem checks an origin system. It uses the connection id
// alphabet (lowercase a-z, 0-9 and '-', at most 64 characters, no leading or
// trailing '-'), so every connection id is a valid system.
func ValidateOriginSystem(field, system string) error {
	return validateSlug(field, system, maxConnectionIDLength)
}

// OriginSystemOf derives the system of a primary origin: the connection id
// when one is set; otherwise the prefix before the first ':' when the id has
// the form "<slug>:<rest>" and rest does not start with "//" (so
// "engram:abc" is "engram" while a URL is not); otherwise UnknownOriginSystem.
func OriginSystemOf(connectionID, externalID string) string {
	if connectionID != "" {
		return connectionID
	}
	prefix, rest, ok := strings.Cut(externalID, ":")
	if !ok || rest == "" || strings.HasPrefix(rest, "//") {
		return UnknownOriginSystem
	}
	if ValidateOriginSystem("system", prefix) != nil {
		return UnknownOriginSystem
	}
	return prefix
}

// PrimaryOrigin returns the origin named by ExternalID, with its derived
// system and ObservedAt as its first-seen instant. ok is false when the source
// has no external id.
func (s SourceRef) PrimaryOrigin() (ExternalOrigin, bool) {
	if s.ExternalID == "" {
		return ExternalOrigin{}, false
	}
	return ExternalOrigin{
		System:    OriginSystemOf(s.ConnectionID, s.ExternalID),
		ID:        s.ExternalID,
		FirstSeen: NormalizeOriginTime(s.ObservedAt),
	}, true
}

// Origins returns every external origin of the source: the primary origin
// first (when ExternalID is set), then the ExternalIDs list in order, without
// duplicates by (system, id).
func (s SourceRef) Origins() []ExternalOrigin {
	out := make([]ExternalOrigin, 0, len(s.ExternalIDs)+1)
	seen := make(map[string]struct{}, len(s.ExternalIDs)+1)
	if primary, ok := s.PrimaryOrigin(); ok {
		out = append(out, primary)
		seen[primary.key()] = struct{}{}
	}
	for _, origin := range s.ExternalIDs {
		if _, duplicate := seen[origin.key()]; duplicate {
			continue
		}
		seen[origin.key()] = struct{}{}
		out = append(out, origin)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// validateExternalOrigins checks the ExternalIDs list: its size, every entry,
// and that no entry repeats another one or the primary origin.
func (s SourceRef) validateExternalOrigins() error {
	const field = "source.externalIds"
	if len(s.ExternalIDs) > MaxExternalOrigins {
		return NewValidationError(field, fmt.Sprintf("holds %d origins; the limit is %d", len(s.ExternalIDs), MaxExternalOrigins))
	}
	seen := make(map[string]struct{}, len(s.ExternalIDs)+1)
	if primary, ok := s.PrimaryOrigin(); ok {
		seen[primary.key()] = struct{}{}
	}
	for i, origin := range s.ExternalIDs {
		entry := fmt.Sprintf("%s[%d]", field, i)
		if err := origin.Validate(entry); err != nil {
			return err
		}
		if _, duplicate := seen[origin.key()]; duplicate {
			return NewValidationError(entry, fmt.Sprintf("repeats origin %s %q", origin.System, origin.ID))
		}
		seen[origin.key()] = struct{}{}
	}
	return nil
}

// MergeOrigins unions the origins of every merged record into the survivor's
// source. The survivor keeps its primary origin; every origin of every other
// source (their primary origins included, with derived systems) is appended
// to the survivor's list in argument order, without duplicates. When an origin
// already in the list is seen again, the earliest non-zero first-seen instant
// wins. A nil source contributes nothing.
//
// A survivor without a source that receives origins gets one whose primary
// origin is the first merged origin when that origin can be written as a
// primary without changing its system; otherwise every origin goes to the
// list.
//
// changed reports whether the result differs from the survivor. A union that
// would list more than MaxExternalOrigins origins is refused with a
// validation error and the survivor is returned unchanged.
func MergeOrigins(survivor *SourceRef, others ...*SourceRef) (merged *SourceRef, changed bool, err error) {
	builder := newOriginUnion(survivor)
	for _, other := range others {
		if other == nil {
			continue
		}
		for _, origin := range other.Origins() {
			builder.add(origin.normalized())
		}
	}
	if !builder.changed && len(builder.pending) == 0 {
		return survivor, false, nil
	}
	result := builder.result()
	if len(result.ExternalIDs) > MaxExternalOrigins {
		return survivor, false, NewValidationError("source.externalIds",
			fmt.Sprintf("a merge would give the survivor %d further origins; the limit is %d", len(result.ExternalIDs), MaxExternalOrigins))
	}
	return result, true, nil
}

// originUnion accumulates the origins of a merge.
type originUnion struct {
	base    *SourceRef
	list    []ExternalOrigin
	seen    map[string]int
	pending []ExternalOrigin
	changed bool
}

// primarySlot marks a seen origin that is the survivor's primary origin.
const primarySlot = -1

func newOriginUnion(survivor *SourceRef) *originUnion {
	union := &originUnion{base: survivor, seen: map[string]int{}}
	if survivor == nil {
		return union
	}
	union.list = append([]ExternalOrigin(nil), survivor.ExternalIDs...)
	if primary, ok := survivor.PrimaryOrigin(); ok {
		union.seen[primary.key()] = primarySlot
	}
	for i, origin := range union.list {
		if _, exists := union.seen[origin.key()]; !exists {
			union.seen[origin.key()] = i
		}
	}
	return union
}

// add appends a new origin or refreshes the first-seen instant of a known one.
func (u *originUnion) add(origin ExternalOrigin) {
	if slot, known := u.seen[origin.key()]; known {
		u.keepEarliest(slot, origin.FirstSeen)
		return
	}
	u.seen[origin.key()] = len(u.list) + len(u.pending)
	u.pending = append(u.pending, origin)
}

// keepEarliest lowers the first-seen instant of a known list entry. The
// primary origin's instant is the source's observation time and stays.
func (u *originUnion) keepEarliest(slot int, seen time.Time) {
	if seen.IsZero() || slot == primarySlot {
		return
	}
	if slot >= len(u.list) {
		pending := &u.pending[slot-len(u.list)]
		if pending.FirstSeen.IsZero() || seen.Before(pending.FirstSeen) {
			pending.FirstSeen = seen
		}
		return
	}
	current := &u.list[slot]
	if current.FirstSeen.IsZero() || seen.Before(current.FirstSeen) {
		current.FirstSeen = seen
		u.changed = true
	}
}

// result builds the merged source.
func (u *originUnion) result() *SourceRef {
	if u.base == nil {
		return sourceFromOrigins(u.pending)
	}
	merged := *u.base
	merged.ExternalIDs = append(u.list, u.pending...)
	return &merged
}

// sourceFromOrigins builds a new source from merged origins. The first origin
// becomes the primary origin when it round-trips: its id alone derives its
// system, or the system can be written as the connection id.
func sourceFromOrigins(origins []ExternalOrigin) *SourceRef {
	first := origins[0]
	source := &SourceRef{}
	switch {
	case OriginSystemOf("", first.ID) == first.System:
		source.ExternalID = first.ID
	case first.System != UnknownOriginSystem:
		source.ConnectionID = first.System
		source.ExternalID = first.ID
	default:
		source.ExternalIDs = append([]ExternalOrigin(nil), origins...)
		return source
	}
	source.ObservedAt = first.FirstSeen
	if len(origins) > 1 {
		source.ExternalIDs = append([]ExternalOrigin(nil), origins[1:]...)
	}
	return source
}
