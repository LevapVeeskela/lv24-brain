package mcpserver

import (
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestProblemRefusalRedactsReason pins the redaction of a problem reason: a
// parse error can quote a line of the damaged file, so a credential in that
// line never reaches the refusal an agent reads.
func TestProblemRefusalRedactsReason(t *testing.T) {
	// Arrange
	secret := strings.Join([]string{"ghp_", "0123456789abcdefghijklmnopqrstuvwxyzAB"}, "")
	err := &domain.ProblemError{
		Path:   "projects/alpha/ideas/idea-x.md",
		Kind:   "idea",
		Reason: "yaml: line 3: could not parse token: " + secret,
	}

	// Act
	refusal := refusalFrom(err)

	// Assert
	if strings.Contains(refusal.Message, secret) {
		t.Fatalf("refusal leaks the credential: %q", refusal.Message)
	}
	if !strings.Contains(refusal.Message, "yaml: line 3") || !strings.Contains(refusal.Message, "projects/alpha/ideas/idea-x.md") {
		t.Fatalf("refusal lost the path or reason: %q", refusal.Message)
	}
}
