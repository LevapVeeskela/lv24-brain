package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// GET /v1/logs pages backwards (before=) and forwards (after=), and says
// when the ring already evicted records after a position; GET
// /v1/logs/stream resumes from after= (or Last-Event-ID) without a gap the
// ring can fill and without duplicates.

func newLogCursorFixture(t *testing.T, records int) (*machineFixture, *fakeLogs) {
	t.Helper()
	logs := &fakeLogs{}
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i := 1; i <= records; i++ {
		logs.add(slog.LevelInfo, fmt.Sprintf("record %d", i), base.Add(time.Duration(i)*time.Second))
	}
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.Logs = logs })
	return f, logs
}

func decodeLogPage(t *testing.T, payload []byte) logListResponse {
	t.Helper()
	var page logListResponse
	if err := json.Unmarshal(payload, &page); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
	return page
}

func logSeqs(items []LogEntry) string {
	parts := []string{}
	for _, item := range items {
		parts = append(parts, fmt.Sprint(item.Seq))
	}
	return strings.Join(parts, ",")
}

func TestLogListPagesBothWaysAndReportsEvictedRecords(t *testing.T) {
	// Arrange
	f, logs := newLogCursorFixture(t, 10)
	admin := f.sessions["admin"].AccessToken
	get := func(query string) logListResponse {
		return decodeLogPage(t, f.do(t, http.MethodGet, "/v1/logs?q=record&"+query, nil, admin, http.StatusOK))
	}
	// Act + Assert: backwards from 6, forwards from 3.
	if page := get("before=6&limit=2"); logSeqs(page.Items) != "4,5" || page.OldestSeq != 1 || page.LatestSeq != 10 || page.Missed != 0 {
		t.Fatalf("before = %+v", page)
	}
	if page := get("after=3&limit=2"); logSeqs(page.Items) != "4,5" {
		t.Fatalf("after = %+v", page)
	}
	// The ring evicts 1-4: a position at 2 missed 3 and 4.
	logs.evict(4)
	if page := get("after=2&limit=3"); logSeqs(page.Items) != "5,6,7" || page.OldestSeq != 5 || page.Missed != 2 || page.Reset {
		t.Fatalf("after an eviction = %+v", page)
	}
	if page := get("after=4"); page.Missed != 0 {
		t.Fatalf("a position just before the window = %+v", page)
	}
	// A position past the newest record: the sequences began again; the
	// cursor is dropped and the page starts from the oldest record.
	if page := get("after=99"); logSeqs(page.Items) != "5,6,7,8,9,10" || !page.Reset || page.Missed != 0 {
		t.Fatalf("after a restart = %+v", page)
	}
	// Every answer names the ring's epoch; a cursor of this epoch is used.
	if page := get("after=6&epoch=fakeepoch1"); logSeqs(page.Items) != "7,8,9,10" || page.Reset || page.Epoch != "fakeepoch1" {
		t.Fatalf("same epoch = %+v", page)
	}
	// A cursor from another epoch (a restart that already logged past the
	// old position) is reset, in its own direction.
	logs.setEpoch("fakeepoch2")
	if page := get("after=6&epoch=fakeepoch1"); logSeqs(page.Items) != "5,6,7,8,9,10" || !page.Reset || page.Epoch != "fakeepoch2" {
		t.Fatalf("after, other epoch = %+v", page)
	}
	if page := get("before=8&epoch=fakeepoch1&limit=2"); logSeqs(page.Items) != "9,10" || !page.Reset {
		t.Fatalf("before, other epoch = %+v", page)
	}
	if page := get("epoch=fakeepoch1&limit=2"); logSeqs(page.Items) != "9,10" || page.Reset {
		t.Fatalf("no cursor = %+v", page)
	}
	for _, query := range []string{"after=-1", "before=0", "before=x", "after=2&before=5", "after=0&before=5", "after=2&epoch=not-an-epoch"} {
		f.do(t, http.MethodGet, "/v1/logs?"+query, nil, admin, http.StatusBadRequest)
	}
	f.do(t, http.MethodGet, "/v1/logs/stream?before=5", nil, admin, http.StatusBadRequest)
	f.do(t, http.MethodGet, "/v1/logs?after=2", nil, f.sessions["member"].AccessToken, http.StatusForbidden)
}

// skipEpochFrame reads the stream's first frame, the epoch event.
func skipEpochFrame(t *testing.T, stream *sseStream, epoch string) {
	t.Helper()
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "event: epoch\n") || !strings.Contains(frame, `"epoch":"`+epoch+`"`) {
		t.Fatalf("first frame = %q, want the epoch event", frame)
	}
}

// nextLogFrame returns the next frame that is not a heartbeat.
func nextLogFrame(t *testing.T, stream *sseStream) string {
	t.Helper()
	for {
		frame, ok := stream.NextFrame(5 * time.Second)
		if !ok {
			t.Fatal("the stream ended or stalled")
		}
		if !strings.HasPrefix(frame, ":") && !strings.HasPrefix(frame, "retry:") {
			return frame
		}
	}
}

func TestLogStreamResumesAfterAPositionWithoutGapOrDuplicate(t *testing.T) {
	// Arrange: records 1-6, the ring evicted 1-3.
	f, logs := newLogCursorFixture(t, 6)
	logs.evict(3)
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream?after=1", f.sessions["admin"].AccessToken, "")
	defer stream.Close()
	// Act + Assert: the epoch, a gap event for 2 and 3, then 4-6 replayed.
	skipEpochFrame(t, stream, "fakeepoch1")
	gap := nextLogFrame(t, stream)
	if !strings.HasPrefix(gap, "event: gap") || !strings.Contains(gap, `"missed":2`) || !strings.Contains(gap, `"oldestSeq":4`) {
		t.Fatalf("gap frame = %q", gap)
	}
	for _, seq := range []string{"4", "5", "6"} {
		if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:"+seq+"\n") {
			t.Fatalf("replay frame = %q, want id %s", frame, seq)
		}
	}
	// A new record follows once; the replayed ones are not resent. The
	// stream subscribed before it replayed.
	if logs.subscribers() == 0 {
		t.Fatal("the stream did not subscribe before the replay")
	}
	logs.add(slog.LevelInfo, "record 7", time.Now())
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:7\n") {
		t.Fatalf("live frame = %q", frame)
	}
}

func TestLogStreamPastTheNewestRecordReportsAResetAndReplaysTheRing(t *testing.T) {
	// Arrange
	f, _ := newLogCursorFixture(t, 2)
	// Act: Last-Event-ID wins over after=.
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream?after=1", f.sessions["admin"].AccessToken, "50")
	defer stream.Close()
	// Assert
	skipEpochFrame(t, stream, "fakeepoch1")
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "event: reset") || !strings.Contains(frame, `"after":50`) {
		t.Fatalf("reset frame = %q", frame)
	}
	for _, seq := range []string{"1", "2"} {
		if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:"+seq+"\n") {
			t.Fatalf("replay frame = %q, want id %s", frame, seq)
		}
	}
}

func TestLogStreamFromAnotherEpochIsResetEvenWhenThePositionLooksValid(t *testing.T) {
	// Arrange: the new process already logged 1-4; the client's last id
	// is 2 of the previous epoch.
	f, logs := newLogCursorFixture(t, 4)
	logs.setEpoch("newepoch")
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream", f.sessions["admin"].AccessToken, "oldepoch:2")
	defer stream.Close()
	// Assert: reset, then the whole ring, not 3 and 4 only.
	skipEpochFrame(t, stream, "newepoch")
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "event: reset") || !strings.Contains(frame, `"epoch":"newepoch"`) {
		t.Fatalf("reset frame = %q", frame)
	}
	for _, seq := range []string{"1", "2", "3", "4"} {
		if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: newepoch:"+seq+"\n") {
			t.Fatalf("replay frame = %q, want id %s", frame, seq)
		}
	}
}

func TestLogStreamSameEpochResumesFromItsPosition(t *testing.T) {
	f, _ := newLogCursorFixture(t, 4)
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream?after=1&epoch=otherepoch", f.sessions["admin"].AccessToken, "fakeepoch1:2")
	defer stream.Close()
	skipEpochFrame(t, stream, "fakeepoch1")
	for _, seq := range []string{"3", "4"} {
		if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:"+seq+"\n") {
			t.Fatalf("replay frame = %q, want id %s", frame, seq)
		}
	}
}

func TestLogListFromZeroStartsAtTheOldestKeptRecordAndCountsTheEvicted(t *testing.T) {
	// Arrange: records 1-6, the ring evicted 1-3.
	f, logs := newLogCursorFixture(t, 6)
	admin := f.sessions["admin"].AccessToken
	get := func(query string) logListResponse {
		return decodeLogPage(t, f.do(t, http.MethodGet, "/v1/logs?"+query, nil, admin, http.StatusOK))
	}
	// Act + Assert: after=0 pages forwards from the oldest kept record and
	// counts every evicted one; no after= stays the newest records, no gap.
	if page := get("after=0&limit=2"); logSeqs(page.Items) != "1,2" || page.Missed != 0 || page.Reset {
		t.Fatalf("after=0 before an eviction = %+v", page)
	}
	logs.evict(3)
	if page := get("after=0&limit=2"); logSeqs(page.Items) != "4,5" || page.Missed != 3 || page.Reset {
		t.Fatalf("after=0 = %+v", page)
	}
	if page := get("after=0&epoch=fakeepoch1&limit=2"); logSeqs(page.Items) != "4,5" || page.Missed != 3 || page.Reset {
		t.Fatalf("after=0 with this epoch = %+v", page)
	}
	if page := get("limit=2"); logSeqs(page.Items) != "5,6" || page.Missed != 0 {
		t.Fatalf("no after = %+v", page)
	}
	// From another epoch: reset, from the oldest record, no gap count.
	if page := get("after=0&epoch=oldepoch&limit=2"); logSeqs(page.Items) != "4,5" || !page.Reset || page.Missed != 0 {
		t.Fatalf("after=0 from another epoch = %+v", page)
	}
}

func TestLogStreamFromZeroOnAnEmptyRingDeliversTheFirstRecord(t *testing.T) {
	// Arrange: an empty ring, as the console sees it (latestSeq 0).
	f, logs := newLogCursorFixture(t, 0)
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream?after=0&epoch=fakeepoch1", f.sessions["admin"].AccessToken, "")
	defer stream.Close()
	skipEpochFrame(t, stream, "fakeepoch1")
	if logs.subscribers() == 0 {
		t.Fatal("the stream did not subscribe")
	}
	// Act: a record arrives after the stream opened.
	logs.add(slog.LevelInfo, "record 1", time.Now())
	// Assert: delivered once, with no gap or reset before it.
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:1\nevent: log\n") {
		t.Fatalf("frame = %q, want record 1", frame)
	}
}

func TestLogStreamFromZeroReplaysTheRingAfterAGap(t *testing.T) {
	// Arrange: records 1-5 arrived and 1-2 were evicted before the stream
	// opened, so a client that listed an empty ring missed 1 and 2.
	f, logs := newLogCursorFixture(t, 5)
	logs.evict(2)
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream?after=0", f.sessions["admin"].AccessToken, "")
	defer stream.Close()
	// Act + Assert: a gap for the two evicted records, then 3-5, then live.
	skipEpochFrame(t, stream, "fakeepoch1")
	gap := nextLogFrame(t, stream)
	if !strings.HasPrefix(gap, "event: gap") || !strings.Contains(gap, `"after":0`) || !strings.Contains(gap, `"missed":2`) || !strings.Contains(gap, `"oldestSeq":3`) {
		t.Fatalf("gap frame = %q", gap)
	}
	for _, seq := range []string{"3", "4", "5"} {
		if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:"+seq+"\n") {
			t.Fatalf("replay frame = %q, want id %s", frame, seq)
		}
	}
	logs.add(slog.LevelInfo, "record 6", time.Now())
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:6\n") {
		t.Fatalf("live frame = %q", frame)
	}
}

func TestLogStreamWithoutAPositionStillStartsWithNewRecordsOnly(t *testing.T) {
	// Arrange
	f, logs := newLogCursorFixture(t, 3)
	stream := openSSEAt(t, f.ts.URL+"/v1/logs/stream", f.sessions["admin"].AccessToken, "")
	defer stream.Close()
	skipEpochFrame(t, stream, "fakeepoch1")
	// Act
	logs.add(slog.LevelInfo, "record 4", time.Now())
	// Assert: no replay of 1-3.
	if frame := nextLogFrame(t, stream); !strings.HasPrefix(frame, "id: fakeepoch1:4\n") {
		t.Fatalf("frame = %q, want record 4 only", frame)
	}
}
