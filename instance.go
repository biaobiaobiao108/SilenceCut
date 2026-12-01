package main

import (
	"errors"
	"os"
	"path/filepath"
)

var errInstanceRunning = errors.New("SilenceCut 已在运行")

func lockInstanceAt(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// Keep the file in place so every launch locks the same file.
	f, err := os.OpenFile(filepath.Join(dir, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := tryFileLock(f); err != nil {
		f.Close()
		if lockContended(err) {
			return nil, errInstanceRunning
		}
		return nil, err
	}
	return f, nil
}
