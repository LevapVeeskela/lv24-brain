package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// The LvEF client calls against a real in-memory server and against fakes
// for the failure shapes. Synthetic data only.

func newSuperadminClient(t *testing.T) *Client {
	t.Helper()
	client, store := newServerBackedClient(t)
	ctx := context.Background()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "exchange-super", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, hash, display, err := auth.GenerateToken("brain_", 32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAPIToken(ctx, httpapi.APITokenRecord{
		UserID: user.ID, Name: "exchange", Role: domain.RoleSuperadmin, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	super, err := New(Config{BaseURL: client.BaseURL(), Token: raw, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return super
}

func TestExportAndImportArchiveAgainstTheServer(t *testing.T) {
	// Arrange
	client := newSuperadminClient(t)
	ctx := context.Background()
	if err := client.do(ctx, http.MethodPost, "/v1/projects", nil, map[string]any{"id": "alpha", "name": "alpha"}, &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"one", "two"} {
		if err := client.do(ctx, http.MethodPost, "/v1/projects/alpha/notes", nil, map[string]any{"title": title, "body": "b"}, &map[string]any{}); err != nil {
			t.Fatal(err)
		}
	}
	// Act
	var archive bytes.Buffer
	result, err := client.ExportArchive(ctx, ExportOptions{Scope: exchange.ExportScopeOrg, ProjectID: "alpha", Reason: "synthetic"}, &archive)
	if err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	summary, err := client.ImportArchive(ctx, ImportOptions{DryRun: true}, bytes.NewReader(archive.Bytes()))
	// Assert
	if err != nil {
		t.Fatalf("ImportArchive: %v", err)
	}
	if !result.Confirmed || result.Records != 2 {
		t.Fatalf("result = %+v, want 2 confirmed records", result)
	}
	bundle, err := exchange.ReadArchive(bytes.NewReader(archive.Bytes()), int64(archive.Len()), exchange.DefaultArchiveLimits())
	if err != nil || len(bundle.Records) != 2 {
		t.Fatalf("bundle = %d records, %v", len(bundle.Records), err)
	}
	if !summary.DryRun || summary.Totals.Unchanged != 2 || summary.Totals.Created != 0 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestExportArchiveRefusalIsMapped(t *testing.T) {
	client, _ := newServerBackedClient(t) // an admin: scope=org needs a superadmin
	_, err := client.ExportArchive(context.Background(), ExportOptions{Scope: exchange.ExportScopeOrg}, &bytes.Buffer{})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}
}

func fakeExchangeServer(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{BaseURL: server.URL, Token: "synthetic-token", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestExportArchiveTrailerRule(t *testing.T) {
	// A trailer that is present and not "complete" fails; a missing trailer
	// (dropped by a proxy) is unconfirmed, and the archive check refuses
	// the partial bytes.
	for name, trailer := range map[string]string{"error trailer": "error", "no trailer": ""} {
		t.Run(name, func(t *testing.T) {
			client := fakeExchangeServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Trailer", exchange.ExportStatusTrailer)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("PK partial bytes"))
				if trailer != "" {
					w.Header().Set(exchange.ExportStatusTrailer, trailer)
				}
			})
			var got bytes.Buffer
			result, err := client.ExportArchive(context.Background(), ExportOptions{}, &got)
			if trailer != "" {
				if !errors.Is(err, ErrExportIncomplete) {
					t.Fatalf("err = %v, want ErrExportIncomplete", err)
				}
				return
			}
			if err != nil || result.Confirmed {
				t.Fatalf("result = %+v, err = %v, want unconfirmed", result, err)
			}
			if _, err := exchange.ReadArchive(bytes.NewReader(got.Bytes()), int64(got.Len()), exchange.DefaultArchiveLimits()); err == nil {
				t.Fatal("partial bytes verified")
			}
		})
	}
}

func TestImportArchiveIncompleteCarriesTheSummary(t *testing.T) {
	// Arrange
	client := fakeExchangeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("createProjects") != "true" || r.Header.Get("Content-Type") != exchange.ArchiveContentType {
			t.Errorf("request = %s %v", r.URL, r.Header)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":  map[string]string{"code": "import_incomplete", "message": "stopped"},
			"result": exchange.ImportSummary{Totals: exchange.ImportCounts{Created: 3}},
		})
	})
	// Act
	_, err := client.ImportArchive(context.Background(), ImportOptions{CreateProjects: true}, strings.NewReader("zip"))
	// Assert
	var incomplete *ImportIncompleteError
	if !errors.As(err, &incomplete) || incomplete.Summary.Totals.Created != 3 {
		t.Fatalf("err = %v", err)
	}
}

func TestImportArchiveValidationErrorIsMapped(t *testing.T) {
	client := fakeExchangeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"archive_invalid","message":"bad zip"}}`))
	})
	_, err := client.ImportArchive(context.Background(), ImportOptions{}, strings.NewReader("zip"))
	if !errors.Is(err, domain.ErrValidation) || ErrorCode(err) != "archive_invalid" {
		t.Fatalf("err = %v (code %q)", err, ErrorCode(err))
	}
}
