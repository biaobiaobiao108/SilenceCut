package main

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func replaceProject(from, to string) error { return os.Rename(from, to) }

func createProject(from, to string) error { return unix.RenamexNp(from, to, unix.RENAME_EXCL) }

func lockProjectSave(path string) (*os.File, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errProjectConflict
	}
	if err != nil {
		return nil, err
	}
	if err := tryFileLock(f); err != nil {
		f.Close()
		if lockContended(err) {
			return nil, errProjectConflict
		}
		return nil, err
	}
	// A save can replace the inode after open; verify the path still refers to the locked file.
	locked, err := f.Stat()
	if err == nil {
		var current os.FileInfo
		current, err = os.Stat(path)
		if errors.Is(err, os.ErrNotExist) || err == nil && !os.SameFile(locked, current) {
			err = errProjectConflict
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func tryFileLock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func lockContended(err error) bool {
	return errors.Is(err, unix.EWOULDBLOCK)
}

func importFileID(_ string, file os.FileInfo) (fileID, error) {
	stat := file.Sys().(*syscall.Stat_t)
	return fileID{uint64(stat.Dev), stat.Ino}, nil
}
