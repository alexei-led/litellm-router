package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestLoadKeys_ValidatesContent(t *testing.T) {
	dir := t.TempDir()
	cfg := config{keyFile: filepath.Join(dir, "current"), previousKeyFile: filepath.Join(dir, "previous")}
	for _, tc := range []struct{ current, previous, wantErr string }{
		{"test-key-not-secret\n\n", "test-key-not-secret\n", ""},
		{"\n", "test-key-not-secret", "--key-file"},
		{"test-key-not-secret", "", "--previous-key-file"},
	} {
		if err := os.WriteFile(cfg.keyFile, []byte(tc.current), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg.previousKeyFile, []byte(tc.previous), 0o600); err != nil {
			t.Fatal(err)
		}
		keys, err := loadKeys(cfg)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want %s error, got %v", tc.wantErr, err)
			}
			continue
		}
		if err != nil || string(keys.Current) != "test-key-not-secret\n" || string(keys.Previous) != "test-key-not-secret" {
			t.Fatal("did not load both test keys with only one newline removed", err)
		}
	}
}

func TestLoadKeysRejectsUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "key")
	if err := os.WriteFile(regular, []byte("synthetic-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large")
	if err := os.WriteFile(large, make([]byte, maxKeyFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		want       error
	}{
		{"directory", dir, errSecretRegular},
		{"fifo", fifo, errSecretRegular},
		{"oversized", large, errSecretSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := filepath.Join(t.TempDir(), "key")
			if err := os.Symlink(tc.path, link); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{tc.path, link} {
				if _, err := loadKeys(config{keyFile: path}); !errors.Is(err, tc.want) || !strings.HasPrefix(err.Error(), "--key-file:") {
					t.Errorf("current key error = %v, want --key-file: %v", err, tc.want)
				}
				if _, err := loadKeys(config{keyFile: regular, previousKeyFile: path}); !errors.Is(err, tc.want) || !strings.HasPrefix(err.Error(), "--previous-key-file:") {
					t.Errorf("previous key error = %v, want --previous-key-file: %v", err, tc.want)
				}
			}
		})
	}
	if err := os.Truncate(large, maxKeyFileBytes); err != nil {
		t.Fatal(err)
	}
	if key, err := readKey(large); err != nil || len(key) != maxKeyFileBytes {
		t.Errorf("file at the cap: read %d bytes, err = %v", len(key), err)
	}
}

func TestLoadKeysFromProjectedSecret(t *testing.T) {
	dir := t.TempDir()
	const revision = "..revision"
	if err := os.Mkdir(filepath.Join(dir, revision), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(revision, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"current", "previous"} {
		if err := os.WriteFile(filepath.Join(dir, revision, name), []byte("synthetic-"+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(dir, "current")
	keys, err := loadKeys(config{keyFile: current, previousKeyFile: filepath.Join(dir, "previous")})
	if err != nil || string(keys.Current) != "synthetic-current" || string(keys.Previous) != "synthetic-previous" {
		t.Fatalf("could not read both projected HMAC keys: %v", err)
	}
	if raw, err := readSecretFile(current, maxValarFileBytes, false); raw != nil || !errors.Is(err, errSecretOpen) {
		t.Fatalf("no-follow read returned %d bytes and error %v; want an open error", len(raw), err)
	}
}

func TestReadSecretContentsRejectsShortRead(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "key-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err = file.WriteString("synthetic-key\n"); err != nil {
		t.Fatal(err)
	}
	// A nonzero offset models an early EOF against unchanged file metadata.
	if _, err = file.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if raw, err := readSecretContents(file, maxKeyFileBytes); raw != nil || !errors.Is(err, errSecretRead) {
		t.Errorf("short read: returned %d bytes and error %v; want no bytes and %v", len(raw), err, errSecretRead)
	}
}
