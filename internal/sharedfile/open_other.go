//go:build !windows

// Package sharedfile opens files without keeping others from changing or removing them.
package sharedfile

import "os"

// Open opens a file for reading that others may still rename, replace or delete.
func Open(path string) (*os.File, error) {
	return os.Open(path)
}
