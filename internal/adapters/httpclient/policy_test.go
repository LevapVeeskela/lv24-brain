package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The server policy on the client (S4 §7). Synthetic server and token only.

const policyTestToken = "brain_policy_test_token_0000000000"

func policyServer(t *testing.T, status int, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/policy" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	client, err := New(Config{BaseURL: server.URL, Token: policyTestToken})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestFetchPolicy(t *testing.T) {
	ok := policyServer(t, http.StatusOK, `{"capture":{"level":"prompts","enforce":true,"transcriptUpload":false},"reflection":{"mode":"both"}}`)
	got, err := ok.FetchPolicy(context.Background())
	if err != nil || got.Capture.Level != domain.CapturePrompts || got.Reflection.Mode != "both" || !got.Capture.Enforce {
		t.Fatalf("policy = %+v, %v", got, err)
	}
	if _, err := policyServer(t, http.StatusNotFound, `{"error":{"code":"not_found","message":"not found"}}`).FetchPolicy(context.Background()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("old server = %v, want ErrNotFound", err)
	}
	if _, err := policyServer(t, http.StatusUnauthorized, `{"error":{"code":"unauthorized","message":"no"}}`).FetchPolicy(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("401 = %v", err)
	}
}

func TestFilePolicyCacheRoundTrip(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "config")
	cache := NewFilePolicyCache(dir)
	entry := ports.CachedPolicy{
		Server: "https://brain.example.com", FetchedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC),
		Policy: domain.FallbackPolicy(),
	}
	if _, ok := cache.LoadPolicy(); ok {
		t.Fatal("empty cache loaded")
	}
	// Act
	if err := cache.SavePolicy(entry); err != nil {
		t.Fatal(err)
	}
	// Assert
	got, ok := cache.LoadPolicy()
	if !ok || got.Server != entry.Server || !got.FetchedAt.Equal(entry.FetchedAt) || got.Policy != entry.Policy {
		t.Fatalf("loaded = %+v, %v", got, ok)
	}
	path := filepath.Join(dir, PolicyCacheFile)
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "token") || strings.Contains(string(raw), policyTestToken) {
		t.Fatalf("cache file = %s, %v", raw, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, %v", info.Mode(), err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
	if err := cache.RemovePolicy(); err != nil {
		t.Fatal(err)
	}
	if err := cache.RemovePolicy(); err != nil {
		t.Fatalf("second remove = %v", err)
	}
	if _, ok := cache.LoadPolicy(); ok {
		t.Fatal("removed cache loaded")
	}
}

func TestFilePolicyCacheRejectsCorruptFiles(t *testing.T) {
	dir := t.TempDir()
	cache := NewFilePolicyCache(dir)
	path := filepath.Join(dir, PolicyCacheFile)
	for name, content := range map[string]string{
		"not json":      "{not json",
		"wrong version": `{"version":9,"server":"https://brain.example.com"}`,
		"empty":         "",
		"oversized":     `{"version":1,"server":"` + strings.Repeat("x", maxPolicyCacheBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ok := cache.LoadPolicy(); ok {
				t.Fatal("corrupt cache loaded")
			}
		})
	}
	if err := NewFilePolicyCache("").SavePolicy(ports.CachedPolicy{}); err == nil {
		t.Fatal("cache without a directory saved")
	}
}

func TestFilePolicyCacheFailureRecord(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "config")
	cache := NewFilePolicyCache(dir)
	failure := ports.PolicyFailure{Server: "https://brain.example.com", FailedAt: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)}
	if _, ok := cache.LoadPolicyFailure(); ok {
		t.Fatal("empty failure record loaded")
	}
	// Act
	if err := cache.SavePolicyFailure(failure); err != nil {
		t.Fatal(err)
	}
	// Assert
	got, ok := cache.LoadPolicyFailure()
	if !ok || got.Server != failure.Server || !got.FailedAt.Equal(failure.FailedAt) {
		t.Fatalf("loaded = %+v, %v", got, ok)
	}
	path := filepath.Join(dir, PolicyFailureFile)
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, %v", info.Mode(), err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || strings.Contains(entries[0].Name(), "outbox") {
		t.Fatalf("files = %v", entries)
	}
	if err := cache.ClearPolicyFailure(); err != nil {
		t.Fatal(err)
	}
	if err := cache.ClearPolicyFailure(); err != nil {
		t.Fatalf("second clear = %v", err)
	}
	if _, ok := cache.LoadPolicyFailure(); ok {
		t.Fatal("cleared record loaded")
	}
}

func TestFilePolicyCacheErrorsDoNotSayOutbox(t *testing.T) {
	// A file where the directory should be makes every write fail.
	parent := t.TempDir()
	blocker := filepath.Join(parent, "config")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := NewFilePolicyCache(filepath.Join(blocker, "sub")).SavePolicyFailure(ports.PolicyFailure{Server: "https://brain.example.com"})
	if err == nil || strings.Contains(err.Error(), "outbox") || !strings.Contains(err.Error(), "policy cache") {
		t.Fatalf("error = %v", err)
	}
	if err := writeAtomicAs(policyErrorLabel, policyTempPrefix, filepath.Join(parent, "missing"), PolicyCacheFile, []byte("{}")); err == nil ||
		strings.Contains(err.Error(), "outbox") {
		t.Fatalf("atomic write error = %v", err)
	}
}
