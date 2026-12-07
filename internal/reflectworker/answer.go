package reflectworker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/takeawaysview"
)

// errUnusableAnswer marks an answer the worker cannot submit: not one JSON
// object, a broken envelope, or a missing or unknown outcome. The message
// never quotes the answer.
var errUnusableAnswer = errors.New("reflection worker: unusable answer")

// answer is the output contract of the provider. Item-level validation,
// evidence resolution, limits, dedup and quarantine are left to
// app.SubmitReflection.
type answer struct {
	Outcome     string                `json:"outcome"`
	OutcomeNote string                `json:"outcome_note"`
	Takeaways   []takeawaysview.Draft `json:"takeaways"`
}

// MaxAnswerBytes bounds the provider's text before it is parsed; a longer
// answer is unusable, like invalid JSON.
const MaxAnswerBytes = 256 << 10

// parseAnswer reads the provider's text strictly as one JSON object, with
// unknown fields refused and nothing after it. Exactly one surrounding
// Markdown code fence (``` or ```json) is tolerated, and nothing else; a
// byte-order mark is not.
func parseAnswer(text string) (answer, error) {
	if len(text) > MaxAnswerBytes {
		return answer{}, fmt.Errorf("%w: longer than %d bytes", errUnusableAnswer, MaxAnswerBytes)
	}
	body, err := unfence(strings.TrimSpace(text))
	if err != nil {
		return answer{}, err
	}
	if !strings.HasPrefix(body, "{") {
		return answer{}, fmt.Errorf("%w: not a JSON object", errUnusableAnswer)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(body)))
	decoder.DisallowUnknownFields()
	var out answer
	if err := decoder.Decode(&out); err != nil {
		return answer{}, fmt.Errorf("%w: the JSON does not match the contract", errUnusableAnswer)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return answer{}, fmt.Errorf("%w: data after the object", errUnusableAnswer)
	}
	out.Outcome = strings.TrimSpace(out.Outcome)
	if out.Outcome == "" {
		return answer{}, fmt.Errorf("%w: the outcome is missing", errUnusableAnswer)
	}
	if !domain.SessionOutcome(out.Outcome).Valid() {
		return answer{}, fmt.Errorf("%w: the outcome is not success, partial, failed or abandoned", errUnusableAnswer)
	}
	return out, nil
}

// unfence removes one surrounding Markdown code fence. A fence must open on
// its own first line (``` or ```json) and close on its own last line; a text
// that holds another fence line is refused.
func unfence(text string) (string, error) {
	if !strings.HasPrefix(text, "```") {
		return text, nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	opening := strings.TrimSpace(lines[0])
	if len(lines) < 3 || (opening != "```" && !strings.EqualFold(opening, "```json")) ||
		strings.TrimSpace(lines[len(lines)-1]) != "```" {
		return "", fmt.Errorf("%w: a malformed code fence", errUnusableAnswer)
	}
	inner := lines[1 : len(lines)-1]
	for _, line := range inner {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			return "", fmt.Errorf("%w: more than one code fence", errUnusableAnswer)
		}
	}
	return strings.TrimSpace(strings.Join(inner, "\n")), nil
}
