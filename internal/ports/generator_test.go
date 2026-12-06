package ports

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestGeneratorErrorFormatting(t *testing.T) {
	withStatus := &GeneratorError{Kind: GeneratorRefused, Status: 400, Message: "provider refused the request"}
	if got, want := withStatus.Error(), "text generator: refused (HTTP 400): provider refused the request"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	noStatus := &GeneratorError{Kind: GeneratorBlocked, Message: "prompt is empty"}
	if got, want := noStatus.Error(), "text generator: blocked: prompt is empty"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestGeneratorErrorKindValues(t *testing.T) {
	kinds := map[GeneratorErrorKind]string{
		GeneratorUnavailable:   "unavailable",
		GeneratorUnauthorized:  "unauthorized",
		GeneratorMisconfigured: "misconfigured",
		GeneratorRefused:       "refused",
		GeneratorBadResponse:   "bad_response",
		GeneratorBlocked:       "blocked",
	}
	for kind, want := range kinds {
		if string(kind) != want {
			t.Errorf("kind %q, want %q", kind, want)
		}
	}
	err := &GeneratorError{Kind: GeneratorMisconfigured, Status: 402, Message: "billing"}
	if got := err.Error(); got != "text generator: misconfigured (HTTP 402): billing" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestGeneratorErrorUnwrapDoesNotPrintCause(t *testing.T) {
	cause := errors.New("CAUSE-MARKER")
	err := &GeneratorError{Kind: GeneratorUnavailable, Message: "provider request cancelled", Err: context.Canceled}
	if !errors.Is(err, context.Canceled) {
		t.Fatal("errors.Is does not reach the cause")
	}
	wrapped := &GeneratorError{Kind: GeneratorUnavailable, Message: "m", Err: cause}
	if errors.Unwrap(wrapped) != cause {
		t.Fatal("Unwrap does not return Err")
	}
	if got := wrapped.Error(); got != "text generator: unavailable: m" {
		t.Fatalf("Error() prints the cause: %q", got)
	}
}

func TestGeneratorErrorKindOf(t *testing.T) {
	base := &GeneratorError{Kind: GeneratorUnauthorized, Message: "m"}
	cases := []struct {
		err  error
		want GeneratorErrorKind
	}{
		{nil, ""},
		{errors.New("plain"), ""},
		{base, GeneratorUnauthorized},
		{fmt.Errorf("worker: %w", base), GeneratorUnauthorized},
		{&GeneratorError{Kind: GeneratorBadResponse}, GeneratorBadResponse},
		{fmt.Errorf("run: %w", &GeneratorError{Kind: GeneratorMisconfigured, Status: 404}), GeneratorMisconfigured},
	}
	for _, tc := range cases {
		if got := GeneratorErrorKindOf(tc.err); got != tc.want {
			t.Errorf("GeneratorErrorKindOf(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
