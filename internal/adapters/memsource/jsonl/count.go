package jsonl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories scans every candidate file from its start, independently of
// Read's batches and checkpoints. The last line of an id decides its state:
// Live counts the ids whose last line is a memory, Deleted those whose last
// line is a tombstone. Every non-blank line Read rejects (bad JSON, missing
// fields, bad encoding or id, overlong) is added to Live and Skipped. A file
// that Read skips whole (over MaxFileBytes, or a symlink or non-regular file
// in a configured directory) returns a *ports.UnreadPartError: its memories
// were never imported, so no count can match. The count does not touch
// Read's Stats.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	listing, err := s.scanFiles()
	if err != nil {
		return ports.SourceCount{}, err
	}
	if len(listing.unread) > 0 {
		return ports.SourceCount{}, &ports.UnreadPartError{Part: listing.unread[0]}
	}
	files := listing.files
	state := map[string]bool{}
	skipped := 0
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return ports.SourceCount{}, err
		}
		if err := countFile(ctx, path, state, &skipped); err != nil {
			return ports.SourceCount{}, err
		}
	}
	count := ports.SourceCount{Skipped: skipped, SkipsCounted: true}
	for _, live := range state {
		if live {
			count.Live++
		} else {
			count.Deleted++
		}
	}
	count.Live += skipped
	return count, nil
}

func countFile(ctx context.Context, path string, state map[string]bool, skipped *int) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil // a configured file that does not exist holds no memory
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
		return &ports.UnreadPartError{Part: filepath.Base(path)}
	}
	file, same, err := openSame(path, info)
	if err != nil {
		return fmt.Errorf("memory-jsonl count: open %q: %w", filepath.Base(path), err)
	}
	if !same {
		return fmt.Errorf("memory-jsonl count: %q was replaced while it was counted; retry", filepath.Base(path))
	}
	defer func() { _ = file.Close() }()
	return eachLine(ctx, file, info.Size(), CollectionName(path), func(parsed parsedLine) {
		switch parsed.outcome {
		case outcomeItem:
			state[parsed.item.Ref.ExternalID] = true
		case outcomeTombstone:
			state[parsed.item.Ref.ExternalID] = false
		default:
			*skipped++
		}
	})
}

// Fingerprint hashes the candidate files under their base names, in path
// order for equal names (see
// ports.SourceFingerprinter).
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	listing, err := s.scanFiles()
	if err != nil {
		return "", err
	}
	files := listing.files
	entries := make([]memutil.StoreFile, 0, len(files))
	for _, path := range files {
		entries = append(entries, memutil.StoreFile{Name: filepath.Base(path), Path: path})
	}
	return memutil.HashFiles(ctx, entries)
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
