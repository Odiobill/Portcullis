package backups

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// syscallMkfifo creates a named pipe to represent a non-regular file.
func syscallMkfifo(path string) error {
	return syscall.Mkfifo(path, 0o600)
}

func touchFile(t *testing.T, dir, name string, size int, mod time.Time) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewBrowserRejectsUnsafeConfiguration(t *testing.T) {
	for _, dir := range []string{
		"",
		"relative/path",
		".",
		"bad\ndir",
		"bad\x00dir",
		"  ",
	} {
		if _, err := NewBrowser(dir); err == nil {
			t.Errorf("unsafe backup directory %q accepted", dir)
		}
	}
}

func TestNewBrowserAcceptsAbsoluteDirectory(t *testing.T) {
	if _, err := NewBrowser(t.TempDir()); err != nil {
		t.Fatalf("absolute directory rejected: %v", err)
	}
}

// TestNewBrowserRejectsTraversalSegments pins fail-closed configuration:
// any raw `..` path segment in the configured backup directory is rejected
// before cleaning, so traversal-bearing absolute paths can never be
// silently cleaned to a different host directory.
func TestNewBrowserRejectsTraversalSegments(t *testing.T) {
	for _, dir := range []string{
		"/backups/../etc",
		"/backups/..",
		"/..",
		"/backups/sub/../../etc",
		"/backups/..\x00hidden",
	} {
		b, err := NewBrowser(dir)
		if err == nil {
			t.Errorf("traversal-bearing directory %q accepted (resolved dir %q)", dir, b.dir)
		}
	}
}

func TestListOnlyRegularFilesNewestFirst(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC)
	touchFile(t, dir, "old.dump.gz", 100, base)
	touchFile(t, dir, "new.dump.gz", 300, base.Add(2*time.Hour))
	touchFile(t, dir, "mid.dump.gz", 200, base.Add(1*time.Hour))

	// Non-listable entries: subdirectory, symlink to a file, symlink to a dir.
	if err := os.MkdirAll(filepath.Join(dir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "..", "target-outside.txt")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link-to-file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(dir, "link-to-dir")); err != nil {
		t.Fatal(err)
	}

	b, err := NewBrowser(dir)
	if err != nil {
		t.Fatalf("NewBrowser: %v", err)
	}
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("files = %d (%v), want 3 regular files", len(files), files)
	}
	wantOrder := []string{"new.dump.gz", "mid.dump.gz", "old.dump.gz"}
	for i, want := range wantOrder {
		if files[i].Name != want {
			t.Errorf("files[%d].Name = %q, want %q (newest-first)", i, files[i].Name, want)
		}
	}
	if files[0].Size != 300 {
		t.Errorf("files[0].Size = %d, want 300", files[0].Size)
	}
	if !files[0].ModTime.Equal(base.Add(2 * time.Hour)) {
		t.Errorf("files[0].ModTime = %v, want %v", files[0].ModTime, base.Add(2*time.Hour))
	}
}

func TestListStableOrderOnEqualModTimes(t *testing.T) {
	dir := t.TempDir()
	same := time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC)
	touchFile(t, dir, "b.dump", 1, same)
	touchFile(t, dir, "a.dump", 1, same)
	touchFile(t, dir, "c.dump", 1, same)

	b, _ := NewBrowser(dir)
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := []string{}
	for _, f := range files {
		got = append(got, f.Name)
	}
	if strings.Join(got, ",") != "a.dump,b.dump,c.dump" {
		t.Errorf("tie-break order = %v, want alphabetical", got)
	}
}

func TestListMissingDirectoryFailsClosed(t *testing.T) {
	b, err := NewBrowser(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatalf("NewBrowser: %v", err)
	}
	_, lerr := b.List()
	if !errors.Is(lerr, ErrStoreUnavailable) {
		t.Fatalf("want ErrStoreUnavailable, got %v", lerr)
	}
	if strings.Contains(lerr.Error(), "absent") {
		t.Errorf("error must not expose host paths, got: %s", lerr.Error())
	}
}

func TestListEmptyDirectoryIsEmptyState(t *testing.T) {
	b, _ := NewBrowser(t.TempDir())
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 0 {
		t.Errorf("files = %v, want empty", files)
	}
}

func TestOpenRejectsUnsafeNames(t *testing.T) {
	dir := t.TempDir()
	touchFile(t, dir, "safe.dump", 10, time.Time{})
	b, _ := NewBrowser(dir)

	for _, name := range []string{
		"../secret",
		"..",
		".",
		"a/b",
		"/etc/passwd",
		"./safe.dump",
		"safe.dump/",
		"bad\x00name",
		"bad\nname",
		`quote"name`,
		"semi;colon",
	} {
		f, _, err := b.Open(name)
		if err == nil {
			f.Close()
			t.Errorf("unsafe name %q accepted", name)
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("unsafe name %q: want ErrNotFound, got %v", name, err)
		}
	}
}

func TestOpenRejectsSymlinkDirectoryAndNonRegular(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "..", "outside.txt")
	if err := os.WriteFile(target, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link.dump")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "subdir.dump"), 0o755); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(dir, "fifo.dump")
	if err := syscallMkfifo(fifoPath); err == nil {
		defer os.Remove(fifoPath)
	} else {
		t.Skip("mkfifo unavailable on this platform")
	}

	b, _ := NewBrowser(dir)
	for _, name := range []string{"link.dump", "subdir.dump", "fifo.dump"} {
		f, _, err := b.Open(name)
		if err == nil {
			f.Close()
			t.Errorf("non-regular entry %q downloadable", name)
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("non-regular entry %q: want ErrNotFound, got %v", name, err)
		}
	}
}

func TestOpenMissingFileFailsClosed(t *testing.T) {
	b, _ := NewBrowser(t.TempDir())
	f, _, err := b.Open("absent.dump")
	if err == nil {
		f.Close()
		t.Fatal("missing file must fail closed")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// TestOpenSymlinkSwapAfterValidationCannotEscape is the deterministic
// pre-open replacement seam for the Lstat→Open symlink-swap race: after
// containment validation but before the open, the validated regular entry
// is exchanged for a symlink to an outside secret file. The no-follow open
// must fail closed with ErrNotFound and never yield the secret content.
func TestOpenSymlinkSwapAfterValidationCannotEscape(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "..", "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	touchFile(t, dir, "svc.dump", 5, time.Time{})
	b, _ := NewBrowser(dir)

	b.afterRootOpen = func(rootPath string) {
		if rootPath != dir {
			t.Errorf("root hook called with unexpected dir: %q", rootPath)
			return
		}
		// The attacker swaps the validated regular file for a symlink
		// pointing outside the store just before the open.
		if err := os.Remove(filepath.Join(dir, "svc.dump")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(dir, "svc.dump")); err != nil {
			t.Fatal(err)
		}
	}

	f, _, err := b.Open("svc.dump")
	if err == nil {
		f.Close()
		t.Fatal("a symlink swapped in after validation must not open")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if strings.Contains(err.Error(), "TOP-SECRET") {
		t.Error("error must not leak outside content")
	}
	if strings.Contains(err.Error(), dir) {
		t.Error("error must not expose host paths")
	}
}

func TestOpenSuccessReturnsRegularFileAndMetadata(t *testing.T) {
	dir := t.TempDir()
	content := strings.Repeat("backup-bytes-", 20)
	touchFile(t, dir, "svc.dump.gz", 0, time.Time{})
	if err := os.WriteFile(filepath.Join(dir, "svc.dump.gz"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := NewBrowser(dir)

	f, meta, err := b.Open("svc.dump.gz")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()

	if meta.Name != "svc.dump.gz" {
		t.Errorf("meta.Name = %q", meta.Name)
	}
	if meta.Size != int64(len(content)) {
		t.Errorf("meta.Size = %d, want %d", meta.Size, len(content))
	}
	buf := make([]byte, len(content))
	if _, err := f.Read(buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != content {
		t.Error("opened file does not read the expected content")
	}
}

func TestErrorsAreEnglishAndBounded(t *testing.T) {
	if !strings.Contains(ErrStoreUnavailable.Error(), "not available") {
		t.Errorf("store error not English/bounded: %s", ErrStoreUnavailable.Error())
	}
	if !strings.Contains(ErrNotFound.Error(), "not found") {
		t.Errorf("not-found error not English/bounded: %s", ErrNotFound.Error())
	}
	if !strings.Contains(ErrLimitExceeded.Error(), "limit") {
		t.Errorf("limit error not English/bounded: %s", ErrLimitExceeded.Error())
	}
}

// --- B2: bounded one-level browser over database directories ---

func mkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// writeArtifactAt writes one backup artifact, creating its parent directory.
func writeArtifactAt(t *testing.T, dir, name, content string, mod time.Time) {
	t.Helper()
	mkdirAll(t, dir)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func readAll(t *testing.T, f *os.File) string {
	t.Helper()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestListIncludesDatabaseArtifactsAndLegacyRootFiles pins the exact B1
// one-level layout: /backups/<db>/<date>.dump, weekly-/monthly- tiers, and
// safe legacy root archives, newest first with a stable tie-break.
func TestListIncludesDatabaseArtifactsAndLegacyRootFiles(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 8, 28, 3, 0, 0, 0, time.UTC)
	writeArtifactAt(t, filepath.Join(root, "registry"), "2026-08-28.dump", "reg", base)
	writeArtifactAt(t, filepath.Join(root, "registry"), "weekly-2026-08-24.dump", "reg-w", base.Add(-24*time.Hour))
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "app", base.Add(time.Hour))
	writeArtifactAt(t, filepath.Join(root, "app_db"), "monthly-2026-08-01.dump", "app-m", base.Add(-27*24*time.Hour))
	writeArtifactAt(t, root, "portcullis-legacy.dump.gz", "legacy", base.Add(-48*time.Hour))

	b, _ := NewBrowser(root)
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 5 {
		t.Fatalf("files = %d (%v), want 5", len(files), files)
	}
	want := []struct{ db, name string }{
		{"app_db", "2026-08-28.dump"},
		{"registry", "2026-08-28.dump"},
		{"registry", "weekly-2026-08-24.dump"},
		{"", "portcullis-legacy.dump.gz"},
		{"app_db", "monthly-2026-08-01.dump"},
	}
	for i, w := range want {
		if files[i].Database != w.db || files[i].Name != w.name {
			t.Errorf("files[%d] = %q/%q, want %q/%q", i, files[i].Database, files[i].Name, w.db, w.name)
		}
	}
	if got := files[0].Selection(); got != "app_db/2026-08-28.dump" {
		t.Errorf("database Selection() = %q", got)
	}
	if got := files[3].Selection(); got != "portcullis-legacy.dump.gz" {
		t.Errorf("root Selection() = %q", got)
	}
}

// TestListExcludesHiddenMetadataStagingAndStatusArtifacts pins that root
// metadata, .portcullis, private staging, hidden files, temporary/unfinished
// and status artifacts are never listable.
func TestListExcludesHiddenMetadataStagingAndStatusArtifacts(t *testing.T) {
	root := t.TempDir()
	base := time.Date(2026, 8, 28, 3, 0, 0, 0, time.UTC)
	writeArtifactAt(t, root, "good.dump.gz", "ok", base)

	writeArtifactAt(t, filepath.Join(root, ".portcullis"), "run.lock", "x", base)
	writeArtifactAt(t, filepath.Join(root, ".portcullis"), "attempt-2026-08-28.status", "success", base)
	writeArtifactAt(t, filepath.Join(root, ".portcullis", "staging"), "app_db-2026-08-28-1.dump", "stage", base)

	writeArtifactAt(t, root, ".hidden.dump.gz", "hidden", base)
	writeArtifactAt(t, root, "attempt-2026-08-28.status", "success", base)
	writeArtifactAt(t, root, "run.lock", "lock", base)
	writeArtifactAt(t, root, "scheduler.lock", "lock", base)
	writeArtifactAt(t, root, "unfinished.dump.tmp", "tmp", base)
	writeArtifactAt(t, root, "notes.txt", "notes", base)

	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump.tmp", "tmp", base)
	writeArtifactAt(t, filepath.Join(root, "app_db"), ".hidden.dump", "hidden", base)
	writeArtifactAt(t, filepath.Join(root, "app_db"), "attempt-2026-08-28.status", "status", base)
	writeArtifactAt(t, filepath.Join(root, "app_db"), "notes.txt", "notes", base)

	b, _ := NewBrowser(root)
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 1 || files[0].Name != "good.dump.gz" || files[0].Database != "" {
		t.Fatalf("files = %v, want only the root legacy archive", files)
	}
}

func TestOpenServesDatabaseAndRootArtifacts(t *testing.T) {
	root := t.TempDir()
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "DB-PAYLOAD", time.Time{})
	writeArtifactAt(t, root, "legacy.dump.gz", "LEGACY-PAYLOAD", time.Time{})
	b, _ := NewBrowser(root)

	f, meta, err := b.Open("app_db/2026-08-28.dump")
	if err != nil {
		t.Fatalf("Open database artifact: %v", err)
	}
	defer f.Close()
	if meta.Database != "app_db" || meta.Name != "2026-08-28.dump" {
		t.Errorf("meta = %+v", meta)
	}
	if meta.Selection() != "app_db/2026-08-28.dump" {
		t.Errorf("Selection() = %q", meta.Selection())
	}
	if got := readAll(t, f); got != "DB-PAYLOAD" {
		t.Errorf("db body = %q", got)
	}

	f2, meta2, err := b.Open("legacy.dump.gz")
	if err != nil {
		t.Fatalf("Open root artifact: %v", err)
	}
	defer f2.Close()
	if meta2.Database != "" || meta2.Selection() != "legacy.dump.gz" {
		t.Errorf("meta2 = %+v", meta2)
	}
	if got := readAll(t, f2); got != "LEGACY-PAYLOAD" {
		t.Errorf("root body = %q", got)
	}
}

func TestOpenRejectsUnsafeTwoLevelSelections(t *testing.T) {
	root := t.TempDir()
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "SAFE", time.Time{})
	writeArtifactAt(t, filepath.Join(root, ".portcullis"), "run.lock", "lock", time.Time{})
	writeArtifactAt(t, filepath.Join(root, ".portcullis"), "attempt-2026-08-28.status", "success", time.Time{})
	writeArtifactAt(t, root, "attempt-2026-08-28.status", "success", time.Time{})
	writeArtifactAt(t, root, ".hidden.dump.gz", "hidden", time.Time{})

	b, _ := NewBrowser(root)
	for _, sel := range []string{
		"",
		"..",
		"../secret.dump",
		"app_db/../secret.dump",
		"app_db/../../secret.dump",
		"app_db/./2026-08-28.dump",
		"app_db//2026-08-28.dump",
		"app_db/2026-08-28.dump/",
		"app_db/2026-08-28.dump/extra",
		"app_db/2026-08-28.dump.tmp",
		"app_db/notes.txt",
		"app_db/2026-08-28.dump%00",
		"app_db%2F2026-08-28.dump",
		"app_db\\2026-08-28.dump",
		`app_db/2026-08-28.dump";x`,
		"app_db/2026-08-28.dump\n",
		"/etc/passwd",
		".portcullis/run.lock",
		"attempt-2026-08-28.status",
		".hidden.dump.gz",
		"run.lock",
		"notes.txt",
	} {
		f, _, err := b.Open(sel)
		if err == nil {
			f.Close()
			t.Errorf("unsafe selection %q accepted", sel)
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("selection %q: want ErrNotFound, got %v", sel, err)
		}
	}
}

func TestListAndOpenRejectSymlinkedDatabaseDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeArtifactAt(t, outside, "2026-08-28.dump", "OUTSIDE-SECRET", time.Time{})
	if err := os.Symlink(outside, filepath.Join(root, "evil")); err != nil {
		t.Fatal(err)
	}

	b, _ := NewBrowser(root)
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("symlinked database directory listed: %v", files)
	}
	f, _, oerr := b.Open("evil/2026-08-28.dump")
	if oerr == nil {
		f.Close()
		t.Fatal("symlinked database directory was downloadable")
	}
	if !errors.Is(oerr, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", oerr)
	}
}

func TestListAndOpenRejectSymlinkedArtifactInsideDatabase(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.dump")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	mkdirAll(t, filepath.Join(root, "app_db"))
	if err := os.Symlink(secret, filepath.Join(root, "app_db", "2026-08-28.dump")); err != nil {
		t.Fatal(err)
	}

	b, _ := NewBrowser(root)
	files, lerr := b.List()
	if lerr != nil {
		t.Fatalf("List: %v", lerr)
	}
	if len(files) != 0 {
		t.Fatalf("symlinked artifact listed: %v", files)
	}
	f, _, err := b.Open("app_db/2026-08-28.dump")
	if err == nil {
		defer f.Close()
		t.Fatal("symlinked artifact was downloadable")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if strings.Contains(err.Error(), "TOP-SECRET") {
		t.Error("error leaked outside content")
	}
}

func TestOpenAndListRejectFIFOWithoutBlocking(t *testing.T) {
	root := t.TempDir()
	mkdirAll(t, filepath.Join(root, "app_db"))
	fifo := filepath.Join(root, "app_db", "2026-08-28.dump")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}

	b, _ := NewBrowser(root)
	done := make(chan error, 1)
	go func() {
		f, _, err := b.Open("app_db/2026-08-28.dump")
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("want ErrNotFound, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Open on a FIFO blocked")
	}
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("FIFO listed: %v", files)
	}
}

func TestOpenUnreadableArtifactFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permission checks")
	}
	root := t.TempDir()
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "x", time.Time{})
	if err := os.Chmod(filepath.Join(root, "app_db", "2026-08-28.dump"), 0o000); err != nil {
		t.Fatal(err)
	}
	b, _ := NewBrowser(root)
	f, _, err := b.Open("app_db/2026-08-28.dump")
	if err == nil {
		f.Close()
		t.Fatal("unreadable artifact was downloadable")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestOpenStoreUnavailableWhenRootMissing(t *testing.T) {
	b, err := NewBrowser(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	f, _, oerr := b.Open("app_db/2026-08-28.dump")
	if oerr == nil {
		f.Close()
		t.Fatal("missing root served content")
	}
	if !errors.Is(oerr, ErrStoreUnavailable) {
		t.Fatalf("want ErrStoreUnavailable, got %v", oerr)
	}
	if strings.Contains(oerr.Error(), "absent") {
		t.Errorf("error must not expose host paths: %s", oerr.Error())
	}
}

func TestListDatabaseLimitFailsExplicitly(t *testing.T) {
	root := t.TempDir()
	for i := 0; i <= MaxDatabases; i++ {
		mkdirAll(t, filepath.Join(root, fmt.Sprintf("db_%d", i)))
	}
	b, _ := NewBrowser(root)
	_, err := b.List()
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("want ErrLimitExceeded, got %v", err)
	}
	if strings.Contains(err.Error(), root) {
		t.Errorf("limit error leaked host path: %s", err)
	}
}

func TestListArtifactLimitFailsExplicitly(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "app_db")
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i <= MaxArtifactsPerDatabase; i++ {
		name := "monthly-" + base.AddDate(0, 0, i).Format("2006-01-02") + ".dump"
		writeArtifactAt(t, db, name, "x", time.Time{})
	}
	b, _ := NewBrowser(root)
	_, err := b.List()
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("want ErrLimitExceeded, got %v", err)
	}
}

func TestListRootArtifactLimitFailsExplicitly(t *testing.T) {
	root := t.TempDir()
	for i := 0; i <= MaxRootArtifacts; i++ {
		writeArtifactAt(t, root, fmt.Sprintf("legacy-%d.dump.gz", i), "x", time.Time{})
	}
	b, _ := NewBrowser(root)
	_, err := b.List()
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("want ErrLimitExceeded, got %v", err)
	}
}

// TestListRootSwapAfterOpenUsesOriginalDescriptor proves listing is bound to
// the already-open root descriptor: renaming the root and replacing it with
// a symlink to an outside directory must never change the inventory.
func TestListRootSwapAfterOpenUsesOriginalDescriptor(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "backups")
	writeArtifactAt(t, root, "good.dump.gz", "GOOD", time.Time{})
	outside := filepath.Join(parent, "outside")
	writeArtifactAt(t, outside, "evil.dump.gz", "OUTSIDE", time.Time{})

	b, _ := NewBrowser(root)
	swapped := false
	b.afterRootOpen = func(rootPath string) {
		if swapped {
			return
		}
		swapped = true
		if err := os.Rename(rootPath, rootPath+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, rootPath); err != nil {
			t.Fatal(err)
		}
	}
	files, err := b.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 1 || files[0].Name != "good.dump.gz" {
		t.Fatalf("files = %v, want the original descriptor contents", files)
	}
}

// TestOpenRootSwapAfterOpenCannotEscape replaces the whole root with a
// symlink to an outside directory holding the requested name.
func TestOpenRootSwapAfterOpenCannotEscape(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "backups")
	mkdirAll(t, root)
	outside := filepath.Join(parent, "outside")
	writeArtifactAt(t, outside, "svc.dump.gz", "OUTSIDE-SECRET", time.Time{})

	b, _ := NewBrowser(root)
	b.afterRootOpen = func(rootPath string) {
		if err := os.Rename(rootPath, rootPath+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, rootPath); err != nil {
			t.Fatal(err)
		}
	}
	f, _, err := b.Open("svc.dump.gz")
	if err == nil {
		defer f.Close()
		t.Fatal("root swap yielded content")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// TestOpenDatabaseSwapAfterOpenCannotEscape swaps the database directory for
// a symlink to an outside directory after its descriptor is opened, and
// removes the artifact from the renamed original so any path-based fallback
// would be caught.
func TestOpenDatabaseSwapAfterOpenCannotEscape(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "backups")
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "ORIGINAL", time.Time{})
	outside := filepath.Join(parent, "outside")
	writeArtifactAt(t, outside, "2026-08-28.dump", "OUTSIDE-SECRET", time.Time{})

	b, _ := NewBrowser(root)
	b.afterDatabaseOpen = func(rootPath, db string) {
		moved := filepath.Join(rootPath, db+".moved")
		if err := os.Rename(filepath.Join(rootPath, db), moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(moved, "2026-08-28.dump")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(rootPath, db)); err != nil {
			t.Fatal(err)
		}
	}
	f, _, err := b.Open("app_db/2026-08-28.dump")
	if err == nil {
		defer f.Close()
		t.Fatal("database swap yielded content")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// TestOpenDatabaseArtifactFinalSymlinkSwapCannotEscape swaps the artifact
// itself for an outside symlink after the database descriptor is open.
func TestOpenDatabaseArtifactFinalSymlinkSwapCannotEscape(t *testing.T) {
	root := t.TempDir()
	writeArtifactAt(t, filepath.Join(root, "app_db"), "2026-08-28.dump", "ORIGINAL", time.Time{})
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.dump")
	if err := os.WriteFile(secret, []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, _ := NewBrowser(root)
	b.afterDatabaseOpen = func(rootPath, db string) {
		artifact := filepath.Join(rootPath, db, "2026-08-28.dump")
		if err := os.Remove(artifact); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, artifact); err != nil {
			t.Fatal(err)
		}
	}
	f, _, err := b.Open("app_db/2026-08-28.dump")
	if err == nil {
		defer f.Close()
		t.Fatal("final symlink swap was opened")
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
