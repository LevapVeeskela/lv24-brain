package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func noSleep(context.Context, time.Duration) error { return nil }

func TestPostJSONSendsBodyAndRetriesServerErrors(t *testing.T) {
	// Arrange
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		if got := r.Header.Get("api-key"); got != "k" {
			t.Errorf("api-key header = %q", got)
		}
		data, _ := io.ReadAll(r.Body)
		var body map[string]int
		if err := json.Unmarshal(data, &body); err != nil || body["limit"] != 3 {
			t.Errorf("body = %s", data)
		}
		if attempts.Add(1) == 1 {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	client := NewHTTP(HTTPOptions{Client: server.Client(), Sleep: noSleep})
	var out struct{ OK bool }

	// Act
	err := client.PostJSON(context.Background(), server.URL, http.Header{"Api-Key": {"k"}}, map[string]int{"limit": 3}, &out)

	// Assert
	if err != nil || !out.OK || attempts.Load() != 2 {
		t.Fatalf("PostJSON = %v, out=%+v, attempts=%d", err, out, attempts.Load())
	}
}

func TestPostJSONRefusesRedirectsAndBoundsBody(t *testing.T) {
	// Arrange
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	var largeCalls atomic.Int32
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		largeCalls.Add(1)
		_, _ = w.Write([]byte(`{"x":"` + strings.Repeat("a", 200) + `"}`))
	}))
	defer large.Close()

	// Act
	redirectErr := NewHTTP(HTTPOptions{Client: redirect.Client(), Sleep: noSleep}).PostJSON(context.Background(), redirect.URL, nil, map[string]int{}, nil)
	largeErr := NewHTTP(HTTPOptions{Client: large.Client(), Sleep: noSleep, MaxBodyBytes: 64}).PostJSON(context.Background(), large.URL, nil, map[string]int{}, &struct{}{})

	// Assert
	var status *HTTPStatusError
	if !errors.As(redirectErr, &status) || status.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("redirect err = %v", redirectErr)
	}
	if !errors.Is(largeErr, ErrBodyTooLarge) || !strings.Contains(largeErr.Error(), "exceeds") || largeCalls.Load() != 1 {
		t.Fatalf("large err = %v after %d calls (an oversized body is not retried)", largeErr, largeCalls.Load())
	}
}
