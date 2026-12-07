package daemon

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

func TestEmbeddingRunLogsShortenedOnlyAboveZero(t *testing.T) {
	// Arrange
	reports := []EmbeddingRunReport{
		{Scanned: 3, Embedded: 3, Shortened: 2, Remaining: intPtr(0)},
		{Scanned: 3, Remaining: intPtr(0)},
	}
	runs := 0
	runner := embeddingFunc(func(context.Context) (EmbeddingRunReport, error) {
		report := reports[runs]
		runs++
		return report, nil
	})
	a := newTestAgent(t, t.TempDir(), &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}), func(o *Options) { o.Embedding, o.LogMaxBytes = runner, 1<<20 })

	// Act
	a.runEmbedding(context.Background())
	a.runEmbedding(context.Background())

	// Assert
	raw, err := os.ReadFile(a.logPath)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "embedding run") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 || !strings.HasSuffix(strings.TrimSpace(lines[0]), "remaining=0 shortened=2") ||
		strings.Contains(lines[1], "shortened") {
		t.Fatalf("log:\n%s", raw)
	}
}

type embeddingFunc func(context.Context) (EmbeddingRunReport, error)

func (f embeddingFunc) RunEmbedding(ctx context.Context) (EmbeddingRunReport, error) { return f(ctx) }
