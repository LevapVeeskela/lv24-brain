package app_test

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// TestBulkPromoteThroughput measures records per second of a bulk run over a
// synthetic memory store. It is skipped unless BRAIN_BULK_PROMOTE_BENCH is
// set to the number of proposals (for example 2000), so the normal test run
// stays fast.
func TestBulkPromoteThroughput(t *testing.T) {
	raw := os.Getenv("BRAIN_BULK_PROMOTE_BENCH")
	if raw == "" {
		t.Skip("set BRAIN_BULK_PROMOTE_BENCH=<count> to measure bulk promotion")
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count <= 0 {
		t.Fatalf("BRAIN_BULK_PROMOTE_BENCH = %q, want a positive count", raw)
	}
	fixture := newBulkFixture(t, bulkFixtureOptions{})
	texts := make([]string, count)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	fixture.write(t, texts...)
	fixture.run(t)
	digestStart := time.Now()
	if _, err := fixture.app.ProposalDigest(context.Background(), app.ProposalDigestOptions{
		ConnectionID: "mem", ProjectID: "demo", All: true, Write: true, Limit: count,
	}); err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	digestTook := time.Since(digestStart)

	start := time.Now()
	result, err := fixture.app.BulkPromote(context.Background(), withDefaults(app.BulkPromoteOptions{Yes: true}))
	took := time.Since(start)

	if err != nil {
		t.Fatalf("BulkPromote: %v", err)
	}
	if result.Promoted != count || result.Failed != 0 {
		t.Fatalf("result = %+v", summaryOf(result))
	}
	t.Logf("digest of %d memories: %s", count, digestTook.Round(time.Millisecond))
	t.Logf("bulk promotion of %d proposals: %s, %.1f records/s",
		count, took.Round(time.Millisecond), float64(count)/took.Seconds())
}
