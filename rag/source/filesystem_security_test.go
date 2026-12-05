package source

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func symlinkTarget(t *testing.T, dir, target string, relative bool) string {
	t.Helper()
	if !relative {
		return target
	}
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func TestFilesystemRejectsOutsideFileSymlinks(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "server.pem")
	if err := os.WriteFile(secret, []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		relative bool
	}{
		{name: "absolute"},
		{name: "relative", relative: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "document.md"), []byte("safe"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(symlinkTarget(t, dir, secret, tt.relative), filepath.Join(dir, "notes.md")); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}

			docs, err := (&Filesystem{Dir: dir, ContinueOnError: true}).Fetch(context.Background())
			if err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("Fetch error = %v, want non-regular-file rejection", err)
			}
			if len(docs) != 1 || string(docs[0].Data) != "safe" {
				t.Fatalf("Fetch returned %#v, want only the regular document", docs)
			}
		})
	}
}

func TestFilesystemRejectsSymlinkedIgnoreFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "ignore")
	if err := os.WriteFile(outside, []byte("*.md\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".gitignore")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	docs, err := (&Filesystem{Dir: dir}).Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Fetch error = %v, want symlinked ignore file rejection", err)
	}
	if len(docs) != 0 {
		t.Fatalf("Fetch returned %d documents after unsafe ignore file", len(docs))
	}
}

func TestReadFileRejectsOutsideSymlinkReplacement(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		relative bool
	}{
		{name: "absolute"},
		{name: "relative", relative: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			name := "document.md"
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("safe"), 0o600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			seen, err := root.Lstat(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(symlinkTarget(t, dir, outside, tt.relative), path); err != nil {
				t.Skipf("cannot create symlink: %v", err)
			}

			data, _, err := readFile(root, name, seen, -1)
			if err == nil {
				t.Fatalf("readFile returned %q through a replacement symlink", data)
			}
			if len(data) != 0 {
				t.Fatalf("readFile exposed replacement target bytes %q", data)
			}
		})
	}
}
