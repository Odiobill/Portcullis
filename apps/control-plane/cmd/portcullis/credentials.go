package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"portcullis/control-plane/internal/admin"
)

type destination struct {
	dir        int
	name, path string
	original   os.FileInfo
	file       *os.File
	saved      bool
}

// Pin the directory for creation and cleanup. Reject symlinks in every
// component and reserve the final name exclusively before provisioning.
func reserve(path string) (*destination, error) {
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return nil, errors.New("missing file name")
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("unresolved credential path")
	}
	const flags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(dir, "/") {
		if part == "" || part == "." {
			continue
		}
		next, err := syscall.Openat(fd, part, flags, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		syscall.Close(fd)
		return nil, errors.New("unsafe destination directory")
	}
	raw, err := syscall.Openat(fd, name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	d := &destination{dir: fd, name: name, path: path, file: os.NewFile(uintptr(raw), name)}
	// A restrictive umask may have removed owner permissions.
	chmodErr := d.file.Chmod(0600)
	info, err := d.file.Stat()
	d.original = info
	if chmodErr != nil || err != nil || !info.Mode().IsRegular() || !d.intact(0) {
		d.close()
		return nil, errors.New("unsafe credential file")
	}
	return d, nil
}

// Fail closed if the reservation changed while the server was working.
// A replacement at the same name must never be written or cleaned up.
func (d *destination) intact(size int64) bool {
	info, err := os.Lstat(d.path)
	if err != nil || d.original == nil || !os.SameFile(info, d.original) {
		return false
	}
	st := info.Sys().(*syscall.Stat_t)
	return (size < 0 || info.Size() == size) && info.Mode().Perm() == 0600 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

func (d *destination) save(c *admin.Credential) error {
	if !d.intact(0) {
		return errors.New("credential reservation changed")
	}
	if err := json.NewEncoder(d.file).Encode(c); err != nil {
		return err
	}
	size, err := d.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if err := d.file.Sync(); err != nil {
		return err
	}
	if err := d.file.Close(); err != nil {
		return err
	}
	if !d.intact(size) {
		return errors.New("credential reservation changed")
	}
	d.saved = true
	return syscall.Fsync(d.dir)
}

func (d *destination) close() {
	if !d.saved {
		if d.intact(-1) {
			syscall.Unlinkat(d.dir, d.name)
		}
		d.file.Close()
	}
	syscall.Close(d.dir)
}
