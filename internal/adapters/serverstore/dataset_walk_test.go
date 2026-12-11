package serverstore

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The dataset job routes (S6 §8) walked with every actor of the exchange
// walk (owner, other, admin, viewer, outsider, superadmin, project-limited
// tokens of a member and of a superadmin, a machine-bound token), with the
// access audit sink up and down, on the memory store and PostgreSQL.
// Dataset content is checked by the words of each decision. Synthetic data.

// datasetWalkRoutes are the GET routes of dataset jobs; the visibility route
// table leaves them to this walk.
var datasetWalkRoutes = map[string]bool{
	"GET /v1/datasets":               true,
	"GET /v1/datasets/consent":       true,
	"GET /v1/datasets/{id}":          true,
	"GET /v1/datasets/{id}/download": true,
}

type datasetWalk struct {
	*exchangeWalk
	api *httpapi.API
}

func TestDatasetRouteWalkMemory(t *testing.T) {
	runDatasetRouteWalk(t, httpapi.NewMemoryStore())
}

func TestDatasetRouteWalkPostgres(t *testing.T) {
	runDatasetRouteWalk(t, newTestStore(t))
}

// walk decisions: word -> (author, project, visibility).
var datasetWalkDecisions = []struct{ word, actor, project, visibility string }{
	{"ownerprivate", "owner", walkProject, "private"},
	{"ownershared", "owner", walkProject, "project"},
	{"ownerside", "owner", "vis_side", "project"},
	{"otherprivate", "other", walkProject, "private"},
	{"othershared", "other", walkProject, "project"},
	{"superown", "super", walkProject, "project"},
}

func newDatasetWalk(t *testing.T, base httpapi.Store) *datasetWalk {
	t.Helper()
	dir := t.TempDir()
	api, w := newExchangeWalkWith(t, base, func(cfg *httpapi.Config) { cfg.DatasetDir = dir })
	d := &datasetWalk{exchangeWalk: w, api: api}
	d.call(http.MethodPut, "/v1/settings/"+domain.SettingDatasetsEnabled, map[string]any{"value": true}, "super", http.StatusOK)
	for _, decision := range datasetWalkDecisions {
		d.call(http.MethodPost, "/v1/projects/"+decision.project+"/decisions", map[string]any{
			"title": "Adopt " + decision.word + " design", "status": "accepted", "visibility": decision.visibility,
			"context":      "Context of " + decision.word + " written with enough words.",
			"consequences": []string{"the team follows " + decision.word},
		}, decision.actor, http.StatusCreated)
	}
	return d
}

// job creates a job as actor and runs the queue; want is the create status.
func (d *datasetWalk) job(actor, scope string, headers map[string]string, want int) domain.DatasetJob {
	d.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"recipe": "decision-rationale", "scope": scope, "validationPercent": 0,
		"filter": map[string]any{"includeUnreviewed": true},
	})
	got := d.post("/v1/datasets", actor, body, mergeWalkHeaders(headers))
	if got.status != want {
		d.t.Fatalf("create %s job as %s: %d, want %d; body = %s", scope, actor, got.status, want, got.body)
	}
	if want != http.StatusAccepted {
		return domain.DatasetJob{}
	}
	var job domain.DatasetJob
	if err := json.Unmarshal(got.body, &job); err != nil {
		d.t.Fatal(err)
	}
	for d.api.DatasetJobs().RunNext(context.Background()) {
	}
	return d.get(job.ID, actor)
}

func mergeWalkHeaders(headers map[string]string) map[string]string {
	out := map[string]string{"Content-Type": "application/json"}
	for k, v := range headers {
		out[k] = v
	}
	return out
}

func (d *datasetWalk) get(id, actor string) domain.DatasetJob {
	d.t.Helper()
	var job domain.DatasetJob
	if err := json.Unmarshal(d.call(http.MethodGet, "/v1/datasets/"+id, nil, actor, http.StatusOK), &job); err != nil {
		d.t.Fatal(err)
	}
	return job
}

// words downloads a succeeded job as actor and returns the walk words found.
func (d *datasetWalk) words(job domain.DatasetJob, actor string) []string {
	d.t.Helper()
	if job.Status != domain.DatasetJobSucceeded {
		d.t.Fatalf("job = %+v", job)
	}
	var link struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(d.call(http.MethodPost, "/v1/datasets/"+job.ID+"/download-link", nil, actor, http.StatusCreated), &link); err != nil {
		d.t.Fatal(err)
	}
	resp, err := http.Get(d.url + link.URL)
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		d.t.Fatalf("download: %d %v", resp.StatusCode, err)
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		d.t.Fatal(err)
	}
	var text strings.Builder
	for _, file := range reader.File {
		if !strings.HasPrefix(file.Name, "data/") {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			d.t.Fatal(err)
		}
		content, _ := io.ReadAll(rc)
		_ = rc.Close()
		text.Write(content)
	}
	var found []string
	for _, decision := range datasetWalkDecisions {
		if strings.Contains(text.String(), decision.word) {
			found = append(found, decision.word)
		}
	}
	return found
}

func runDatasetRouteWalk(t *testing.T, base httpapi.Store) {
	d := newDatasetWalk(t, base)
	none := []string(nil)

	t.Run("scope=me per actor", func(t *testing.T) {
		d.t = t
		expect := map[string][]string{
			"owner": {"ownerprivate", "ownershared", "ownerside"}, "other": {"otherprivate", "othershared"},
			"admin": none, "outsider": none, "super": {"superown"},
			// The limited token reads the side project only.
			"limited": {"ownerside"}, "superlimited": none,
		}
		for actor, want := range expect {
			if got := d.words(d.job(actor, "me", nil, http.StatusAccepted), actor); !equalWords(got, want) {
				t.Fatalf("%s scope=me = %v, want %v", actor, got, want)
			}
		}
		d.job("viewer", "me", nil, http.StatusForbidden)
		d.job("machine", "me", nil, http.StatusForbidden)
	})

	t.Run("scope=org follows user consent", func(t *testing.T) {
		d.t = t
		for _, actor := range []string{"owner", "other", "admin", "outsider", "viewer", "limited", "machine"} {
			d.job(actor, "org", nil, http.StatusForbidden)
		}
		d.call(http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, "other", http.StatusOK)
		job := d.job("super", "org", nil, http.StatusAccepted)
		if got := d.words(job, "super"); !equalWords(got, []string{"otherprivate", "othershared", "superown"}) {
			t.Fatalf("super scope=org = %v", got)
		}
		// The snapshot read other's private decision and private note: one
		// audit row per kind, all naming the job.
		rows := accessAuditRows(t, d)
		if len(rows) != 2 {
			t.Fatalf("access audit = %+v", rows)
		}
		for _, row := range rows {
			if row.SubjectUserID != d.users["other"] || row.ActorID != d.users["super"] || row.Route != "dataset job "+job.ID {
				t.Fatalf("access audit row = %+v", row)
			}
		}
		if got := d.words(d.job("superlimited", "org", nil, http.StatusAccepted), "superlimited"); len(got) != 0 {
			t.Fatalf("superlimited scope=org = %v", got)
		}
	})

	t.Run("org job fails closed without the audit sink", func(t *testing.T) {
		d.t = t
		d.store.fail.Store(true)
		defer d.store.fail.Store(false)
		job := d.job("super", "org", nil, http.StatusAccepted)
		if job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrAudit {
			t.Fatalf("audit down: %+v", job)
		}
		// A scope=me job reads no one else's private records.
		if got := d.words(d.job("owner", "me", nil, http.StatusAccepted), "owner"); len(got) != 3 {
			t.Fatalf("owner with audit down = %v", got)
		}
	})

	t.Run("job routes per actor", func(t *testing.T) {
		d.t = t
		job := d.job("owner", "me", nil, http.StatusAccepted)
		for actor, want := range map[string]int{
			"owner": http.StatusOK, "limited": http.StatusOK, "super": http.StatusOK, "superlimited": http.StatusOK,
			"other": http.StatusNotFound, "admin": http.StatusNotFound, "outsider": http.StatusNotFound,
			"viewer": http.StatusForbidden, "machine": http.StatusForbidden,
		} {
			if status, payload := d.request(http.MethodGet, "/v1/datasets/"+job.ID, nil, actor); status != want {
				t.Fatalf("GET job as %s: %d, want %d; %s", actor, status, want, payload)
			}
		}
		// Only the owner's own full credential gets a link: the limited
		// token cannot read every project of the job.
		for actor, want := range map[string]int{
			"owner": http.StatusCreated, "limited": http.StatusNotFound, "super": http.StatusNotFound,
			"other": http.StatusNotFound, "viewer": http.StatusForbidden, "machine": http.StatusForbidden,
		} {
			if status, payload := d.request(http.MethodPost, "/v1/datasets/"+job.ID+"/download-link", nil, actor); status != want {
				t.Fatalf("link as %s: %d, want %d; %s", actor, status, want, payload)
			}
		}
		for actor, want := range map[string]int{
			"owner": http.StatusOK, "other": http.StatusOK, "admin": http.StatusOK, "outsider": http.StatusOK, "super": http.StatusOK,
			"limited": http.StatusOK, "viewer": http.StatusForbidden, "machine": http.StatusForbidden,
		} {
			for _, path := range []string{"/v1/datasets", "/v1/datasets/consent"} {
				if status, payload := d.request(http.MethodGet, path, nil, actor); status != want {
					t.Fatalf("GET %s as %s: %d, want %d; %s", path, actor, status, want, payload)
				}
			}
		}
		// Listings hold the caller's own jobs; all=true needs the superadmin.
		var list struct {
			Items []domain.DatasetJob `json:"items"`
		}
		if err := json.Unmarshal(d.call(http.MethodGet, "/v1/datasets", nil, "other", http.StatusOK), &list); err != nil {
			t.Fatal(err)
		}
		for _, item := range list.Items {
			if item.UserID != d.users["other"] {
				t.Fatalf("other lists a job of %s", item.UserID)
			}
		}
		d.call(http.MethodGet, "/v1/datasets?all=true", nil, "admin", http.StatusForbidden)
		d.call(http.MethodGet, "/v1/datasets?all=true", nil, "super", http.StatusOK)
		// The download link is refused with another account's header.
		var link struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(d.call(http.MethodPost, "/v1/datasets/"+job.ID+"/download-link", nil, "owner", http.StatusCreated), &link); err != nil {
			t.Fatal(err)
		}
		if status, _ := d.request(http.MethodGet, link.URL, nil, "other"); status != http.StatusNotFound {
			t.Fatalf("download with other's header: %d", status)
		}
	})
}

func equalWords(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func accessAuditRows(t *testing.T, d *datasetWalk) []httpapi.AccessAuditEntry {
	t.Helper()
	var body struct {
		Items []httpapi.AccessAuditEntry `json:"items"`
	}
	if err := json.Unmarshal(d.call(http.MethodGet, "/v1/access-audit", nil, "admin", http.StatusOK), &body); err != nil {
		t.Fatal(err)
	}
	return body.Items
}
