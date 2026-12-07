package exchange

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// plantedPattern matches the synthetic addresses fillStrings plants.
var plantedPattern = regexp.MustCompile(`f[0-9]+@example\.com`)

// fillStrings sets every string reachable from v (fields, slice elements, map
// keys and values, pointed-to structs) to a distinct synthetic e-mail
// address. Slices and maps get one element; time values are skipped.
func fillStrings(v reflect.Value, next *int) {
	switch v.Kind() {
	case reflect.String:
		*next++
		v.SetString(fmt.Sprintf("f%d@example.com", *next))
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillStrings(v.Elem(), next)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fillStrings(v.Field(i), next)
			}
		}
	case reflect.Slice:
		slice := reflect.MakeSlice(v.Type(), 1, 1)
		fillStrings(slice.Index(0), next)
		v.Set(slice)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key := reflect.New(v.Type().Key()).Elem()
		value := reflect.New(v.Type().Elem()).Elem()
		fillStrings(key, next)
		fillStrings(value, next)
		m.SetMapIndex(key, value)
		v.Set(m)
	}
}

// plantedPaths decodes a JSON line generically and returns the paths of the
// strings that still carry a planted value. Array indexes read "[]", a map
// key reads "{key}" and a map value "{}".
func plantedPaths(t *testing.T, line []byte) []string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(line, &decoded); err != nil {
		t.Fatalf("decode %s: %v", line, err)
	}
	var out []string
	var walk func(path string, v any, inMap bool)
	walk = func(path string, v any, inMap bool) {
		switch value := v.(type) {
		case string:
			if plantedPattern.MatchString(value) {
				out = append(out, path)
			}
		case []any:
			for _, item := range value {
				walk(path+"[]", item, false)
			}
		case map[string]any:
			for key, item := range value {
				if inMap {
					if plantedPattern.MatchString(key) {
						out = append(out, path+"{key}")
					}
					walk(path+"{}", item, false)
					continue
				}
				child := key
				if path != "" {
					child = path + "." + key
				}
				walk(child, item, isFreeMap(child))
			}
		}
	}
	walk("", decoded, false)
	sort.Strings(out)
	return out
}

// isFreeMap names the JSON objects that are Go maps (keys are data).
func isFreeMap(path string) bool { return path == "path_provenance" }

// structuralRecordFields are the record strings --scrub keeps on purpose:
// the project id, the kind, enum values, dates and hashes, the proposal id
// (its shape is validated on import) and the external system name.
var structuralRecordFields = map[string]bool{
	"projectId": true, "kind": true, "status": true,
	"provenance.origin": true, "provenance.trust": true,
	"taxonomy.scope":              true,
	"topicHistory.history[].at":   true,
	"relations[].relation":        true,
	"relations[].status":          true,
	"relations[].verdictBy":       true,
	"source.projectId":            true,
	"source.proposalId":           true,
	"source.externalIds[].system": true,
	"idea.status":                 true,
	"idea.priority":               true,
	"idea.dueDate":                true,
	"idea.source.type":            true,
	"memo.author":                 true,
	"memo.updatedBy":              true,
	"memo.source":                 true,
	"session.status":              true,
	"session.endReason":           true,
	"session.capture":             true,
	"session.outcome":             true,
	"session.git.headStart":       true,
	"session.git.headEnd":         true,
}

// structuralProjectFields are the project strings --scrub keeps: the id (a
// chosen name every record references), the kind, and the machine ids that
// are the values of path_provenance.
var structuralProjectFields = map[string]bool{
	"id": true, "kind": true, "path_provenance{}": true,
}

// TestExportScrubCoversEveryStringField plants a distinct address in every
// string of a record line (all kinds share RecordEntry) and of a project
// line, scrubs them, and allows survivors only in the structural fields
// listed above. A new string field fails here until it is classified: scrub
// it in scrubRecord/scrubProject or add it to the structural list.
func TestExportScrubCoversEveryStringField(t *testing.T) {
	// Arrange
	next := 0
	var record RecordEntry
	fillStrings(reflect.ValueOf(&record).Elem(), &next)
	record.Kind = "note-" + record.Kind // any kind but "state" (whose id is structural)
	var project ProjectEntry
	fillStrings(reflect.ValueOf(&project).Elem(), &next)

	// Act
	records, projects, report := scrubBundle([]RecordEntry{record}, []ProjectEntry{project}, scrub.Options{})

	// Assert
	if len(records) != 1 || len(projects) != 1 || report.RemappedIDs == 0 {
		t.Fatalf("records=%d projects=%d report=%+v", len(records), len(projects), report)
	}
	recordLine, _ := json.Marshal(records[0])
	for _, path := range plantedPaths(t, recordLine) {
		if !structuralRecordFields[path] {
			t.Errorf("record field %q kept a planted value after --scrub: scrub it or classify it as structural", path)
		}
	}
	projectLine, _ := json.Marshal(projects[0])
	for _, path := range plantedPaths(t, projectLine) {
		if !structuralProjectFields[path] {
			t.Errorf("project field %q kept a planted value after --scrub: scrub it or classify it as structural", path)
		}
	}
	if records[0].ContentHash != contentHashOf(records[0]) || records[0].Key != recordKey(records[0].ProjectID, records[0].Kind, records[0].ID) {
		t.Error("key or content hash not recomputed")
	}
}

// Fixed synthetic ULIDs (Crockford base32, lowercase).
const (
	ulidA = "01jcz8m8r4abcdefghjkmnpqra"
	ulidB = "01jcz8m8r4abcdefghjkmnpqrb"
	ulidC = "01jcz8m8r4abcdefghjkmnpqrc"
	ulidN = "01jcz8m8r4abcdefghjkmnpqrn"
)

// seedSlugFixture writes records whose ids carry the slug "falcon": a
// superseded decision and its replacement, and a note that relates to the
// first, quotes the second and points at a record outside the bundle.
func seedSlugFixture(t *testing.T) (store interface{ Source }, ids map[string]string) {
	t.Helper()
	ctx := context.Background()
	fs := newTestStore(t, filepath.Join(t.TempDir(), "src"))
	if err := fs.PutProject(ctx, domain.Project{ID: "demo", Name: "demo", Kind: domain.ProjectKindApp,
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}
	ids = map[string]string{
		"old":     "decision-2026-11-01-falcon-rollout-" + ulidA,
		"new":     "decision-2026-11-02-falcon-cutover-" + ulidB,
		"outside": "note-2026-10-01-falcon-notes-" + ulidC,
		"note":    "note-2026-11-03-falcon-review-" + ulidN,
	}
	if _, err := fs.AppendDecision(ctx, domain.Decision{
		ID: ids["old"], ProjectID: "demo", Title: "Falcon rollout", Status: domain.DecisionSuperseded,
		Context: "first plan", Validity: domain.Validity{SupersededBy: ids["new"]},
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendDecision old: %v", err)
	}
	if _, err := fs.AppendDecision(ctx, domain.Decision{
		ID: ids["new"], ProjectID: "demo", Title: "Falcon cutover", Status: domain.DecisionAccepted,
		Context: "second plan", Validity: domain.Validity{Supersedes: ids["old"]},
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendDecision new: %v", err)
	}
	if _, err := fs.AppendNote(ctx, domain.Note{
		ID: ids["note"], ProjectID: "demo", Title: "Falcon review",
		Body:      "Follows " + ids["new"] + "; older notes in " + ids["outside"] + ".",
		Relations: domain.RelationList{{Target: ids["old"], Relation: domain.RelationRelatesTo}, {Target: ids["outside"], Relation: domain.RelationRelatesTo}},
		CreatedAt: scrubFixtureTime, UpdatedAt: scrubFixtureTime,
	}); err != nil {
		t.Fatalf("AppendNote: %v", err)
	}
	return fs, ids
}

func scrubbedID(id string) string {
	m := recordIDShape.FindStringSubmatch(id)
	return m[1] + "-" + m[2] + "-" + ScrubbedSlug + "-" + m[4]
}

func TestExportScrubRemapsRecordIDs(t *testing.T) {
	// Arrange
	store, ids := seedSlugFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")

	// Act: "falcon" is a deny term, so only an id could still carry it.
	manifest, err := Export(context.Background(), store, ExportOptions{Out: out, Scrub: &scrub.Options{DenyTerms: []string{"falcon"}}})

	// Assert
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if all := strings.ToLower(readBundle(t, out)); strings.Contains(all, "falcon") {
		t.Fatalf("the slug survived somewhere in the bundle:\n%s", all)
	}
	if manifest.Scrub.RemappedIDs != 4 {
		t.Errorf("remapped ids = %d, want 4", manifest.Scrub.RemappedIDs)
	}
	byID := map[string]RecordEntry{}
	for _, re := range readRecordLines(t, out) {
		byID[re.ID] = re
		if re.Kind != "state" && !domain.IsRecordID(re.Kind, re.ID) {
			t.Errorf("%q is not a record id of kind %s", re.ID, re.Kind)
		}
	}
	oldDecision, newDecision, note := byID[scrubbedID(ids["old"])], byID[scrubbedID(ids["new"])], byID[scrubbedID(ids["note"])]
	if oldDecision.Validity.SupersededBy != scrubbedID(ids["new"]) || newDecision.Validity.Supersedes != scrubbedID(ids["old"]) {
		t.Errorf("supersede chain not remapped: %+v / %+v", oldDecision.Validity, newDecision.Validity)
	}
	if len(note.Relations) != 2 || note.Relations[0].Target != scrubbedID(ids["old"]) || note.Relations[1].Target != scrubbedID(ids["outside"]) {
		t.Errorf("relations = %+v", note.Relations)
	}
	if note.Body != "Follows "+scrubbedID(ids["new"])+"; older notes in "+scrubbedID(ids["outside"])+"." {
		t.Errorf("body = %q", note.Body)
	}
}

// TestScrubbedBundleImports checks where a scrubbed bundle can go: into an
// empty store it imports cleanly; into the source store its new ids are new
// records, so nothing is overwritten and nothing conflicts, but the records
// are duplicated. A scrubbed bundle is for giving away, not for re-import.
func TestScrubbedBundleImports(t *testing.T) {
	// Arrange
	store, ids := seedSlugFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(context.Background(), store, ExportOptions{Out: out, Scrub: &scrub.Options{}}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	ctx := context.Background()

	// Act
	empty := newTestStore(t, filepath.Join(t.TempDir(), "empty"))
	intoEmpty, errEmpty := Import(ctx, empty, ImportOptions{From: out, CreateProjects: true})
	intoSource, errSource := Import(ctx, store, ImportOptions{From: out, CreateProjects: true})

	// Assert
	if errEmpty != nil || intoEmpty.Created != 3 || intoEmpty.Conflicts != 0 {
		t.Fatalf("into empty store: %+v %v", intoEmpty, errEmpty)
	}
	if errSource != nil || intoSource.Conflicts != 0 || intoSource.Created != 3 {
		t.Fatalf("into the source store: %+v %v", intoSource, errSource)
	}
	decisions, err := store.ListDecisions(ctx, "demo")
	if err != nil || len(decisions) != 4 {
		t.Fatalf("source decisions = %d (%v), want the 2 originals plus 2 scrubbed copies", len(decisions), err)
	}
	for _, d := range decisions {
		if d.ID == ids["old"] && d.Title != "Falcon rollout" {
			t.Fatalf("original decision overwritten: %+v", d)
		}
	}
}

// F1: a web page stores its full URL as the external id; a token in its
// query must be dropped and must make strict mode drop the record.
func TestScrubSourceExternalIDs(t *testing.T) {
	token := strings.Join([]string{"FAKEFAKEFAKE", "FAKE0000"}, "")
	pageURL := "https://news.example.org/a?access_token=" + token
	record := RecordEntry{Kind: "note", ID: "note-web", Body: "page", Source: &domain.SourceRef{
		ConnectionID: "web", ExternalID: pageURL, URL: pageURL, ItemKey: "web/" + pageURL,
		ExternalIDs: []domain.ExternalOrigin{{System: "web", ID: pageURL}},
	}}

	kept, _, report := scrubBundle([]RecordEntry{record}, nil, scrub.Options{})
	line, _ := json.Marshal(kept)
	if strings.Contains(string(line), token) || kept[0].Source.ExternalID != "https://news.example.org/a" ||
		kept[0].Source.ExternalIDs[0].ID != "https://news.example.org/a" {
		t.Fatalf("token survived: %s", line)
	}
	if report.Detectors[scrub.KindURLQuery] != 4 {
		t.Fatalf("url_query = %d", report.Detectors[scrub.KindURLQuery])
	}

	kept, _, report = scrubBundle([]RecordEntry{record}, nil, scrub.Options{Strict: true})
	if len(kept) != 0 || report.Dropped != 1 {
		t.Fatalf("strict kept %d, report %+v", len(kept), report)
	}
}

// F13: path keys that differ only by the case of the user name keep both
// entries.
func TestScrubPathProvenanceKeepsCaseVariants(t *testing.T) {
	project := ProjectEntry{ID: "demo", PathProvenance: map[string]string{
		`C:\Users\AliceTest\src`: "machine-a",
		`C:\Users\alicetest\src`: "machine-b",
	}}
	_, projects, _ := scrubBundle(nil, []ProjectEntry{project}, scrub.Options{})
	got := projects[0].PathProvenance
	if len(got) != 2 || got[`C:\Users\<USER_1>\src`] != "machine-a" || got[`C:\Users\<USER_1>\src#2`] != "machine-b" {
		t.Fatalf("path provenance = %v", got)
	}
}

// The scrubbed fixture files must not leak through the zip path either.
func TestExportScrubZip(t *testing.T) {
	store := seedScrubFixture(t)
	zipPath := filepath.Join(t.TempDir(), "bundle.zip")
	if _, err := Export(context.Background(), store, ExportOptions{Out: zipPath, Scrub: &scrub.Options{KnownHosts: []string{plantedHost}}}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	raw, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatalf("read zip: %v", err)
	}
	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))
	report, err := Import(context.Background(), dst, ImportOptions{From: zipPath, CreateProjects: true})
	if err != nil || report.Created != 4 || len(raw) == 0 {
		t.Fatalf("zip import %+v %v", report, err)
	}
}
