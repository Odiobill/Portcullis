package backups

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestListUnreadableRecognizedEntriesAreUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses filesystem permission checks")
	}
	for _, kind := range []string{"database", "database-artifact", "legacy-artifact"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			db := filepath.Join(root, "app_db")
			writeArtifactAt(t, db, "2026-10-13.dump", "fixture", time.Time{})
			path := db
			mode := os.FileMode(0o755)
			if kind == "database-artifact" {
				path, mode = filepath.Join(db, "2026-10-13.dump"), 0o644
			}
			if kind == "legacy-artifact" {
				path, mode = filepath.Join(root, "legacy.dump"), 0o644
				writeArtifactAt(t, root, "legacy.dump", "fixture", time.Time{})
			}
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, mode) })
			b, err := NewBrowser(root)
			if err != nil {
				t.Fatal(err)
			}
			files, err := b.List()
			if !errors.Is(err, ErrStoreUnavailable) || files != nil {
				t.Fatalf("unreadable %s must report unavailable, not a partial/empty inventory: files=%v err=%v", kind, files, err)
			}
			if strings.Contains(err.Error(), root) {
				t.Fatal("error leaked host path")
			}
		})
	}
}

func TestListCombinedInventoryLimitIsExplicit(t *testing.T) {
	root := t.TempDir()
	for db := 0; db < 5; db++ {
		for i := 0; i < MaxArtifactsPerDatabase; i++ {
			name := time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02") + ".dump"
			writeArtifactAt(t, filepath.Join(root, fmt.Sprintf("db_%d", db)), name, "fixture", time.Time{})
		}
	}
	b, _ := NewBrowser(root)
	files, err := b.List()
	if !errors.Is(err, ErrLimitExceeded) || files != nil {
		t.Fatalf("combined inventory must fail explicitly: files=%d err=%v", len(files), err)
	}
}

func TestListRawEntryLimitIsExplicit(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(fmt.Sprint(nested), func(t *testing.T) {
			root := t.TempDir()
			dir := root
			if nested {
				dir = filepath.Join(root, "app_db")
			}
			for i := 0; i <= maxDirEntries; i++ {
				writeArtifactAt(t, dir, fmt.Sprintf("unfinished-%d.tmp", i), "fixture", time.Time{})
			}
			b, _ := NewBrowser(root)
			files, err := b.List()
			if !errors.Is(err, ErrLimitExceeded) || files != nil {
				t.Fatalf("raw directory entries must fail explicitly: files=%d err=%v", len(files), err)
			}
		})
	}
}
