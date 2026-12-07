package claudememory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// CountMemories lists every directory and parses every candidate file with
// Read's rules, independently of Read's checkpoints. Live counts the
// memory files, one memory each; Skipped those Read skips (a symlink or
// other non-regular file, too large, unreadable, bad encoding or
// frontmatter, empty body, bad or ambiguous id). The store marks no deletes:
// a removed file is simply gone. The count does not touch Read's Stats.
func (s *Source) CountMemories(ctx context.Context) (ports.SourceCount, error) {
	count := ports.SourceCount{SkipsCounted: true}
	for _, dir := range s.dirs {
		listing, err := s.scanDir(ctx, dir)
		if err != nil {
			return ports.SourceCount{}, err
		}
		count.Live += listing.unreadable
		count.Skipped += listing.unreadable
		collection := CollectionName(dir)
		for _, file := range listing.files {
			if err := ctx.Err(); err != nil {
				return ports.SourceCount{}, err
			}
			count.Live++
			if _, reason := s.parseMemory(dir, collection, file); reason != skipNone {
				count.Skipped++
			}
		}
	}
	return count, nil
}

// Fingerprint hashes every regular Markdown file of the directories, the
// index file included, under "<directory base name>/<file name>" (see
// ports.SourceFingerprinter).
func (s *Source) Fingerprint(ctx context.Context) (string, error) {
	var files []memutil.StoreFile
	for _, dir := range s.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "", fmt.Errorf("claude-memory fingerprint: directory %q is not readable", filepath.Base(dir))
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(entry.Name()), ".md") {
				continue
			}
			files = append(files, memutil.StoreFile{
				Name: filepath.Base(dir) + "/" + entry.Name(),
				Path: filepath.Join(dir, entry.Name()),
			})
		}
	}
	return memutil.HashFiles(ctx, files)
}

var (
	_ ports.SourceCounter       = (*Source)(nil)
	_ ports.SourceFingerprinter = (*Source)(nil)
)
