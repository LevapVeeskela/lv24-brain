package serverstore

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// The download links of exports and of the audit CSV and the import plan
// binding (S5 server package 5), over HTTP against the memory store and
// PostgreSQL. Synthetic accounts only.

func TestAdminLinkRoutesMemory(t *testing.T) {
	runAdminLinkRoutes(t, httpapi.NewMemoryStore())
}

func TestAdminLinkRoutesPostgres(t *testing.T) {
	runAdminLinkRoutes(t, newTestStore(t))
}

type mintedLink struct {
	URL  string `json:"url"`
	Link string `json:"link"`
}

// fetch sends GET path with optional headers and returns the answer.
func (f *disableFixture) fetch(method, path string, header http.Header) (int, http.Header, []byte) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.url+path, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	for key, values := range header {
		req.Header[key] = values
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

// upload posts a zip to path as bearer.
func (f *disableFixture) upload(path string, archive []byte, bearer string) (int, []byte) {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.url+path, bytes.NewReader(archive))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/zip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.StatusCode, body
}

func (f *disableFixture) mint(path, bearer string, want int) mintedLink {
	f.t.Helper()
	var link mintedLink
	payload := f.call(http.MethodPost, path, nil, bearer, want)
	if want == http.StatusCreated {
		decode(f.t, payload, &link)
	}
	return link
}

func runAdminLinkRoutes(t *testing.T, store httpapi.Store) {
	f := newDisableFixture(t, store)
	root, _ := f.signIn("root")
	adm, _ := f.signIn("adm")
	mem, _ := f.signIn("mem")
	mem2, _ := f.signIn("mem2")
	viewer, _ := f.signIn("viewer")
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": "links", "name": "Links"}, root, http.StatusCreated)
	f.call(http.MethodPost, "/v1/projects/links/notes", map[string]any{"title": "link note", "body": "b"}, mem, http.StatusCreated)

	t.Run("an export link downloads once without a bearer", func(t *testing.T) {
		link := f.mint("/v1/export/link?project=links", mem, http.StatusCreated)
		if !strings.HasPrefix(link.URL, "/v1/export/download?link=xpl_") || !strings.HasPrefix(link.Link, "xpl_") {
			t.Fatalf("link = %+v", link)
		}
		// HEAD leaves the link alone.
		if status, _, _ := f.fetch(http.MethodHead, link.URL, nil); status != http.StatusMethodNotAllowed {
			t.Fatalf("HEAD = %d", status)
		}
		status, header, body := f.fetch(http.MethodGet, link.URL, nil)
		if status != http.StatusOK || header.Get("Content-Type") != "application/zip" ||
			header.Get("Content-Disposition") != `attachment; filename="brain-export.zip"` || !bytes.HasPrefix(body, []byte("PK")) {
			t.Fatalf("download = %d %v %d bytes", status, header, len(body))
		}
		if status, _, _ := f.fetch(http.MethodGet, link.URL, nil); status != http.StatusNotFound {
			t.Fatalf("second use = %d", status)
		}
		// The minting checks: scope beyond me, a viewer, an unreadable project.
		f.mint("/v1/export/link?scope=org", mem, http.StatusForbidden)
		f.mint("/v1/export/link", viewer, http.StatusForbidden)
		f.mint("/v1/export/link?project=nowhere", mem, http.StatusNotFound)
		f.mint("/v1/export/link?since=yesterday", mem, http.StatusBadRequest)
		// A link is bound to its kind and to its account.
		other := f.mint("/v1/export/link", mem, http.StatusCreated)
		if status, _, _ := f.fetch(http.MethodGet, "/v1/audit/csv?link="+other.Link, nil); status != http.StatusNotFound {
			t.Fatalf("an export link on the CSV route = %d", status)
		}
		again := f.mint("/v1/export/link", mem, http.StatusCreated)
		if status, _, _ := f.fetch(http.MethodGet, again.URL, http.Header{"Authorization": {"Bearer " + mem2}}); status != http.StatusNotFound {
			t.Fatalf("another account's bearer = %d", status)
		}
	})

	t.Run("a link of an account disabled or demoted since is refused", func(t *testing.T) {
		disabled := f.mint("/v1/export/link", mem2, http.StatusCreated)
		f.call(http.MethodPost, "/v1/users/"+f.ids["mem2"]+"/disable", nil, adm, http.StatusOK)
		if status, _, _ := f.fetch(http.MethodGet, disabled.URL, nil); status != http.StatusNotFound {
			t.Fatalf("disabled account's link = %d", status)
		}
		demoted := f.mint("/v1/audit/csv-link", adm, http.StatusCreated)
		var user struct {
			Revision int64 `json:"revision"`
		}
		decode(t, f.call(http.MethodGet, "/v1/users/"+f.ids["adm"], nil, root, http.StatusOK), &user)
		f.call(http.MethodPatch, "/v1/users/"+f.ids["adm"], map[string]any{"role": "member", "revision": user.Revision}, root, http.StatusOK)
		if status, _, _ := f.fetch(http.MethodGet, demoted.URL, nil); status != http.StatusNotFound {
			t.Fatalf("demoted account's link = %d", status)
		}
	})

	t.Run("the audit CSV is the console's file and is audited", func(t *testing.T) {
		f.call(http.MethodPut, "/v1/settings/capture.level", map[string]any{"value": "=1+1"}, root, http.StatusBadRequest)
		f.call(http.MethodPut, "/v1/settings/capture.level", map[string]any{"value": "full"}, root, http.StatusOK)
		f.mint("/v1/audit/csv-link?since=yesterday", root, http.StatusBadRequest)
		f.mint("/v1/audit/csv-link", mem, http.StatusForbidden)
		link := f.mint("/v1/audit/csv-link?action=settings.changed", root, http.StatusCreated)
		if !strings.HasPrefix(link.URL, "/v1/audit/csv?link=acl_") {
			t.Fatalf("link = %+v", link)
		}
		status, header, body := f.fetch(http.MethodGet, link.URL, nil)
		text := string(body)
		if status != http.StatusOK || header.Get("Content-Type") != "text/csv; charset=utf-8" || header.Get("X-Brain-Truncated") != "" ||
			!strings.HasPrefix(header.Get("Content-Disposition"), `attachment; filename="brain-audit-`) {
			t.Fatalf("csv = %d %v", status, header)
		}
		lines := strings.Split(strings.TrimSuffix(text, "\r\n"), "\r\n")
		if lines[0] != "\uFEFF"+`"id","createdAt","actor","action","entityKind","entityId","revision","detail"` || len(lines) != 2 {
			t.Fatalf("csv lines = %q", lines)
		}
		if !strings.Contains(lines[1], `"settings.changed","setting","capture.level","",`) {
			t.Fatalf("row = %q", lines[1])
		}
		var audit struct {
			Items []struct {
				Action string         `json:"action"`
				Detail map[string]any `json:"detail"`
			} `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/audit?action=audit.csv_exported", nil, root, http.StatusOK), &audit)
		if len(audit.Items) != 1 || audit.Items[0].Detail["rows"] != float64(1) || audit.Items[0].Detail["truncated"] != false {
			t.Fatalf("csv audit = %+v", audit.Items)
		}
	})

	t.Run("an import bound to a dry run's plan refuses a changed plan", func(t *testing.T) {
		exportLink := f.mint("/v1/export/link?project=links&scope=org", root, http.StatusCreated)
		_, _, archive := f.fetch(http.MethodGet, exportLink.URL, nil)
		var plan struct {
			PlanHash string `json:"planHash"`
			DryRun   bool   `json:"dryRun"`
		}
		status, payload := f.upload("/v1/import?dryRun=true", archive, root)
		decode(t, payload, &plan)
		if status != http.StatusOK || len(plan.PlanHash) != 64 || !plan.DryRun {
			t.Fatalf("dry run = %d %s", status, payload)
		}
		// The same archive and options: the plan is unchanged.
		if status, payload := f.upload("/v1/import?planHash="+plan.PlanHash, archive, root); status != http.StatusOK || !strings.Contains(string(payload), plan.PlanHash) {
			t.Fatalf("bound import = %d %s", status, payload)
		}
		// Other options, or other archive bytes, make another plan.
		status, payload = f.upload("/v1/import?createProjects=true&planHash="+plan.PlanHash, archive, root)
		var refusal struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					PlanHash string `json:"planHash"`
				} `json:"details"`
			} `json:"error"`
		}
		decode(t, payload, &refusal)
		if status != http.StatusConflict || refusal.Error.Code != "plan_changed" || len(refusal.Error.Details.PlanHash) != 64 || refusal.Error.Details.PlanHash == plan.PlanHash {
			t.Fatalf("changed options = %d %s", status, payload)
		}
		f.call(http.MethodPost, "/v1/projects/links/notes", map[string]any{"title": "second note", "body": "b"}, mem, http.StatusCreated)
		secondLink := f.mint("/v1/export/link?project=links&scope=org", root, http.StatusCreated)
		_, _, second := f.fetch(http.MethodGet, secondLink.URL, nil)
		if status, _ := f.upload("/v1/import?planHash="+plan.PlanHash, second, root); status != http.StatusConflict {
			t.Fatalf("another archive = %d", status)
		}
		if status, _ := f.upload("/v1/import?dryRun=true&planHash="+plan.PlanHash, second, root); status != http.StatusConflict {
			t.Fatalf("a dry run with another plan = %d", status)
		}
		if status, _ := f.upload("/v1/import?planHash=ABC", archive, root); status != http.StatusBadRequest {
			t.Fatalf("a malformed plan hash = %d", status)
		}
	})
}
