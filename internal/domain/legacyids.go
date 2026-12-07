package domain

import "strings"

// Legacy external id forms (spec S3 §4.3, WP8). An origin id written into a
// record's source.external_id by an earlier import path stays in the record
// files; a later importer of the same memories emits ids of another form.
// The table maps the prefix of the current form to the prefix of the legacy
// form, so the digest can recognise a memory that is already a record.
//
// It lives in domain because both sides are persisted data formats: the
// current form is the memory item id (<provider>:<collection>:<foreign id>)
// and the legacy form is a record field; app may not import the adapter or
// migration packages that write them.
var legacyExternalIDPrefixes = []struct{ current, legacy string }{
	// The engram source emits engram:observations:<sync id> (one fixed
	// collection); `brain migrate --from engram` wrote engram:<sync id> and
	// engram:local-<row id> for a row without a sync id, the same foreign id
	// the source uses after its collection.
	{current: "engram:observations:", legacy: "engram:"},
}

// LegacyExternalIDs returns the earlier forms under which the memory with the
// current external id may already be recorded; nil when none is known.
func LegacyExternalIDs(externalID string) []string {
	var out []string
	for _, entry := range legacyExternalIDPrefixes {
		rest, ok := strings.CutPrefix(externalID, entry.current)
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		if rest == "" {
			continue
		}
		legacy := entry.legacy + rest
		if ValidateExternalID("externalId", legacy) == nil {
			out = append(out, legacy)
		}
	}
	return out
}
