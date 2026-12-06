package claudememory_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/claudememory"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestConformance(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedDir), memtest.Capabilities{
		Updates:  true,
		Unmapped: []memtest.Field{memtest.FieldAuthor, memtest.FieldURL},
	})
}

func connection(dir string) domain.Connection {
	return domain.Connection{ID: "cm", Provider: claudememory.Name, Projects: []string{"demo"}, Settings: map[string]string{"paths": dir}}
}

func open(t *testing.T, conn domain.Connection) ports.Source {
	t.Helper()
	src, err := claudememory.NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func rfc(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// render writes a memory file the way harnesses do: frontmatter, a blank
// line, the body.
func render(t *testing.T, m memtest.Memory) []byte {
	t.Helper()
	meta := map[string]any{}
	if m.Title != "" {
		meta["name"], meta["description"] = m.Title, m.Title
	}
	if len(m.Labels) > 0 {
		// The first label travels as metadata.type, the rest as tags.
		meta["metadata"] = map[string]string{"type": m.Labels[0]}
		if len(m.Labels) > 1 {
			meta["tags"] = m.Labels[1:]
		}
	}
	if !m.CreatedAt.IsZero() {
		meta["created_at"], meta["updated_at"] = rfc(m.CreatedAt), rfc(m.UpdatedAt)
	}
	header, err := yaml.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	return []byte("---\n" + string(header) + "---\n\n" + m.Text)
}

// escapeName writes an id as a file stem: bytes outside [A-Za-z0-9._-]
// become %XX, which the source decodes.
func escapeName(id string) string {
	var out strings.Builder
	for _, b := range []byte(id) {
		keep := b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '_' || b == '-'
		if keep {
			out.WriteByte(b)
		} else {
			fmt.Fprintf(&out, "%%%02X", b)
		}
	}
	return out.String()
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedDir writes MEMORY.md and one file per memory.
func seedDir(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "memory")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, claudememory.IndexFile), []byte("# Memory index\n\n- [[plain-en]]\n"))
	files := map[string]string{}
	put := func(m memtest.Memory) {
		name, ok := files[m.ID]
		if !ok {
			name = escapeName(m.ID) + ".md"
			files[m.ID] = name
		}
		if m.Deleted {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			return
		}
		writeFile(t, filepath.Join(dir, name), render(t, m))
	}
	for _, m := range memories {
		put(m)
	}
	conn := connection(dir)
	return memtest.Handle{
		Source: open(t, conn), Connection: conn,
		Reopen: func(t *testing.T) ports.Source { return open(t, conn) },
		Apply: func(t *testing.T, changes []memtest.Memory) {
			for _, m := range changes {
				put(m)
			}
		},
		ExternalID: func(m memtest.Memory) string {
			// The id is the decoded file stem, never the frontmatter name.
			return claudememory.Name + ":" + claudememory.CollectionName(dir) + ":" + m.ID
		},
		StoreDir: dir,
	}
}

func TestUnknownLayout(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "readme.md"), []byte("# Just a readme\n\nNo frontmatter here.\n"))
	conn := connection(dir)

	// Act / Assert
	memtest.UnknownLayout(t, open(t, conn), conn, dir, "MEMORY.md", "frontmatter")
}

func TestFileRules(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "MEMORY.md"), []byte("- [[a]]\n"))
	writeFile(t, filepath.Join(dir, "plain.md"), []byte("No frontmatter, still a memory.\r\nSecond line.\r\n"))
	writeFile(t, filepath.Join(dir, "typed.md"), []byte("---\nname: user-role\ndescription: The user is a maintainer\nmetadata:\n  type: user\n---\n\nSee [[project-x]].\n"))
	writeFile(t, filepath.Join(dir, "bad-name.md"), []byte("---\nname: \"a\\tb\"\n---\n\nThe name has a tab, the stem is used.\n"))
	writeFile(t, filepath.Join(dir, "nul.md"), []byte("---\nname: n\n---\n\nbad\x00byte\n"))
	writeFile(t, filepath.Join(dir, "broken.md"), []byte("---\nname: [unclosed\n---\n\nbody\n"))
	writeFile(t, filepath.Join(dir, "empty.md"), []byte("---\nname: empty\n---\n\n   \n"))
	writeFile(t, filepath.Join(dir, "big.md"), []byte(strings.Repeat("x", claudememory.MaxFileBytes+1)))
	writeFile(t, filepath.Join(dir, "notes.txt"), []byte("not markdown"))
	if err := os.Mkdir(filepath.Join(dir, "sub.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	conn := connection(dir)
	conn.Projects = nil
	src, err := claudememory.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	items, checkpoints := memtest.Drain(t, src, conn, nil, 2)
	again, _ := memtest.Drain(t, src, conn, checkpoints, 2)

	// Assert
	got := map[string]domain.Item{}
	for _, item := range items {
		got[strings.TrimPrefix(item.Ref.ExternalID, claudememory.Name+":"+claudememory.CollectionName(dir)+":")] = item
	}
	if len(got) != 3 || len(again) != 0 {
		t.Fatalf("ids = %v, second run %d items", keys(got), len(again))
	}
	if plain := got["plain"]; plain.Body != "No frontmatter, still a memory.\nSecond line.\n" || plain.Title != "No frontmatter, still a memory." {
		t.Fatalf("plain = %+v", plain)
	}
	if typed := got["typed"]; typed.Title != "The user is a maintainer" || strings.Join(typed.Labels, ",") != "user" || typed.Body != "See [[project-x]].\n" {
		t.Fatalf("typed = %+v", typed)
	}
	if _, ok := got["bad-name"]; !ok {
		t.Fatal("bad-name missing")
	}
	stats := src.Stats()
	if stats.BadEncoding != 1 || stats.BadFrontmatter != 1 || stats.EmptyBody != 1 || stats.TooLarge != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func keys(m map[string]domain.Item) []string {
	var out []string
	for key := range m {
		out = append(out, key)
	}
	return out
}

func TestSymlinksAndLimits(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "MEMORY.md"), nil)
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeFile(t, outside, []byte("---\nname: outside\n---\n\nOutside the memory folder.\n"))
	linked := os.Symlink(outside, filepath.Join(dir, "link.md")) == nil
	link := filepath.Join(t.TempDir(), "dir-link")
	dirLinked := os.Symlink(dir, link) == nil
	conn := connection(dir)

	// Act
	items, _ := memtest.Drain(t, open(t, conn), conn, nil, 10)

	// Assert
	if len(items) != 0 {
		t.Fatalf("a symlinked file was read: %d items", len(items))
	}
	if dirLinked {
		if _, err := claudememory.NewSource(connection(link), nil); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("symlinked directory: err = %v", err)
		}
	}
	if !linked && !dirLinked {
		t.Log("symbolic links are not available here; only the empty read was checked")
	}
	for index := range claudememory.MaxFilesPerDir + 1 {
		writeFile(t, filepath.Join(dir, fmt.Sprintf("f%04d.md", index)), []byte("x"))
	}
	if err := open(t, conn).Check(context.Background()); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("Check over the file cap: %v", err)
	}
}

func TestSettingsValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.md")
	writeFile(t, file, []byte("x"))
	for name, settings := range map[string]map[string]string{
		"missing":  {},
		"relative": {"paths": "memory"},
		"file":     {"paths": file},
		"unknown":  {"paths": t.TempDir(), "model": "m"},
	} {
		conn := domain.Connection{ID: "cm", Provider: claudememory.Name, Settings: settings}
		if _, err := claudememory.NewSource(conn, nil); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want validation error", name, err)
		}
	}
}

func TestIDIsTheFileStem(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "MEMORY.md"), []byte("- [[one]]\n"))
	writeFile(t, filepath.Join(dir, "one.md"), []byte("---\nname: shared\n---\n\nFirst memory.\n"))
	writeFile(t, filepath.Join(dir, "two.md"), []byte("---\nname: shared\n---\n\nSecond memory.\n"))
	writeFile(t, filepath.Join(dir, "a-b.md"), []byte("One spelling.\n"))
	writeFile(t, filepath.Join(dir, "a%2Db.md"), []byte("The other spelling of the same id.\n"))
	conn := connection(dir)
	src := open(t, conn).(*claudememory.Source)
	prefix := claudememory.Name + ":" + claudememory.CollectionName(dir) + ":"
	items, checkpoints := memtest.Drain(t, src, conn, nil, 10)
	later := time.Now().Add(time.Minute)
	writeFile(t, filepath.Join(dir, "one.md"), []byte("---\nname: renamed label\n---\n\nFirst memory.\n"))
	if err := os.Chtimes(filepath.Join(dir, "one.md"), later, later); err != nil {
		t.Fatal(err)
	}

	// Act
	renamed, _ := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)

	// Assert
	if len(items) != 2 || items[0].Ref.ExternalID == items[1].Ref.ExternalID {
		t.Fatalf("two files with one name gave %d items: %+v", len(items), items)
	}
	if stats := src.Stats(); stats.BadID != 2 {
		t.Fatalf("colliding spellings: stats = %+v, want 2 bad ids", stats)
	}
	if len(renamed) != 1 || renamed[0].Ref.ExternalID != prefix+"one" || renamed[0].Title != "renamed label" {
		t.Fatalf("after renaming name: %+v", renamed)
	}
}
