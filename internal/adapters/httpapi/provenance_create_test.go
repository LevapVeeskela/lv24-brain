package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// createRecord posts one curated record and returns the created payload.
func createRecord(t *testing.T, baseURL, token, path string, body map[string]any) []byte {
	t.Helper()
	resp, payload := jsonRequest(t, http.MethodPost, baseURL+path, body, token)
	requireStatus(t, resp, payload, http.StatusCreated)
	return payload
}

// decodeProvenance reads the provenance of a created record. The provenance
// fields sit next to the record fields, so every kind decodes the same way.
func decodeProvenance(t *testing.T, payload []byte) domain.Provenance {
	t.Helper()
	var provenance domain.Provenance
	if err := json.Unmarshal(payload, &provenance); err != nil {
		t.Fatalf("decode provenance: %v (%s)", err, payload)
	}
	return provenance
}

// TestCreateRecordAgentProvenance verifies that the four create endpoints store
// the provenance object a client sends, including the session attribution, so
// an agent writing through the HTTP client keeps its session and harness.
func TestCreateRecordAgentProvenance(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	createProvenanceProject(t, ts.URL, admin.AccessToken, "provagent")

	sent := map[string]any{
		"origin":   "agent",
		"reviewed": true,
		"trust":    "stated",
		"session":  "ses_srv",
		"harness":  "opencode",
	}
	cases := []struct {
		name string
		path string
		body map[string]any
	}{
		{"note", "/v1/projects/provagent/notes", map[string]any{
			"title": "Agent note", "body": "written by an agent", "provenance": sent,
		}},
		{"decision", "/v1/projects/provagent/decisions", map[string]any{
			"title": "Agent decision", "provenance": sent,
		}},
		{"attempt", "/v1/projects/provagent/attempts", map[string]any{
			"title": "Agent attempt", "provenance": sent,
		}},
		{"handoff", "/v1/projects/provagent/handoffs", map[string]any{
			"summary": "Agent handoff", "provenance": sent,
		}},
	}
	want := domain.Provenance{
		Origin:   domain.OriginAgent,
		Reviewed: true,
		Trust:    domain.TrustStated,
		Session:  "ses_srv",
		Harness:  "opencode",
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := createRecord(t, ts.URL, admin.AccessToken, tc.path, tc.body)
			if got := decodeProvenance(t, payload); got != want {
				t.Fatalf("provenance = %+v, want %+v; body = %s", got, want, payload)
			}
		})
	}
}

// TestCreateRecordWithoutProvenanceStaysUnattributed verifies the compatibility
// default: an old client that sends no provenance object still writes a human,
// reviewed, verified record with no attribution.
func TestCreateRecordWithoutProvenanceStaysUnattributed(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	createProvenanceProject(t, ts.URL, admin.AccessToken, "provhuman")

	cases := []struct {
		name string
		path string
		body map[string]any
	}{
		{"note", "/v1/projects/provhuman/notes", map[string]any{"title": "Human note", "body": "typed by the owner"}},
		{"decision", "/v1/projects/provhuman/decisions", map[string]any{"title": "Human decision"}},
		{"attempt", "/v1/projects/provhuman/attempts", map[string]any{"title": "Human attempt"}},
		{"handoff", "/v1/projects/provhuman/handoffs", map[string]any{"summary": "Human handoff"}},
	}
	want := domain.Provenance{
		Origin:   domain.OriginHuman,
		Reviewed: true,
		Trust:    domain.TrustVerified,
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := createRecord(t, ts.URL, admin.AccessToken, tc.path, tc.body)
			if got := decodeProvenance(t, payload); got != want {
				t.Fatalf("provenance = %+v, want %+v; body = %s", got, want, payload)
			}
		})
	}
}

// TestCreateRecordRejectsInvalidProvenance verifies that a malformed provenance
// object is refused with 400 and never stored, on every create endpoint.
func TestCreateRecordRejectsInvalidProvenance(t *testing.T) {
	cases := []struct {
		name       string
		project    string
		collection string
		body       map[string]any
		wantField  string
	}{
		{
			name: "session over the byte limit", project: "badlong", collection: "notes",
			body: map[string]any{"title": "Note", "body": "body", "provenance": map[string]any{
				"session": strings.Repeat("s", 257),
			}},
			wantField: "session",
		},
		{
			name: "harness over the byte limit", project: "badharness", collection: "decisions",
			body: map[string]any{"title": "Decision", "provenance": map[string]any{
				"harness": strings.Repeat("h", 65),
			}},
			wantField: "harness",
		},
		{
			name: "unknown origin", project: "badorigin", collection: "attempts",
			body: map[string]any{"title": "Attempt", "provenance": map[string]any{
				"origin": "robot",
			}},
			wantField: "origin",
		},
		{
			name: "unknown trust", project: "badtrust", collection: "handoffs",
			body: map[string]any{"summary": "Handoff", "provenance": map[string]any{
				"trust": "maybe",
			}},
			wantField: "trust",
		},
		{
			name: "session with surrounding whitespace", project: "badpad", collection: "notes",
			body: map[string]any{"title": "Note", "body": "body", "provenance": map[string]any{
				"session": " ses_srv ",
			}},
			wantField: "session",
		},
		{
			name: "session with a control character", project: "badcontrol", collection: "notes",
			body: map[string]any{"title": "Note", "body": "body", "provenance": map[string]any{
				"session": "ses\u0000srv",
			}},
			wantField: "session",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts, _, _ := newTestServer(t, nil)
			admin := loginAs(t, ts.URL, adminLogin, adminPassword)
			createProvenanceProject(t, ts.URL, admin.AccessToken, tc.project)
			collectionPath := "/v1/projects/" + tc.project + "/" + tc.collection

			resp, payload := jsonRequest(t, http.MethodPost, ts.URL+collectionPath, tc.body, admin.AccessToken)
			requireStatus(t, resp, payload, http.StatusBadRequest)
			var envelope errorEnvelope
			if err := json.Unmarshal(payload, &envelope); err != nil {
				t.Fatalf("decode error envelope: %v (%s)", err, payload)
			}
			if envelope.Error.Code != "invalid_argument" {
				t.Fatalf("error code = %q, want invalid_argument; body = %s", envelope.Error.Code, payload)
			}
			if !strings.Contains(envelope.Error.Message, tc.wantField) {
				t.Fatalf("error message = %q, want it to name %q", envelope.Error.Message, tc.wantField)
			}

			// A refused create stores nothing.
			resp, payload = jsonRequest(t, http.MethodGet, ts.URL+collectionPath+"?include_unreviewed=true", nil, admin.AccessToken)
			requireStatus(t, resp, payload, http.StatusOK)
			if ids := recordIDs(t, payload); len(ids) != 0 {
				t.Fatalf("refused create was stored: %v", ids)
			}
		})
	}
}

// TestCreateRecordNullAndEmptyProvenanceUseHumanDefault verifies that an
// explicit null or empty provenance object means the human/reviewed/verified
// default, exactly like an absent object, on every create endpoint.
func TestCreateRecordNullAndEmptyProvenanceUseHumanDefault(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	createProvenanceProject(t, ts.URL, admin.AccessToken, "provnull")

	want := domain.Provenance{
		Origin:   domain.OriginHuman,
		Reviewed: true,
		Trust:    domain.TrustVerified,
	}
	values := []struct {
		name  string
		value any
	}{
		{"null", nil},
		{"empty object", map[string]any{}},
	}
	kinds := []struct {
		name string
		path string
		body func(provenance any) map[string]any
	}{
		{"note", "/v1/projects/provnull/notes", func(provenance any) map[string]any {
			return map[string]any{"title": "Note", "body": "body", "provenance": provenance}
		}},
		{"decision", "/v1/projects/provnull/decisions", func(provenance any) map[string]any {
			return map[string]any{"title": "Decision", "provenance": provenance}
		}},
		{"attempt", "/v1/projects/provnull/attempts", func(provenance any) map[string]any {
			return map[string]any{"title": "Attempt", "provenance": provenance}
		}},
		{"handoff", "/v1/projects/provnull/handoffs", func(provenance any) map[string]any {
			return map[string]any{"summary": "Handoff", "provenance": provenance}
		}},
	}
	for _, value := range values {
		for _, kind := range kinds {
			t.Run(value.name+"/"+kind.name, func(t *testing.T) {
				payload := createRecord(t, ts.URL, admin.AccessToken, kind.path, kind.body(value.value))
				if got := decodeProvenance(t, payload); got != want {
					t.Fatalf("provenance = %+v, want %+v; body = %s", got, want, payload)
				}
			})
		}
	}
}

// TestCreateRecordLastWriterAttributionRoundTrip verifies that the last-writer
// attribution of a created record survives the server round-trip, so an
// imported topic record keeps both the creator and the last body writer.
func TestCreateRecordLastWriterAttributionRoundTrip(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	createProvenanceProject(t, ts.URL, admin.AccessToken, "provlast")

	sent := map[string]any{
		"origin":      "import",
		"reviewed":    true,
		"trust":       "inferred",
		"session":     "ses_creator",
		"harness":     "claude",
		"lastSession": "ses_editor",
		"lastHarness": "opencode",
	}
	want := domain.Provenance{
		Origin:      domain.OriginImport,
		Reviewed:    true,
		Trust:       domain.TrustInferred,
		Session:     "ses_creator",
		Harness:     "claude",
		LastSession: "ses_editor",
		LastHarness: "opencode",
	}
	cases := []struct {
		name string
		path string
		body map[string]any
	}{
		{"note", "/v1/projects/provlast/notes", map[string]any{
			"title": "Imported note", "body": "body", "provenance": sent,
		}},
		{"decision", "/v1/projects/provlast/decisions", map[string]any{
			"title": "Imported decision", "provenance": sent,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := createRecord(t, ts.URL, admin.AccessToken, tc.path, tc.body)
			if got := decodeProvenance(t, payload); got != want {
				t.Fatalf("provenance = %+v, want %+v; body = %s", got, want, payload)
			}
		})
	}
}

// TestUpdateKeepsStoredProvenance verifies that update endpoints ignore a
// provenance object in the body and keep the provenance stored on the record.
func TestUpdateKeepsStoredProvenance(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	createProvenanceProject(t, ts.URL, admin.AccessToken, "provupdate")

	created := createRecord(t, ts.URL, admin.AccessToken, "/v1/projects/provupdate/notes", map[string]any{
		"title": "Agent note",
		"body":  "written by an agent",
		"provenance": map[string]any{
			"origin":   "agent",
			"reviewed": true,
			"trust":    "stated",
			"session":  "ses_create",
			"harness":  "opencode",
		},
	})
	var record struct {
		domain.Note
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(created, &record); err != nil {
		t.Fatalf("decode note: %v (%s)", err, created)
	}
	want := domain.Provenance{
		Origin:   domain.OriginAgent,
		Reviewed: true,
		Trust:    domain.TrustStated,
		Session:  "ses_create",
		Harness:  "opencode",
	}
	if record.Note.Provenance != want {
		t.Fatalf("created provenance = %+v, want %+v", record.Note.Provenance, want)
	}

	resp, payload := jsonRequest(t, http.MethodPatch, ts.URL+"/v1/notes/"+record.ID, map[string]any{
		"title": "Rewritten note",
		"body":  "rewritten by a person",
		"provenance": map[string]any{
			"origin":   "human",
			"reviewed": false,
			"trust":    "inferred",
			"session":  "ses_update",
			"harness":  "claude",
		},
		"revision": record.Revision,
	}, admin.AccessToken)
	requireStatus(t, resp, payload, http.StatusOK)
	var updated struct {
		domain.Note
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(payload, &updated); err != nil {
		t.Fatalf("decode updated note: %v (%s)", err, payload)
	}
	if updated.Note.Provenance != want {
		t.Fatalf("update replaced the provenance: %+v, want %+v", updated.Note.Provenance, want)
	}

	resp, payload = jsonRequest(t, http.MethodGet, ts.URL+"/v1/notes/"+record.ID, nil, admin.AccessToken)
	requireStatus(t, resp, payload, http.StatusOK)
	if got := decodeProvenance(t, payload); got != want {
		t.Fatalf("reread provenance = %+v, want %+v", got, want)
	}
}
