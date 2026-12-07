package dataset

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ErrIntegrity is returned by Inspect when the dataset does not match its
// manifest. The result still carries every finding.
var ErrIntegrity = errors.New("dataset: integrity check failed")

// Inspect finding problems.
const (
	ProblemMissing   = "missing"
	ProblemModified  = "modified"
	ProblemCount     = "count_mismatch"
	ProblemLeak      = "group_leak"
	ProblemPath      = "bad_path"
	ProblemNotListed = "not_listed"
	ProblemExtra     = "unlisted_file"
)

// Bounds of Inspect.
const (
	DefaultInspectSamples = 3
	MaxInspectSamples     = 20
	// MaxInspectLineBytes caps one line Inspect parses or samples; a longer
	// line is counted, not read whole.
	MaxInspectLineBytes = 1 << 20
)

// InspectOptions configure Inspect.
type InspectOptions struct {
	// Samples is how many example lines to return; zero is
	// DefaultInspectSamples, the maximum MaxInspectSamples.
	Samples int
}

// Finding is one integrity problem of a dataset.
type Finding struct {
	Path    string `json:"path"`
	Problem string `json:"problem"`
	Detail  string `json:"detail,omitempty"`
}

// InspectResult summarises a produced dataset: the manifest as written, the
// line counts measured in the data files, a few sample lines, and every
// integrity finding.
type InspectResult struct {
	Manifest   Manifest `json:"manifest"`
	Train      int      `json:"train"`
	Validation int      `json:"validation"`
	Rejected   int      `json:"rejected"`
	// LongLines counts lines longer than MaxInspectLineBytes: counted, not
	// sampled and not checked for group leaks.
	LongLines int               `json:"longLines"`
	Samples   []json.RawMessage `json:"samples"`
	Findings  []Finding         `json:"findings"`
}

// OK reports whether the dataset matches its manifest.
func (r InspectResult) OK() bool { return len(r.Findings) == 0 }

// Inspect re-reads a dataset. It checks that the manifest lists the expected
// files, verifies the size and sha256 of every listed file, reports files
// under data/ the manifest does not list (when the Reader is a Lister),
// compares the line counts with the manifest counts, checks (for the chat
// format, whose lines carry the group hash) that no group is in both splits,
// and returns up to opts.Samples lines from files that passed their hash.
// Any finding makes the error wrap ErrIntegrity; the result is returned
// either way.
func Inspect(ctx context.Context, in Reader, opts InspectOptions) (InspectResult, error) {
	m, err := readManifest(in)
	if err != nil {
		return InspectResult{}, err
	}
	res := InspectResult{Manifest: m, Samples: []json.RawMessage{}, Findings: []Finding{}}
	res.Findings = append(res.Findings, checkFileSet(m)...)
	failed := map[string]bool{}
	for _, f := range m.Files {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		found := verifyFile(in, f)
		if len(found) > 0 {
			failed[f.Path] = true
		}
		res.Findings = append(res.Findings, found...)
	}
	res.Findings = append(res.Findings, extraFiles(in, m)...)
	limit := samplesLimit(opts.Samples)
	trainGroups := map[string]bool{}
	res.Train = scanSplit(in, PathTrain, m.OutputFormat, limitFor(failed, PathTrain, limit), &res, trainGroups, nil)
	res.Validation = scanSplit(in, PathValidation, m.OutputFormat, limitFor(failed, PathValidation, limit), &res, nil, trainGroups)
	res.Findings = appendCount(res.Findings, PathTrain, res.Train, m.Counts.Train)
	res.Findings = appendCount(res.Findings, PathValidation, res.Validation, m.Counts.Validation)
	if m.KeepRejected {
		res.Rejected = scanSplit(in, PathRejected, "", 0, &res, nil, nil)
		res.Findings = appendCount(res.Findings, PathRejected, res.Rejected, m.Counts.Rejected)
	}
	if !res.OK() {
		return res, fmt.Errorf("%w: %d finding(s)", ErrIntegrity, len(res.Findings))
	}
	return res, nil
}

func limitFor(failed map[string]bool, name string, limit int) int {
	if failed[name] {
		return 0
	}
	return limit
}

func appendCount(findings []Finding, name string, got, want int) []Finding {
	if got == want {
		return findings
	}
	return append(findings, Finding{Path: name, Problem: ProblemCount,
		Detail: fmt.Sprintf("%d lines, manifest says %d", got, want)})
}

func readManifest(in Reader) (Manifest, error) {
	f, err := in.Open(PathManifest)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: open %s: %w", ErrIntegrity, PathManifest, err)
	}
	defer f.Close()
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(f, 64<<20)).Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: read %s: %w", ErrIntegrity, PathManifest, err)
	}
	if m.Format != ManifestFormat {
		return Manifest{}, fmt.Errorf("%w: %s is not a %s manifest", ErrIntegrity, PathManifest, ManifestFormat)
	}
	if m.FormatVersion > ManifestVersion {
		return Manifest{}, fmt.Errorf("%w: manifest version %d is newer than %d", domain.ErrUnsupported, m.FormatVersion, ManifestVersion)
	}
	return m, nil
}

// checkFileSet requires the files every build writes to be listed.
func checkFileSet(m Manifest) []Finding {
	want := []string{PathTrain, PathValidation, PathScrubReport, PathCard}
	if m.KeepRejected {
		want = append(want, PathRejected)
	}
	listed := map[string]bool{}
	for _, f := range m.Files {
		listed[f.Path] = true
	}
	var out []Finding
	for _, p := range want {
		if !listed[p] {
			out = append(out, Finding{Path: p, Problem: ProblemNotListed, Detail: "the manifest does not list this file"})
		}
	}
	return out
}

// extraFiles reports files under data/ that the manifest does not list.
func extraFiles(in Reader, m Manifest) []Finding {
	lister, ok := in.(Lister)
	if !ok {
		return nil
	}
	names, err := lister.List("data")
	if err != nil {
		return []Finding{{Path: "data", Problem: ProblemMissing, Detail: "cannot list"}}
	}
	listed := map[string]bool{}
	for _, f := range m.Files {
		listed[f.Path] = true
	}
	slices.Sort(names)
	var out []Finding
	for _, name := range names {
		if !listed[name] {
			out = append(out, Finding{Path: name, Problem: ProblemExtra})
		}
	}
	return out
}

// safePath rejects manifest paths that leave the dataset root.
func safePath(p string) bool {
	if p == "" || path.IsAbs(p) || strings.Contains(p, "\\") || strings.Contains(p, ":") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != ".." && !strings.HasPrefix(clean, "../")
}

func verifyFile(in Reader, want FileEntry) []Finding {
	if !safePath(want.Path) {
		return []Finding{{Path: want.Path, Problem: ProblemPath}}
	}
	f, err := in.Open(want.Path)
	if err != nil {
		return []Finding{{Path: want.Path, Problem: ProblemMissing}}
	}
	defer f.Close()
	got, err := hashReader(f, want.Path)
	if err != nil {
		return []Finding{{Path: want.Path, Problem: ProblemMissing, Detail: "unreadable"}}
	}
	if got.SHA256 != want.SHA256 || got.Bytes != want.Bytes {
		return []Finding{{Path: want.Path, Problem: ProblemModified,
			Detail: fmt.Sprintf("changed after the build (%d bytes, manifest says %d)", got.Bytes, want.Bytes)}}
	}
	return nil
}

func samplesLimit(n int) int {
	switch {
	case n <= 0:
		return DefaultInspectSamples
	case n > MaxInspectSamples:
		return MaxInspectSamples
	default:
		return n
	}
}

// readLine reads one line, keeping at most MaxInspectLineBytes of it; long
// reports whether the rest was skipped.
func readLine(r *bufio.Reader) (line []byte, long bool, err error) {
	for {
		chunk, readErr := r.ReadSlice('\n')
		if len(line)+len(chunk) <= MaxInspectLineBytes {
			line = append(line, chunk...)
		} else {
			long = true
		}
		if readErr == bufio.ErrBufferFull {
			continue
		}
		return line, long, readErr
	}
}

// scanSplit counts the lines of one data file, appends sample lines while
// fewer than limit are held, records the group hashes of chat lines in
// record, and reports a group already present in other. A missing file
// counts zero lines (verifyFile reports it).
func scanSplit(in Reader, name string, format domain.DatasetFormat, limit int, res *InspectResult, record, other map[string]bool) int {
	f, err := in.Open(name)
	if err != nil {
		return 0
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	lines, leaked, long := 0, 0, 0
	for {
		line, tooLong, err := readLine(r)
		if len(strings.TrimSpace(string(line))) > 0 || tooLong {
			lines++
			switch {
			case tooLong:
				long++
			default:
				if len(res.Samples) < limit {
					res.Samples = append(res.Samples, jsonRaw(line))
				}
				if format == domain.DatasetFormatChat {
					group := chatGroup(line)
					if record != nil {
						record[group] = true
					}
					if other != nil && group != "" && other[group] {
						leaked++
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	res.LongLines += long
	if leaked > 0 {
		res.Findings = append(res.Findings, Finding{Path: name, Problem: ProblemLeak,
			Detail: fmt.Sprintf("%d line(s) share a group with %s", leaked, PathTrain)})
	}
	return lines
}

func chatGroup(line []byte) string {
	var v struct {
		Meta map[string]string `json:"meta"`
	}
	if err := json.Unmarshal(line, &v); err != nil {
		return ""
	}
	return v.Meta["group"]
}
