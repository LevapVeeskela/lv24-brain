package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Download links of exports and of the audit CSV: refusals at mint time,
// fail-closed audit at redeem time and single use under concurrency.
// Synthetic users and records only.

func (f wp6Fixture) mintLink(t *testing.T, path string, headers map[string]string, want int) linkAnswer {
	t.Helper()
	got := exchangeCall(t, http.MethodPost, f.url+path, f.super, nil, headers)
	if got.status != want {
		t.Fatalf("POST %s = %d, want %d; body = %s", path, got.status, want, got.body)
	}
	var answer linkAnswer
	if want == http.StatusCreated {
		if err := json.Unmarshal(got.body, &answer); err != nil {
			t.Fatal(err)
		}
	}
	return answer
}

func (f wp6Fixture) redeemLink(t *testing.T, answer linkAnswer) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(f.url + answer.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

func TestExportLinkMintRefusesAMissingReasonAsJSON(t *testing.T) {
	// Arrange: the org export holds another user's private note and the
	// server requires a reason.
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	// Act: mint without a reason.
	got := exchangeCall(t, http.MethodPost, f.url+"/v1/export/link?scope=org", f.super, nil, nil)
	// Assert: a JSON refusal at mint, no link.
	if got.status != http.StatusBadRequest || errorCode(t, got.body) != accessReasonRequiredCode {
		t.Fatalf("mint = %d %s", got.status, got.body)
	}
	// Act: with a reason the mint succeeds and audits nothing yet.
	answer := f.mintLink(t, "/v1/export/link?scope=org", map[string]string{AccessReasonHeader: "synthetic legal hold"}, http.StatusCreated)
	if rows := f.allAccessAudit(t, ""); len(rows) != 0 {
		t.Fatalf("the mint wrote access-audit rows: %+v", rows)
	}
	// Assert: the download audits the read with the kept reason.
	if status, _, _ := f.redeemLink(t, answer); status != http.StatusOK {
		t.Fatalf("redeem = %d", status)
	}
	if rows := f.allAccessAudit(t, ""); len(rows) != 1 || rows[0].Reason != "synthetic legal hold" {
		t.Fatalf("audit rows = %+v", rows)
	}
}

func TestExportLinkMintRefusesATooLargeExport(t *testing.T) {
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	previous := archiveLimits
	t.Cleanup(func() { archiveLimits = previous })
	archiveLimits.MaxTotalBytes = 64
	got := exchangeCall(t, http.MethodPost, f.url+"/v1/export/link?scope=org", f.super, nil, nil)
	if got.status != http.StatusRequestEntityTooLarge || errorCode(t, got.body) != exportTooLargeCode {
		t.Fatalf("mint = %d %s", got.status, got.body)
	}
}

func TestExportLinkRedeemFailsClosedWhenTheAccessAuditIsDown(t *testing.T) {
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	answer := f.mintLink(t, "/v1/export/link?scope=org", nil, http.StatusCreated)
	f.faults.failAudit.Store(true)
	status, header, body := f.redeemLink(t, answer)
	if status != http.StatusServiceUnavailable || errorCode(t, []byte(body)) != accessAuditUnavailableCode || strings.Contains(header.Get("Content-Type"), "zip") {
		t.Fatalf("redeem = %d %s %q", status, header.Get("Content-Type"), body)
	}
}

func TestAuditCSVFailsClosedWhenTheAuditSinkIsDown(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	answer := f.mintLink(t, "/v1/audit/csv-link", nil, http.StatusCreated)
	f.faults.failSecurity.Store(true)
	// Act
	status, header, body := f.redeemLink(t, answer)
	// Assert: no file without its audit row.
	if status != http.StatusServiceUnavailable || errorCode(t, []byte(body)) != accessAuditUnavailableCode ||
		strings.HasPrefix(header.Get("Content-Type"), "text/csv") || header.Get("Content-Disposition") != "" {
		t.Fatalf("redeem = %d %v %q", status, header, body)
	}
	// The sink back: a fresh link serves the file and writes the row.
	f.faults.failSecurity.Store(false)
	answer = f.mintLink(t, "/v1/audit/csv-link", nil, http.StatusCreated)
	if status, header, _ := f.redeemLink(t, answer); status != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "text/csv") {
		t.Fatalf("redeem = %d %v", status, header)
	}
	events, err := f.store.ListAuditEvents(seeAll(), AuditFilter{Action: AuditCSVExported})
	if err != nil || len(events) != 1 {
		t.Fatalf("audit rows = %v, %v", events, err)
	}
}

func TestDownloadLinkIsRedeemedOnceUnderConcurrency(t *testing.T) {
	// Arrange
	links := newDownloadLinks(nil)
	link, _, err := links.issueLink(exportLinkPrefix, auth.Principal{User: domain.User{ID: "user_1"}}, nil, exportLinkTarget, linkReplay{})
	if err != nil {
		t.Fatal(err)
	}
	// Act: many redeemers at once.
	var wins atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, ok := links.redeem(link, exportLinkTarget); ok {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	// Assert
	if wins.Load() != 1 {
		t.Fatalf("redeemed %d times, want exactly once", wins.Load())
	}
}

func TestSettingVersionConflictNeverReachesACallerWithoutTheCapability(t *testing.T) {
	// Arrange: the key is at version 1.
	f := newWP6Fixture(t, nil)
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	stale := map[string]any{"value": false, "expectedVersion": 0}
	// Act: an admin (settings.read, not settings.manage) sends a stale version.
	payload := f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, stale, f.admin, http.StatusForbidden)
	// Assert: refused by the capability before the version compare.
	if strings.Contains(string(payload), `"setting"`) || strings.Contains(string(payload), "conflict") {
		t.Fatalf("refusal leaked the setting: %s", payload)
	}
	// The superadmin gets the conflict with the current setting.
	payload = f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, stale, f.super, http.StatusConflict)
	if !strings.Contains(string(payload), `"version":1`) {
		t.Fatalf("conflict = %s", payload)
	}
}
