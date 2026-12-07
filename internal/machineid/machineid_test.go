package machineid

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	fixedID   = "01jcs6abcdefghjkmnpqrstvwx"
	fixedID2  = "01jcs6zyxwvtsrqpnmkjhgfedc"
	demoHost  = "demo-host"
	tempGlob  = ".machine-*.json"
	testGOOS  = "linux"
	testArchX = "amd64"
)

var fixedNow = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

func testSource(dir string, ids ...string) Source {
	next := 0
	return Source{
		Dir: dir,
		Now: func() time.Time { return fixedNow },
		NewID: func(time.Time) (string, error) {
			id := ids[next%len(ids)]
			next++
			return id, nil
		},
		Hostname: func() (string, error) { return demoHost, nil },
		GOOS:     testGOOS,
		GOARCH:   testArchX,
		sleep:    func(time.Duration) {},
	}
}

var errNoLinks = errors.New("hard links not supported")

func failLink(string, string) error { return errNoLinks }

func TestIDLinkFailureFallsBackToExclusiveCreate(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	source := testSource(dir, fixedID, fixedID2)
	source.link = failLink

	// Act
	first, err := source.ID()
	if err != nil {
		t.Fatalf("first use: %v", err)
	}
	second, err := source.ID()

	// Assert
	if err != nil || first != fixedID || second != fixedID {
		t.Fatalf("ids = %q, %q, %v; want %q twice", first, second, err, fixedID)
	}
	assertNoTempFiles(t, dir)
}

func TestIDLinkFailureConcurrentCreation(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	const workers = 16
	ids := make([]string, workers)
	errs := make([]error, workers)
	var start, done sync.WaitGroup
	start.Add(1)

	// Act
	for i := 0; i < workers; i++ {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			source := New(dir)
			source.link = failLink
			start.Wait()
			ids[i], errs[i] = source.ID()
		}(i)
	}
	start.Done()
	done.Wait()

	// Assert
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("worker %d got %q, worker 0 got %q", i, ids[i], ids[0])
		}
	}
	assertNoTempFiles(t, dir)
}

func TestIDRetriesPartialFileUntilValid(t *testing.T) {
	// Arrange: the file is empty on the first read and complete on the second.
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	source := testSource(dir, fixedID)
	sleeps := 0
	source.sleep = func(time.Duration) {
		sleeps++
		_ = os.WriteFile(path, []byte(`{"id":"`+fixedID2+`"}`), 0o600)
	}

	// Act
	id, err := source.ID()

	// Assert
	if err != nil || id != fixedID2 || sleeps != 1 {
		t.Fatalf("id = %q, err = %v, sleeps = %d; want %q after one retry", id, err, sleeps, fixedID2)
	}
}

func TestIDRetryBounds(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		wantSleeps int
	}{
		{name: "stays empty", content: "", wantSleeps: readAttempts - 1},
		{name: "stays half written", content: `{"id":"01jc`, wantSleeps: readAttempts - 1},
		{name: "bad id is not retried", content: `{"id":"demo"}`, wantSleeps: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("seed: %v", err)
			}
			source := testSource(dir, fixedID)
			sleeps := 0
			source.sleep = func(time.Duration) { sleeps++ }

			// Act
			_, err := source.ID()

			// Assert
			if !errors.Is(err, ErrCorrupt) || sleeps != tc.wantSleeps {
				t.Fatalf("err = %v, sleeps = %d; want ErrCorrupt after %d sleeps", err, sleeps, tc.wantSleeps)
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil || string(raw) != tc.content {
				t.Fatalf("file was changed: %q, %v", raw, readErr)
			}
		})
	}
}

func TestIDFirstAndSecondUse(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "nested", "lv24-brain")
	source := testSource(dir, fixedID, fixedID2)

	// Act
	first, err := source.ID()
	if err != nil {
		t.Fatalf("first use: %v", err)
	}
	second, err := source.ID()
	if err != nil {
		t.Fatalf("second use: %v", err)
	}

	// Assert
	if first != fixedID || second != fixedID {
		t.Fatalf("ids = %q, %q; want %q twice", first, second, fixedID)
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	var content fileContent
	if err := json.Unmarshal(raw, &content); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if content.ID != fixedID || !content.CreatedAt.Equal(fixedNow) {
		t.Fatalf("content = %+v", content)
	}
	assertNoTempFiles(t, dir)
}

func TestIDFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows relies on the inherited profile ACL; mode bits are not enforced")
	}
	// Arrange
	dir := t.TempDir()

	// Act
	if _, err := testSource(dir, fixedID).ID(); err != nil {
		t.Fatalf("id: %v", err)
	}

	// Assert
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != fileMode {
		t.Fatalf("mode = %v, want %v", info.Mode().Perm(), fileMode)
	}
}

func TestIDCorruptFileIsAnError(t *testing.T) {
	cases := []struct {
		name    string
		content string
		reason  string
	}{
		{name: "empty", content: "", reason: "empty"},
		{name: "whitespace", content: " \n", reason: "empty"},
		{name: "invalid json", content: "{", reason: "invalid JSON"},
		{name: "missing id", content: `{"created_at":"2026-12-06T09:00:00Z"}`, reason: "not a lowercase ULID"},
		{name: "uppercase id", content: `{"id":"01JCS6ABCDEFGHJKMNPQRSTVWX"}`, reason: "not a lowercase ULID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("seed: %v", err)
			}

			// Act
			_, err := testSource(dir, fixedID).ID()

			// Assert
			if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), tc.reason) ||
				!strings.Contains(err.Error(), path) {
				t.Fatalf("error = %v, want ErrCorrupt naming %q and the path", err, tc.reason)
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil || string(raw) != tc.content {
				t.Fatalf("corrupt file was changed: %q, %v", raw, readErr)
			}
		})
	}
}

func TestIDIgnoresUnknownFields(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	seed := `{"id":"` + fixedID2 + `","created_at":"2026-01-01T00:00:00Z","future":true}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(seed), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Act
	id, err := testSource(dir, fixedID).ID()

	// Assert
	if err != nil || id != fixedID2 {
		t.Fatalf("id = %q, %v; want %q", id, err, fixedID2)
	}
}

func TestIDUnreadableDirectoryIsAnError(t *testing.T) {
	// Arrange: the config directory path is a regular file.
	parent := t.TempDir()
	blocker := filepath.Join(parent, "lv24-brain")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Act
	_, err := testSource(blocker, fixedID).ID()

	// Assert
	if err == nil || errors.Is(err, ErrCorrupt) {
		t.Fatalf("error = %v, want an I/O error", err)
	}
}

func TestIDRequiresDirectory(t *testing.T) {
	if _, err := testSource("", fixedID).ID(); err == nil {
		t.Fatal("empty directory accepted")
	}
}

func TestIDGeneratorError(t *testing.T) {
	// Arrange
	source := testSource(t.TempDir(), fixedID)
	source.NewID = func(time.Time) (string, error) { return "", errors.New("no entropy") }

	// Act
	_, err := source.ID()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no entropy") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(source.Path()); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("file created after generator error: %v", statErr)
	}
}

func TestIDConcurrentCreation(t *testing.T) {
	// Arrange: every goroutine has its own generator, as separate processes would.
	dir := t.TempDir()
	const workers = 16
	ids := make([]string, workers)
	errs := make([]error, workers)
	var start, done sync.WaitGroup
	start.Add(1)

	// Act
	for i := 0; i < workers; i++ {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			source := New(dir)
			start.Wait()
			ids[i], errs[i] = source.ID()
		}(i)
	}
	start.Done()
	done.Wait()

	// Assert
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("worker %d got %q, worker 0 got %q", i, ids[i], ids[0])
		}
	}
	stored, err := New(dir).ID()
	if err != nil || stored != ids[0] {
		t.Fatalf("stored id = %q, %v; want %q", stored, err, ids[0])
	}
	assertNoTempFiles(t, dir)
}

func TestMachine(t *testing.T) {
	cases := []struct {
		name       string
		configured string
		hostname   func() (string, error)
		wantName   string
		wantErr    string
	}{
		{name: "configured name wins", configured: "  demo  ", wantName: "demo"},
		{name: "host name fallback", configured: "", wantName: demoHost},
		{name: "blank configured falls back", configured: "   ", wantName: demoHost},
		{name: "host name error", hostname: func() (string, error) { return "", errors.New("no host") }, wantErr: "no host"},
		{name: "empty host name", hostname: func() (string, error) { return " ", nil }, wantErr: "machine.name"},
		{name: "control in configured", configured: "demo\x01", wantErr: "machine.name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			source := testSource(t.TempDir(), fixedID)
			if tc.hostname != nil {
				source.Hostname = tc.hostname
			}

			// Act
			machine, err := source.Machine(tc.configured)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			want := domain.Machine{ID: fixedID, Name: tc.wantName, OS: testGOOS, Arch: testArchX}
			if err != nil || machine != want {
				t.Fatalf("machine = %+v, %v; want %+v", machine, err, want)
			}
		})
	}
}

func TestMachineCorruptFile(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), nil, 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Act
	_, err := testSource(dir, fixedID).Machine("demo")

	// Assert
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("error = %v, want ErrCorrupt", err)
	}
}

func TestNewUsesRuntime(t *testing.T) {
	source := New("x")
	if source.GOOS != runtime.GOOS || source.GOARCH != runtime.GOARCH || source.Dir != "x" {
		t.Fatalf("source = %+v", source)
	}
}

func TestDefaultDir(t *testing.T) {
	// Arrange: point the home directory at a temp dir so nothing real is read.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// Act
	dir, err := DefaultDir()

	// Assert
	if err != nil {
		t.Fatalf("default dir: %v", err)
	}
	if want := filepath.Join(home, ".config", "lv24-brain"); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, tempGlob))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
}
