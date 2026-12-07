package jsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// fileDims is the cached outcome of one file's vector scan: the dimensions of
// its usable vectors, valid while the file keeps its size and modification
// time.
type fileDims struct {
	size    int64
	modTime time.Time
	dims    map[int]struct{}
}

// vectorScan collects what one pass over the candidate files found.
type vectorScan struct {
	dims  map[int]struct{}
	found map[string][]float32
}

// VectorSpace reports the configured model and metric with the dimension of
// the vectors in the files. It returns the zero space and a nil error when no
// model is configured, when no line carries a usable vector, or when vectors
// of different dimensions are found. Unchanged files are not scanned again: the
// dimensions of each file are cached by size and modification time. An error
// means a file could not be read or ctx ended.
func (s *Source) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	if s.space.IsZero() {
		return domain.VectorSpace{}, nil
	}
	scan, err := s.scanVectors(ctx, nil)
	if err != nil {
		return domain.VectorSpace{}, err
	}
	return s.spaceFor(scan.dims), nil
}

// spaceFor is the configured space with the one dimension found, or the zero
// space.
func (s *Source) spaceFor(dims map[int]struct{}) domain.VectorSpace {
	if len(dims) != 1 {
		return domain.VectorSpace{}
	}
	space := s.space
	for dim := range dims {
		space.Dim = dim
	}
	if space.Validate() != nil {
		return domain.VectorSpace{}
	}
	return space
}

// Vectors returns the stored vectors of the given external ids. The last line
// of an id wins; a tombstone removes its vector. Ids without a usable vector,
// and ids of lines Read refuses, are absent. Each file is read once per call;
// the space is derived from the same pass. With the zero space it returns
// nothing: such a source is never asked (ports.VectorSource).
func (s *Source) Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error) {
	if len(externalIDs) > ports.MaxVectorBatch {
		return nil, domain.NewValidationError("memory-jsonl.vectors", fmt.Sprintf("at most %d ids per call", ports.MaxVectorBatch))
	}
	if s.space.IsZero() || len(externalIDs) == 0 {
		return nil, nil
	}
	wanted := make(map[string]struct{}, len(externalIDs))
	for _, id := range externalIDs {
		wanted[id] = struct{}{}
	}
	scan, err := s.scanVectors(ctx, wanted)
	if err != nil {
		return nil, err
	}
	space := s.spaceFor(scan.dims)
	if space.IsZero() {
		return nil, nil
	}
	out := make([]domain.ForeignVector, 0, len(scan.found))
	for _, id := range externalIDs {
		values, ok := scan.found[id]
		if !ok {
			continue
		}
		delete(scan.found, id)
		vector := domain.ForeignVector{ExternalID: id, Values: values}
		if vector.Validate(space) == nil {
			out = append(out, vector)
		}
	}
	return out, nil
}

// scanVectors visits every candidate file once. Without wanted ids a file
// whose cached dimensions are still valid is not read.
func (s *Source) scanVectors(ctx context.Context, wanted map[string]struct{}) (vectorScan, error) {
	files, err := s.listFiles()
	if err != nil {
		return vectorScan{}, err
	}
	scan := vectorScan{dims: map[int]struct{}{}, found: map[string][]float32{}}
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return vectorScan{}, err
		}
		if err := s.scanVectorFile(ctx, path, wanted, &scan); err != nil {
			return vectorScan{}, err
		}
	}
	return scan, nil
}

// scanVectorFile adds one file's dimensions (and wanted vectors) to scan. It
// skips the files Read skips.
func (s *Source) scanVectorFile(ctx context.Context, path string, wanted map[string]struct{}, scan *vectorScan) error {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
		return nil
	}
	if cached, ok := s.cachedDims(path, info); ok && wanted == nil {
		mergeDims(scan.dims, cached)
		return nil
	}
	file, same, err := openSame(path, info)
	if err != nil {
		return fmt.Errorf("memory-jsonl vectors: open %q: %w", path, err)
	}
	if !same {
		return nil
	}
	defer func() { _ = file.Close() }()
	dims := map[int]struct{}{}
	err = eachParsedLine(ctx, file, info.Size(), CollectionName(path), func(parsed parsedLine) {
		values, usable := decodeVector(parsed.vector)
		if usable {
			dims[len(values)] = struct{}{}
		}
		id := parsed.item.Ref.ExternalID
		if _, ok := wanted[id]; !ok {
			return
		}
		delete(scan.found, id)
		if parsed.outcome == outcomeItem && usable {
			scan.found[id] = values
		}
	})
	if err != nil {
		return fmt.Errorf("memory-jsonl vectors: %q: %w", path, err)
	}
	s.storeDims(path, info, dims)
	mergeDims(scan.dims, dims)
	return nil
}

func (s *Source) cachedDims(path string, info os.FileInfo) (map[int]struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cached, ok := s.dims[path]
	if !ok || cached.size != info.Size() || !cached.modTime.Equal(info.ModTime()) {
		return nil, false
	}
	return cached.dims, true
}

func (s *Source) storeDims(path string, info os.FileInfo, dims map[int]struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dims[path] = fileDims{size: info.Size(), modTime: info.ModTime(), dims: dims}
	s.vectorScans++
}

func mergeDims(into, from map[int]struct{}) {
	for dim := range from {
		into[dim] = struct{}{}
	}
}

// eachParsedLine calls fn for every item and tombstone line of an open file
// read from its start up to size, with the line rules of Read: the BOM at
// offset 0 is dropped, a final line without a line break counts only when it
// is a complete JSON object, and parseLine decides (UTF-8, required fields,
// external id). Statistics are not counted: Read owns them.
func eachParsedLine(ctx context.Context, file *os.File, size int64, collection string, fn func(parsedLine)) error {
	return eachLine(ctx, file, size, collection, func(parsed parsedLine) {
		if parsed.outcome == outcomeItem || parsed.outcome == outcomeTombstone {
			fn(parsed)
		}
	})
}

// eachLine is eachParsedLine for every non-blank line, rejected ones
// included.
func eachLine(ctx context.Context, file *os.File, size int64, collection string, fn func(parsedLine)) error {
	reader := newLineReader(io.LimitReader(file, size), MaxLineBytes)
	var offset int64
	for lines := 0; ; lines++ {
		if lines%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		line, err := reader.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if offset == 0 {
			line.data = bytes.TrimPrefix(line.data, utf8BOM)
		}
		if !line.terminated && !completeObject(line.data) {
			return nil
		}
		offset += line.consumed
		if parsed := parseLine(line, collection); parsed.outcome != outcomeBlank {
			fn(parsed)
		}
	}
}

// decodeVector reads a JSON array of finite numbers that fit float32 and
// whose length is 1..MaxVectorDim.
func decodeVector(raw json.RawMessage) ([]float32, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var values []float64
	if json.Unmarshal(raw, &values) != nil || len(values) == 0 || len(values) > domain.MaxVectorDim {
		return nil, false
	}
	out := make([]float32, len(values))
	for index, value := range values {
		out[index] = float32(value)
	}
	if (domain.ForeignVector{ExternalID: "x", Values: out}).Validate(domain.VectorSpace{Dim: len(out)}) != nil {
		return nil, false
	}
	return out, true
}
