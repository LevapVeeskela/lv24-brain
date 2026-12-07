package providerhttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func wantKind(t *testing.T, err error, want Kind) *Error {
	t.Helper()
	var shared *Error
	if !errors.As(err, &shared) {
		t.Fatalf("error = %v (%T), want *Error of kind %q", err, err, want)
	}
	if shared.Kind != want {
		t.Fatalf("kind = %q (%v), want %q", shared.Kind, err, want)
	}
	return shared
}

func TestLoopbackOnlyControl(t *testing.T) {
	for _, address := range []string{"127.0.0.1:80", "127.8.9.10:1", "[::1]:443"} {
		if err := LoopbackOnly("tcp", address, nil); err != nil {
			t.Errorf("LoopbackOnly(%q) = %v", address, err)
		}
	}
	for _, address := range []string{"192.0.2.1:80", "[2001:db8::1]:443", "10.0.0.1:1", "garbage"} {
		if err := LoopbackOnly("tcp", address, nil); !errors.Is(err, ErrNonLoopbackDial) {
			t.Errorf("LoopbackOnly(%q) = %v, want ErrNonLoopbackDial", address, err)
		}
	}
}

func TestParseEndpoint(t *testing.T) {
	cases := []struct {
		raw         string
		allowRemote bool
		wantErr     bool
		loopback    bool
	}{
		{"http://127.0.0.1:11434/v1", false, false, true},
		{"http://localhost/v1", false, false, true},
		{"http://[::1]:8080", false, false, true},
		{"https://api.example.com/v1", false, true, false},
		{"https://api.example.com/v1", true, false, false},
		{"http://api.example.com/v1", true, true, false},
		{"ftp://127.0.0.1", false, true, false},
		{"http://user:pw@127.0.0.1", false, true, false},
		{"http://127.0.0.1/?q=1", false, true, false},
		{"http://127.0.0.1/#f", false, true, false},
		{"127.0.0.1:80", false, true, false},
	}
	for _, tc := range cases {
		got, err := ParseEndpoint(tc.raw, tc.allowRemote, "record text")
		if tc.wantErr {
			wantKind(t, err, KindBlocked)
			if strings.Contains(err.Error(), "pw@") {
				t.Errorf("error echoes the URL: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseEndpoint(%q) = %v", tc.raw, err)
		}
		if got.Loopback != tc.loopback {
			t.Errorf("ParseEndpoint(%q).Loopback = %v", tc.raw, got.Loopback)
		}
	}
	_, err := ParseEndpoint("https://api.example.com", false, "record text")
	if !strings.Contains(err.Error(), "record text") {
		t.Fatalf("refusal does not name the payload: %v", err)
	}
}

func TestWithPath(t *testing.T) {
	ep, err := ParseEndpoint("http://127.0.0.1:1/v1/", false, "x")
	if err != nil {
		t.Fatal(err)
	}
	if got := ep.WithPath("/embeddings"); got != "http://127.0.0.1:1/v1/embeddings" {
		t.Fatalf("WithPath = %q", got)
	}
}

func TestNewClientForbidsRedirectsAndCookies(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("redirect was followed")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()
	client := NewClient(srv.Client(), time.Second, true)
	if client.Jar != nil {
		t.Fatal("client keeps a cookie jar")
	}
	_, err := Post(context.Background(), client, Request{Target: srv.URL, MaxBody: 10})
	wantKind(t, err, KindBlocked)
}

func TestPostCapsBodyAndMapsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 11)))
		case "/ok":
			_, _ = w.Write([]byte("0123456789"))
		case "/429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limited"}}`))
		case "/400":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"SECRET body with spaces"}}`))
		}
	}))
	defer srv.Close()
	client := NewClient(srv.Client(), time.Second, true)
	got, err := Post(context.Background(), client, Request{Target: srv.URL + "/ok", MaxBody: 10})
	if err != nil || string(got.Body) != "0123456789" {
		t.Fatalf("ok = %q, %v", got.Body, err)
	}
	_, err = Post(context.Background(), client, Request{Target: srv.URL + "/big", MaxBody: 10})
	wantKind(t, err, KindBadResponse)
	_, err = Post(context.Background(), client, Request{Target: srv.URL + "/429", MaxBody: 10,
		TokenOf: func([]byte) string { return "rate_limited" }})
	if e := wantKind(t, err, KindUnavailable); !strings.Contains(e.Message, "rate_limited") {
		t.Fatalf("token missing: %v", err)
	}
	_, err = Post(context.Background(), client, Request{Target: srv.URL + "/400", MaxBody: 10,
		TokenOf: func(data []byte) string { return string(data) }})
	if e := wantKind(t, err, KindRefused); strings.Contains(e.Message, "SECRET") {
		t.Fatalf("error body quoted: %v", err)
	}
}

func TestStatusKind(t *testing.T) {
	cases := map[int]Kind{401: KindUnauthorized, 403: KindUnauthorized, 402: KindMisconfigured,
		404: KindMisconfigured, 408: KindUnavailable, 429: KindUnavailable, 500: KindUnavailable,
		503: KindUnavailable, 400: KindRefused, 413: KindRefused, 422: KindRefused, 299: KindBadResponse}
	for status, want := range cases {
		if got, _ := StatusKind(status); got != want {
			t.Errorf("StatusKind(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestTransportErrorKeepsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := TransportError(ctx, context.Canceled)
	wantKind(t, err, KindUnavailable)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cause lost")
	}
}
