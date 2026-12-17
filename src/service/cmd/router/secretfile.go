package main

import (
	"errors"
	"io"
	"os"
	"syscall"
)

const maxKeyFileBytes = 1 << 20

var (
	errSecretOpen    = errors.New("cannot open the file")
	errSecretRegular = errors.New("not a regular file")
	errSecretSize    = errors.New("the file exceeds the size cap")
	errSecretRead    = errors.New("cannot read the file")
	errSecretChanged = errors.New("the file changed while it was read")
)

func readSecretFile(path string, limit int64, followSymlinks bool) ([]byte, error) {
	// O_NONBLOCK lets us reject a FIFO without waiting for another endpoint.
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if !followSymlinks {
		flags |= syscall.O_NOFOLLOW
	}
	file, err := os.OpenFile(path, flags, 0) // #nosec G304 G703 -- Operator configuration supplies this path, not an HTTP request.
	if err != nil {
		return nil, errSecretOpen
	}
	defer func() { _ = file.Close() }()
	return readSecretContents(file, limit)
}

func readSecretContents(file *os.File, limit int64) ([]byte, error) {
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return nil, errSecretRegular
	}
	if before.Size() > limit {
		return nil, errSecretSize
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	after, statErr := file.Stat()
	if err != nil || statErr != nil || int64(len(raw)) > limit {
		return nil, errSecretRead
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, errSecretChanged
	}
	if int64(len(raw)) != before.Size() {
		return nil, errSecretRead
	}
	return raw, nil
}
