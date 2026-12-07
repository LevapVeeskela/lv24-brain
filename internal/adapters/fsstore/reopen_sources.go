package fsstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Read-only views of the merge and consolidation manifests that reopen and
// restore need: which records a consolidation archived, and which records a
// merge rollback would bring back.

var (
	_ ports.ConsolidationArchiveLister = (*Store)(nil)
	_ ports.MergeManifestReader        = (*Store)(nil)
	_ ports.RecordLocator              = (*Store)(nil)
)

// ArchivedRecords maps every record of projectID that an applied consolidation
// run archived to its manifest reference. Rolled back manifests are left out:
// their records were restored. A manifest that cannot be read or parsed is an
// error naming its data-directory reference: skipping it would make its
// archived records look like ordinary trash.
func (s *Store) ArchivedRecords(ctx context.Context, projectID string) (map[string]string, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	paths, err := filepath.Glob(filepath.Join(s.root, backupsDir, "consolidate-*", "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("fsstore: list consolidation manifests: %w", err)
	}
	sort.Strings(paths)
	archived := map[string]string{}
	for _, path := range paths {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			var pathErr *os.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err // the reference below names the file
			}
			return nil, fmt.Errorf("fsstore: consolidation manifest %s cannot be read: %w", s.manifestRef(path), err)
		}
		var manifest ports.ConsolidationManifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, fmt.Errorf("fsstore: consolidation manifest %s cannot be parsed: %w", s.manifestRef(path), err)
		}
		if manifest.Status == ports.ConsolidationRolledBack {
			continue
		}
		for _, op := range manifest.Ops {
			if op.Kind != "archive" || op.ProjectID != projectID || len(op.IDs) != 1 {
				continue
			}
			archived[op.IDs[0]] = s.manifestRef(path)
		}
	}
	return archived, nil
}

// MergeManifestRecords reads one merge manifest without writing.
func (s *Store) MergeManifestRecords(ctx context.Context, manifestRef string) (ports.MergeManifestSummary, error) {
	if err := contextError(ctx); err != nil {
		return ports.MergeManifestSummary{}, err
	}
	path, err := s.resolveMergeManifest(manifestRef)
	if err != nil {
		return ports.MergeManifestSummary{}, err
	}
	manifest, err := readMergeManifest(path)
	if err != nil {
		return ports.MergeManifestSummary{}, err
	}
	return ports.MergeManifestSummary{
		Manifest: s.manifestRef(path), ProjectID: manifest.ProjectID, Kind: manifest.Kind,
		Survivor: manifest.Survivor, Duplicates: append([]string(nil), manifest.Duplicates...),
		RolledBack: manifest.Status == mergeManifestRollback,
	}, nil
}

// RecordLive reads one record by kind and id without listing the project. A
// globally unique id names its file: <id>.md for decisions and attempts, and
// for a note the daily file of the id's UTC date (the neighbouring days are
// read too, so a creation time just past midnight is still found). A daily
// file is parsed only when it contains the id at all. A legacy or hand-pinned
// id has no naming rule, so only then is the kind's directory scanned.
func (s *Store) RecordLive(ctx context.Context, projectID, kind, id string) (bool, error) {
	if err := contextError(ctx); err != nil {
		return false, err
	}
	kindDir, err := recordKindDir(kind)
	if err != nil {
		return false, err
	}
	liveDir, err := s.recordDir(ctx, projectID, kindDir)
	if err != nil {
		return false, err
	}
	if !domain.IsRecordID(kind, id) {
		return scanLiveRecord(liveDir, kind, id)
	}
	if kind == ports.RecordNote {
		return noteLiveByDate(liveDir, id)
	}
	recordID, _, err := readRecordHeader(kind, filepath.Join(liveDir, id+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("fsstore: read %s %s: %w", kind, id, err)
	}
	return recordID == id, nil
}

// noteLiveByDate looks for note id in the daily files around its id date.
func noteLiveByDate(liveDir, id string) (bool, error) {
	prefix := ports.RecordNote + "-"
	day, err := time.Parse("2006-01-02", id[len(prefix):len(prefix)+len("2006-01-02")])
	if err != nil {
		return false, fmt.Errorf("fsstore: note id %s has no date: %w", id, err)
	}
	for _, offset := range []int{0, -1, 1} {
		path := filepath.Join(liveDir, day.AddDate(0, 0, offset).Format("2006-01-02")+".md")
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("fsstore: read notes of %s: %w", filepath.Base(path), err)
		}
		if !bytes.Contains(raw, []byte(id)) {
			continue
		}
		_, notes, err := readNotesFile(path)
		if err != nil {
			return false, fmt.Errorf("fsstore: read notes of %s: %w", filepath.Base(path), err)
		}
		for _, note := range notes {
			if note.ID == id {
				return true, nil
			}
		}
	}
	return false, nil
}

// scanLiveRecord finds a record without a naming rule by reading its kind's
// directory.
func scanLiveRecord(liveDir, kind, id string) (bool, error) {
	var err error
	if kind == ports.RecordNote {
		_, err = findNoteFile(liveDir, id)
	} else {
		_, err = findRecordPath(liveDir, kind, id)
	}
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
