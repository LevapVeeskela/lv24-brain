package exchange

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Archive read and write (the server side of LvEF, S4 §10). Synthetic data only.

func sampleArchive(t *testing.T) []byte {
	t.Helper()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var buf bytes.Buffer
	writer, err := NewArchiveWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	records := []RecordEntry{
		NoteEntry(domain.Note{ID: "n1", ProjectID: "alpha", Title: "first", Body: "body", Tags: []string{"x"}, CreatedAt: at, UpdatedAt: at}),
		DecisionEntry(domain.Decision{ID: "d1", ProjectID: "alpha", Title: "pick", CreatedAt: at, UpdatedAt: at}),
	}
	if err := writer.WriteRecords(records); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteProjects([]ProjectEntry{ProjectLine(domain.Project{ID: "alpha", Name: "Alpha", Kind: domain.ProjectKindOther})}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Close(NewManifest("test", "server", []string{"*"}, []string{"note", "decision"}, []string{"relation"}, at)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readBytes(raw []byte, limits ArchiveLimits) (Bundle, error) {
	return ReadArchive(bytes.NewReader(raw), int64(len(raw)), limits)
}

func TestArchiveRoundTrip(t *testing.T) {
	// Arrange
	raw := sampleArchive(t)
	// Act
	bundle, err := readBytes(raw, DefaultArchiveLimits())
	// Assert
	if err != nil {
		t.Fatalf("ReadArchive: %v", err)
	}
	if len(bundle.Records) != 2 || bundle.Records[0].ID != "n1" || bundle.Records[1].Kind != "decision" {
		t.Fatalf("records = %+v", bundle.Records)
	}
	if len(bundle.Projects) != 1 || bundle.Projects[0].Name != "Alpha" {
		t.Fatalf("projects = %+v", bundle.Projects)
	}
	if got := bundle.Manifest.Scope.Omitted; len(got) != 1 || got[0] != "relation" {
		t.Fatalf("omitted = %v", got)
	}
	if bundle.Manifest.Counts.Records != 2 || bundle.Manifest.Counts.Projects != 1 {
		t.Fatalf("counts = %+v", bundle.Manifest.Counts)
	}
	if note := EntryNote(bundle.Records[0]); note.Title != "first" || note.Body != "body" {
		t.Fatalf("note = %+v", note)
	}
}

func TestArchiveWithoutCloseIsRefused(t *testing.T) {
	// Arrange: a writer that stopped mid-stream leaves no central directory.
	var buf bytes.Buffer
	writer, err := NewArchiveWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteRecords([]RecordEntry{NoteEntry(domain.Note{ID: "n1", ProjectID: "alpha", Title: "t"})}); err != nil {
		t.Fatal(err)
	}
	// Act
	_, err = readBytes(buf.Bytes(), DefaultArchiveLimits())
	// Assert
	if !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("err = %v, want ErrArchiveInvalid", err)
	}
}

func TestArchiveTruncatedIsRefused(t *testing.T) {
	raw := sampleArchive(t)
	for _, cut := range []int{len(raw) - 1, len(raw) / 2, 10} {
		if _, err := readBytes(raw[:cut], DefaultArchiveLimits()); !errors.Is(err, ErrArchiveInvalid) {
			t.Fatalf("cut at %d: err = %v, want ErrArchiveInvalid", cut, err)
		}
	}
}

// zipOf builds a zip from name -> content in order.
func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		w, err := zw.Create(entry[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rezip copies the entries of a valid archive, replacing or adding some.
func rezip(t *testing.T, raw []byte, change map[string]string, extra ...[2]string) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var entries [][2]string
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		var content bytes.Buffer
		if _, err := content.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		_ = rc.Close()
		value := content.String()
		if replacement, ok := change[file.Name]; ok {
			value = replacement
		}
		entries = append(entries, [2]string{file.Name, value})
	}
	return zipOf(t, append(entries, extra...)...)
}

func manifestOf(t *testing.T, raw []byte) Manifest {
	t.Helper()
	bundle, err := readBytes(raw, DefaultArchiveLimits())
	if err != nil {
		t.Fatal(err)
	}
	return bundle.Manifest
}

func TestArchiveHostileInputs(t *testing.T) {
	raw := sampleArchive(t)
	manifest := manifestOf(t, raw)
	wrongVersion := manifest
	wrongVersion.FormatVersion, wrongVersion.Version = "9.0", "9.0"
	wrongVersionJSON, _ := json.Marshal(wrongVersion)
	wrongFormat := manifest
	wrongFormat.Format = "other"
	wrongFormatJSON, _ := json.Marshal(wrongFormat)
	tests := []struct {
		name    string
		raw     []byte
		limits  ArchiveLimits
		wantErr error
	}{
		{"not a zip", []byte("plain text"), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"traversal name", zipOf(t, [2]string{"../evil.jsonl", "{}"}, [2]string{ManifestFile, "{}"}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"absolute name", zipOf(t, [2]string{"/etc/evil", "x"}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"backslash traversal", zipOf(t, [2]string{`..\evil`, "x"}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"no manifest", zipOf(t, [2]string{RecordsFile, ""}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"duplicate entry", rezip(t, raw, nil, [2]string{RecordsFile, ""}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"wrong manifest version", rezip(t, raw, map[string]string{ManifestFile: string(wrongVersionJSON)}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"wrong format name", rezip(t, raw, map[string]string{ManifestFile: string(wrongFormatJSON)}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"tampered records", rezip(t, raw, map[string]string{RecordsFile: `{"kind":"note","id":"x","projectId":"alpha"}` + "\n"}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"unlisted records file", rezip(t, zipWithoutFile(t, raw), nil, [2]string{RecordsFile, ""}), DefaultArchiveLimits(), ErrArchiveInvalid},
		{"too many entries", raw, ArchiveLimits{MaxEntries: 2}, ErrArchiveTooLarge},
		{"entry too large", raw, ArchiveLimits{MaxEntryBytes: 64}, ErrArchiveTooLarge},
		{"total too large", raw, ArchiveLimits{MaxTotalBytes: 128}, ErrArchiveTooLarge},
		{"too many records", raw, ArchiveLimits{MaxRecords: 1}, ErrArchiveTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readBytes(tc.raw, tc.limits)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// zipWithoutFile drops records.jsonl from the archive and from the manifest.
func zipWithoutFile(t *testing.T, raw []byte) []byte {
	t.Helper()
	manifest := manifestOf(t, raw)
	files := manifest.Files[:0]
	for _, file := range manifest.Files {
		if file.Path != RecordsFile {
			files = append(files, file)
		}
	}
	manifest.Files = files
	encoded, _ := json.Marshal(manifest)
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var entries [][2]string
	for _, file := range reader.File {
		if file.Name == RecordsFile {
			continue
		}
		rc, _ := file.Open()
		var content strings.Builder
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(rc)
		_ = rc.Close()
		content.Write(buf.Bytes())
		value := content.String()
		if file.Name == ManifestFile {
			value = string(encoded)
		}
		entries = append(entries, [2]string{file.Name, value})
	}
	return zipOf(t, entries...)
}

func TestArchiveZipBombIsStoppedByTheBudget(t *testing.T) {
	// Arrange: a records file that inflates far beyond its compressed size and
	// lies about its size in the header is still cut by the read budget.
	big := strings.Repeat(" ", 1<<20)
	raw := sampleArchive(t)
	bomb := rezip(t, raw, map[string]string{RecordsFile: big})
	// Act
	_, err := readBytes(bomb, ArchiveLimits{MaxEntries: 16, MaxEntryBytes: 1 << 30, MaxTotalBytes: 64 << 10, MaxLineBytes: 4 << 20, MaxRecords: 10})
	// Assert
	if !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("err = %v, want ErrArchiveTooLarge", err)
	}
}

func TestArchiveCutAtEveryByteFailsVerification(t *testing.T) {
	// Arrange: the writer emits records, projects, tombstones, the manifest
	// and then the central directory. Every prefix of that stream (before the
	// manifest, between entries, inside an entry, after the last entry but
	// before or inside the central directory) is what a client keeps when a
	// proxy drops the completion trailer; verification alone must refuse it.
	raw := sampleArchive(t)
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if last := reader.File[len(reader.File)-1].Name; last != ManifestFile {
		t.Fatalf("last entry = %s, want the manifest", last)
	}
	// Act and assert
	for cut := 0; cut < len(raw); cut++ {
		if _, err := readBytes(raw[:cut], DefaultArchiveLimits()); err == nil {
			t.Fatalf("a stream cut at byte %d of %d verified", cut, len(raw))
		}
	}
}

func TestArchiveCountsMustMatchTheManifest(t *testing.T) {
	raw := sampleArchive(t)
	manifest := manifestOf(t, raw)
	manifest.Counts.Records++
	encoded, _ := json.Marshal(manifest)
	if _, err := readBytes(rezip(t, raw, map[string]string{ManifestFile: string(encoded)}), DefaultArchiveLimits()); !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("err = %v, want ErrArchiveInvalid", err)
	}
}

// writeSample writes the sample records with limits and returns the bytes,
// the decompressed size and the error of the first refused write.
func writeSample(limits ArchiveLimits, lines int) ([]byte, int64, error) {
	var buf bytes.Buffer
	writer, err := NewArchiveWriterLimits(&buf, limits)
	if err != nil {
		return nil, 0, err
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := 0; i < lines; i++ {
		entry := NoteEntry(domain.Note{ID: "n" + strings.Repeat("x", i), ProjectID: "alpha", Title: "t", CreatedAt: at, UpdatedAt: at})
		if err := writer.WriteRecords([]RecordEntry{entry}); err != nil {
			return nil, writer.Bytes(), err
		}
	}
	if err := writer.WriteProjects(nil); err != nil {
		return nil, writer.Bytes(), err
	}
	if _, err := writer.Close(NewManifest("test", "server", []string{"*"}, []string{"note"}, nil, at)); err != nil {
		return nil, writer.Bytes(), err
	}
	return buf.Bytes(), writer.Bytes(), nil
}

func TestArchiveWrittenAtTheLimitReadsBack(t *testing.T) {
	// Arrange: measure the archive with no limits.
	_, size, err := writeSample(ArchiveLimits{}, 5)
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultArchiveLimits()
	limits.MaxTotalBytes, limits.MaxEntryBytes, limits.MaxRecords = size, size, 5
	// Act
	raw, _, err := writeSample(limits, 5)
	// Assert: exactly at the limit it is written and reads back under the
	// same limits; one byte or one record less refuses the write.
	if err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	if bundle, err := readBytes(raw, limits); err != nil || len(bundle.Records) != 5 {
		t.Fatalf("read at the limit: %d records, %v", len(bundle.Records), err)
	}
	tight := limits
	tight.MaxTotalBytes--
	if _, _, err := writeSample(tight, 5); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("one byte over: err = %v", err)
	}
	tight = limits
	tight.MaxRecords = 4
	if _, _, err := writeSample(tight, 5); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("one record over: err = %v", err)
	}
}

func TestArchiveLineLimitMatchesTheReader(t *testing.T) {
	// Arrange: the longest line of the sample, newline included.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	longest, err := MarshalLine(NoteEntry(domain.Note{ID: "n" + strings.Repeat("x", 2), ProjectID: "alpha", Title: "t", CreatedAt: at, UpdatedAt: at}))
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultArchiveLimits()
	limits.MaxLineBytes = len(longest)
	// Act
	raw, _, err := writeSample(limits, 3)
	// Assert
	if err != nil {
		t.Fatalf("write at the line limit: %v", err)
	}
	if _, err := readBytes(raw, limits); err != nil {
		t.Fatalf("read at the line limit: %v", err)
	}
	limits.MaxLineBytes--
	if _, _, err := writeSample(limits, 3); !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("line over the limit: err = %v", err)
	}
}
