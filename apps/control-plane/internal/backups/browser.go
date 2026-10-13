// Package backups implements the read-only backup browser boundary: it
// lists regular backup artifacts from the documented one-level store layout
// and opens a safely selected artifact for download. It never creates,
// modifies, deletes, or retains backups; the HTTP layer can never select a
// directory or an arbitrary host path.
//
// Containment is descriptor-relative: the trusted root directory is opened
// with O_DIRECTORY|O_NOFOLLOW, every validated database directory is opened
// relative to that descriptor with O_DIRECTORY|O_NOFOLLOW, and the artifact
// is opened relative to that directory descriptor with
// O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC. A final-component O_NOFOLLOW alone is not
// sufficient for an intermediate directory swap, so the open chain never
// re-resolves a path string after the descriptors are held.
package backups

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// DefaultDir is the safe default backup directory.
const DefaultDir = "/backups"

// ErrStoreUnavailable is returned when the configured backup directory is
// missing or unreadable. It never carries host paths.
var ErrStoreUnavailable = errors.New("the backup store is not available")

// ErrNotFound is returned when a selected backup cannot be served because
// it does not exist or is not a regular direct child of the store.
var ErrNotFound = errors.New("the selected backup was not found")

// ErrLimitExceeded reports that the store exceeded a documented enumeration
// bound. It is explicit feedback, never a truncated or misleading inventory.
var ErrLimitExceeded = errors.New("the backup store exceeds the safe listing limit")

// Documented conservative enumeration bounds. Listing stops with
// ErrLimitExceeded rather than silently truncating: MaxDatabases caps
// validated one-level database directories, MaxRootArtifacts caps legacy
// root archives, MaxArtifactsPerDatabase caps artifacts inside one database
// directory, MaxListedArtifacts caps the whole inventory, and maxDirEntries
// caps raw entries read from any single directory.
const (
	MaxDatabases            = 64
	MaxRootArtifacts        = 256
	MaxArtifactsPerDatabase = 256
	MaxListedArtifacts      = 1024
	maxDirEntries           = 2048
)

// File describes one listed backup artifact. Database is empty for a safe
// legacy root-level archive and the validated database directory name for a
// one-level database artifact.
type File struct {
	Database string
	Name     string
	Size     int64
	ModTime  time.Time
}

// Selection returns the validated download selection for this artifact:
// a single basename for a legacy root archive, or exactly database/basename
// for a database artifact. Headers and links never use a raw path.
func (f File) Selection() string {
	if f.Database == "" {
		return f.Name
	}
	return f.Database + "/" + f.Name
}

// validDBName matches the same single-segment PostgreSQL identifier contract
// the backup sidecar enforces before it creates a database archive directory.
var validDBNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// tierArtifactRe matches exactly the recognized published archive names:
// <YYYY-MM-DD>.dump, weekly-<YYYY-MM-DD>.dump, monthly-<YYYY-MM-DD>.dump.
var tierArtifactRe = regexp.MustCompile(
	`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|weekly-[0-9]{4}-[0-9]{2}-[0-9]{2}|monthly-[0-9]{4}-[0-9]{2}-[0-9]{2})\.dump$`,
)

// Browser is the read-only browser over one configured absolute directory.
type Browser struct {
	dir string

	// afterRootOpen, when set, runs after the trusted root directory
	// descriptor is opened and before any entry is read or opened. Tests use
	// it to deterministically model root-directory swap races.
	afterRootOpen func(rootPath string)
	// afterDatabaseOpen, when set, runs after a validated database directory
	// descriptor is opened and before the artifact is opened. Tests use it to
	// deterministically model database-directory and final-artifact swaps.
	afterDatabaseOpen func(rootPath, database string)
}

// NewBrowser returns a Browser over an absolute, structurally safe
// directory. Empty, relative, or unsafe values fail closed.
func NewBrowser(dir string) (*Browser, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("backups: directory must not be empty")
	}
	if strings.ContainsAny(dir, "\n\r\x00") {
		return nil, fmt.Errorf("backups: directory contains forbidden characters")
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("backups: directory %q must be an absolute path", dir)
	}
	// Reject traversal segments in the raw configured value before any
	// cleaning, so a traversal-bearing path can never be silently resolved
	// to a different host directory.
	for _, segment := range strings.Split(filepath.ToSlash(dir), "/") {
		if segment == ".." {
			return nil, fmt.Errorf("backups: directory must not contain \"..\" segments")
		}
	}
	return &Browser{dir: filepath.Clean(dir)}, nil
}

// List enumerates the bounded one-level inventory: safe legacy root-level
// archives plus recognized artifacts inside each validated database
// directory. Results are newest first (modification time descending), with
// database then name ascending as a stable tie-break. Hidden entries,
// metadata/staging/status files, symlinks, and other non-regular entries are
// never listed. Exceeding a documented bound fails with ErrLimitExceeded
// instead of returning a misleading truncated inventory.
func (b *Browser) List() ([]File, error) {
	root, err := b.openRoot()
	if err != nil {
		return nil, fmt.Errorf("%w", ErrStoreUnavailable)
	}
	defer root.Close()
	if b.afterRootOpen != nil {
		b.afterRootOpen(b.dir)
	}

	entries, err := readDirBounded(root, maxDirEntries)
	if err != nil {
		return nil, err
	}

	var out []File
	rootArtifacts := 0
	databases := 0
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if validDBName(name) {
			dbf, derr := openDatabaseDir(root, name)
			if derr != nil {
				if rejectedEntry(derr) {
					// Symlinks, non-directories and vanished entries are
					// not artifacts. Actual access/I/O errors must not turn
					// an inaccessible store into an empty inventory.
					continue
				}
				return nil, fmt.Errorf("%w", ErrStoreUnavailable)
			}
			databases++
			if databases > MaxDatabases {
				dbf.Close()
				return nil, fmt.Errorf("%w", ErrLimitExceeded)
			}
			arts, aerr := b.listDatabase(dbf, name)
			dbf.Close()
			if aerr != nil {
				return nil, aerr
			}
			out = append(out, arts...)
		} else if isLegacyArtifactName(name) {
			meta, merr := statRegularAt(root, name)
			if merr != nil {
				if rejectedEntry(merr) {
					continue
				}
				return nil, fmt.Errorf("%w", ErrStoreUnavailable)
			}
			out = append(out, File{Name: name, Size: meta.Size(), ModTime: meta.ModTime()})
			rootArtifacts++
			if rootArtifacts > MaxRootArtifacts {
				return nil, fmt.Errorf("%w", ErrLimitExceeded)
			}
		}
		if len(out) > MaxListedArtifacts {
			return nil, fmt.Errorf("%w", ErrLimitExceeded)
		}
	}
	sortFiles(out)
	return out, nil
}

// listDatabase enumerates the recognized published archives inside one
// validated database directory descriptor.
func (b *Browser) listDatabase(dir *os.File, db string) ([]File, error) {
	entries, err := readDirBounded(dir, maxDirEntries)
	if err != nil {
		return nil, err
	}
	var out []File
	for _, e := range entries {
		name := e.Name()
		if !isTierArtifactName(name) {
			continue
		}
		meta, merr := statRegularAt(dir, name)
		if merr != nil {
			if rejectedEntry(merr) {
				continue
			}
			return nil, fmt.Errorf("%w", ErrStoreUnavailable)
		}
		out = append(out, File{Database: db, Name: name, Size: meta.Size(), ModTime: meta.ModTime()})
		if len(out) > MaxArtifactsPerDatabase {
			return nil, fmt.Errorf("%w", ErrLimitExceeded)
		}
	}
	return out, nil
}

// Open resolves one download selection strictly inside the configured store
// and returns an open read handle plus its metadata. The selection is either
// a single safe legacy root basename or exactly database/basename. Symlinks,
// directories, FIFOs, and other non-regular files fail closed with
// ErrNotFound at every level.
func (b *Browser) Open(selection string) (*os.File, File, error) {
	db, name, ok := splitSelection(selection)
	if !ok {
		return nil, File{}, fmt.Errorf("%w", ErrNotFound)
	}

	root, err := b.openRoot()
	if err != nil {
		return nil, File{}, fmt.Errorf("%w", ErrStoreUnavailable)
	}
	defer root.Close()
	if b.afterRootOpen != nil {
		b.afterRootOpen(b.dir)
	}

	if db == "" {
		if !isLegacyArtifactName(name) {
			return nil, File{}, fmt.Errorf("%w", ErrNotFound)
		}
		return openArtifactForDownload(root, "", name)
	}
	if !validDBName(db) || !isTierArtifactName(name) {
		return nil, File{}, fmt.Errorf("%w", ErrNotFound)
	}
	dbf, derr := openDatabaseDir(root, db)
	if derr != nil {
		return nil, File{}, fmt.Errorf("%w", ErrNotFound)
	}
	defer dbf.Close()
	if b.afterDatabaseOpen != nil {
		b.afterDatabaseOpen(b.dir, db)
	}
	return openArtifactForDownload(dbf, db, name)
}

// splitSelection parses the only two accepted selection shapes. Every other
// shape — traversal, raw or encoded separators, extra depth, control
// characters, disposition-unsafe characters — fails closed.
func splitSelection(selection string) (db, name string, ok bool) {
	if selection == "" || strings.ContainsAny(selection, "\x00\n\r\\") {
		return "", "", false
	}
	if !strings.Contains(selection, "/") {
		return "", selection, true
	}
	parts := strings.Split(selection, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// validName reports whether name is a safe single backup filename: one
// path segment, no traversal, no separators, and a disposition-safe
// charset (alphanumeric start, then letters, digits, dot, underscore,
// hyphen).
func validName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, "/\\\n\r\x00") {
		return false
	}
	if filepath.Base(name) != name {
		return false
	}
	c := name[0]
	isAlnum := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
	}
	if !isAlnum(c) {
		return false
	}
	for i := 1; i < len(name); i++ {
		b := name[i]
		if !isAlnum(b) && b != '.' && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

// validDBName reports whether name satisfies the documented one-segment
// database directory contract.
func validDBName(name string) bool {
	return validDBNameRe.MatchString(name)
}

// isLegacyArtifactName accepts only safe legacy root-level archives. The
// allowlist inherently excludes hidden, status, lock, staging, and
// temporary/unfinished entries.
func isLegacyArtifactName(name string) bool {
	if !validName(name) {
		return false
	}
	return strings.HasSuffix(name, ".dump") || strings.HasSuffix(name, ".dump.gz")
}

// isTierArtifactName accepts only the recognized published database
// artifact names.
func isTierArtifactName(name string) bool {
	return tierArtifactRe.MatchString(name)
}

// openRoot opens the trusted root directory without following a final
// symlink and requires it to actually be a directory.
func (b *Browser) openRoot() (*os.File, error) {
	fd, err := syscall.Open(b.dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), b.dir), nil
}

// openDatabaseDir opens one validated database directory relative to the
// already-open root descriptor, never following a symlink and requiring a
// directory.
func openDatabaseDir(root *os.File, name string) (*os.File, error) {
	fd, err := syscall.Openat(
		int(root.Fd()),
		name,
		syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// openRegularAt opens name relative to dir without following a final
// symlink and without blocking on a FIFO. Regularity is verified by the
// caller on the opened descriptor itself, so a swap after validation cannot
// redirect the read.
func openRegularAt(dir *os.File, name string) (*os.File, error) {
	fd, err := syscall.Openat(
		int(dir.Fd()),
		name,
		syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// statRegularAt returns metadata for a regular entry opened relative to
// dir. Non-regular entries (directories, FIFOs, devices, symlinks) fail
// closed.
func statRegularAt(dir *os.File, name string) (os.FileInfo, error) {
	f, err := openRegularAt(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, syscall.EINVAL
	}
	return info, nil
}

// rejectedEntry identifies normal non-artifact/race outcomes; permission,
// descriptor-exhaustion, and other I/O failures are not empty-store evidence.
func rejectedEntry(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EINVAL)
}

// openArtifactForDownload opens and verifies one regular artifact relative
// to the descriptor of its containing directory.
func openArtifactForDownload(dir *os.File, db, name string) (*os.File, File, error) {
	f, err := openRegularAt(dir, name)
	if err != nil {
		return nil, File{}, fmt.Errorf("%w", ErrNotFound)
	}
	info, serr := f.Stat()
	if serr != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, File{}, fmt.Errorf("%w", ErrNotFound)
	}
	return f, File{Database: db, Name: name, Size: info.Size(), ModTime: info.ModTime()}, nil
}

// readDirBounded reads at most limit entries from an open directory
// descriptor, failing with ErrLimitExceeded rather than truncating.
func readDirBounded(dir *os.File, limit int) ([]os.DirEntry, error) {
	var entries []os.DirEntry
	for {
		batch, err := dir.ReadDir(256)
		entries = append(entries, batch...)
		if len(entries) > limit {
			return nil, fmt.Errorf("%w", ErrLimitExceeded)
		}
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w", ErrStoreUnavailable)
		}
	}
}

// sortFiles orders artifacts newest first with a deterministic tie-break.
func sortFiles(files []File) {
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModTime.Equal(files[j].ModTime) {
			return files[i].ModTime.After(files[j].ModTime)
		}
		if files[i].Database != files[j].Database {
			return files[i].Database < files[j].Database
		}
		return files[i].Name < files[j].Name
	})
}
