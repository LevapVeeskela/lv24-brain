package mergedriver

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// noteOriginsField names the conflict a note origin union records.
const noteOriginsField = "source.externalIds"

// unionNoteOrigins keeps entry but adds the external origins of other's
// source to entry's marker, so a note that both sides kept under the same
// heading and body does not lose an origin one side recorded (a record merge
// or an import on one machine). The union follows domain.MergeOrigins. Only
// the origin keys of the marker's source are rewritten; every other key of
// the marker and of the source keeps its bytes, so fields written by a newer
// engine survive.
//
// When the union would exceed domain.MaxExternalOrigins, entry is kept
// unchanged and a conflict naming the note and the origins that were not
// added is returned, so nothing is dropped silently. When a marker cannot be
// read or nothing is added, entry is returned unchanged without a conflict.
func unionNoteOrigins(entry, other noteEntry, opts Options) (noteEntry, *Conflict) {
	if entry.raw == other.raw {
		return entry, nil
	}
	lines := strings.Split(entry.raw, "\n")
	markerIndex, metadata, ok := noteMarkerFields(lines)
	if !ok {
		return entry, nil
	}
	_, otherMetadata, ok := noteMarkerFields(strings.Split(other.raw, "\n"))
	if !ok {
		return entry, nil
	}
	otherSource, _, ok := markerSource(otherMetadata)
	if !ok || otherSource == nil {
		return entry, nil
	}
	source, sourceFields, ok := markerSource(metadata)
	if !ok {
		return entry, nil
	}
	merged, changed, err := domain.MergeOrigins(source, otherSource)
	if err != nil {
		return entry, originCapConflict(entry, source, otherSource, opts)
	}
	if !changed {
		return entry, nil
	}
	encodedSource, err := json.Marshal(mergedSourceFields(sourceFields, source == nil, merged))
	if err != nil {
		return entry, nil
	}
	metadata["source"] = encodedSource
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return entry, nil
	}
	lines[markerIndex] = noteMarkerPrefix + string(encoded) + noteMarkerSuffix
	entry.raw = strings.Join(lines, "\n")
	return entry, nil
}

// mergedSourceFields writes the merged origins into the raw source fields.
// An existing source changes only its externalIds key; a new source also gets
// the primary origin fields MergeOrigins chose.
func mergedSourceFields(fields map[string]json.RawMessage, created bool, merged *domain.SourceRef) map[string]json.RawMessage {
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	setRaw(fields, "externalIds", merged.ExternalIDs, len(merged.ExternalIDs) > 0)
	if created {
		setRaw(fields, "externalId", merged.ExternalID, merged.ExternalID != "")
		setRaw(fields, "connectionId", merged.ConnectionID, merged.ConnectionID != "")
		setRaw(fields, "observedAt", merged.ObservedAt, !merged.ObservedAt.IsZero())
	}
	return fields
}

// setRaw stores value under key when present, and removes the key otherwise.
func setRaw(fields map[string]json.RawMessage, key string, value any, present bool) {
	if !present {
		delete(fields, key)
		return
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	fields[key] = raw
}

// originCapConflict reports the origins of other that the kept note could not
// take, with the note id, so the record can be repaired by hand.
func originCapConflict(entry noteEntry, kept, other *domain.SourceRef, opts Options) *Conflict {
	keptOrigins := kept.Origins()
	known := make(map[string]struct{}, len(keptOrigins))
	for _, origin := range keptOrigins {
		known[origin.System+"\x1f"+origin.ID] = struct{}{}
	}
	var dropped []domain.ExternalOrigin
	for _, origin := range other.Origins() {
		if _, ok := known[origin.System+"\x1f"+origin.ID]; !ok {
			dropped = append(dropped, origin)
		}
	}
	return &Conflict{
		Kind:  "notes",
		Field: noteOriginsField,
		Path:  opts.Path,
		Ours: fmt.Sprintf("note %s keeps %d origins (the limit is %d listed origins):\n%s",
			entry.id, len(keptOrigins), domain.MaxExternalOrigins, originLines(keptOrigins)),
		Theirs: fmt.Sprintf("note %s: origins not added because of the limit:\n%s",
			entry.id, originLines(dropped)),
	}
}

// originLines renders one "system  id  first_seen" line per origin.
func originLines(origins []domain.ExternalOrigin) string {
	var out strings.Builder
	for _, origin := range origins {
		firstSeen := "-"
		if !origin.FirstSeen.IsZero() {
			firstSeen = origin.FirstSeen.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&out, "- %s  %s  %s\n", origin.System, origin.ID, firstSeen)
	}
	return out.String()
}

// noteMarkerFields finds the marker line of one entry and decodes its JSON
// object, keeping every field as raw JSON so unknown keys survive.
func noteMarkerFields(lines []string) (int, map[string]json.RawMessage, bool) {
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, noteMarkerPrefix) {
			continue
		}
		payload := strings.TrimSuffix(strings.TrimPrefix(trimmed, noteMarkerPrefix), noteMarkerSuffix)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &fields); err != nil || fields == nil {
			return 0, nil, false
		}
		return i, fields, true
	}
	return 0, nil, false
}

// markerSource decodes the source of a marker twice: as a domain.SourceRef to
// compute origins, and as raw fields so a rewrite keeps unknown keys. A
// missing source is nil.
func markerSource(fields map[string]json.RawMessage) (*domain.SourceRef, map[string]json.RawMessage, bool) {
	raw, present := fields["source"]
	if !present || string(raw) == "null" {
		return nil, nil, true
	}
	var source domain.SourceRef
	if err := json.Unmarshal(raw, &source); err != nil {
		return nil, nil, false
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawFields); err != nil {
		return nil, nil, false
	}
	return &source, rawFields, true
}
