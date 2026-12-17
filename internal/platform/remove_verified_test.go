package platform

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRemoveVerifiedRegularFileAndEmptyDirs(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	// 1. Removes regular file matching content and prunes empty parent dirs.
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("verified content\n")
	if err := os.WriteFile(filepath.Join(sub, "old.txt"), want, 0600); err != nil {
		t.Fatal(err)
	}
	removed, preserved, err := RemoveVerifiedRegularFile(root, "a/b/old.txt", func(b []byte) bool {
		return bytes.Equal(b, want)
	})
	if err != nil || !removed || preserved {
		t.Fatalf("RemoveVerifiedRegularFile(match) = (%v, %v, %v), want (true, false, nil)", removed, preserved, err)
	}
	if Exists(filepath.Join(sub, "old.txt")) {
		t.Fatal("matched file still exists")
	}
	if err := RemoveEmptyDirWithin(root, "a/b"); err != nil {
		t.Fatalf("RemoveEmptyDirWithin(a/b): %v", err)
	}
	if err := RemoveEmptyDirWithin(root, "a"); err != nil {
		t.Fatalf("RemoveEmptyDirWithin(a): %v", err)
	}
	if Exists(filepath.Join(root, "a")) {
		t.Fatal("empty parent dir a still exists")
	}

	// 2. Preserves locally modified file untouched.
	modPath := filepath.Join(root, "modified.txt")
	if err := os.WriteFile(modPath, []byte("user edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, preserved, err = RemoveVerifiedRegularFile(root, "modified.txt", func(b []byte) bool {
		return bytes.Equal(b, want)
	})
	if err != nil || removed || !preserved {
		t.Fatalf("RemoveVerifiedRegularFile(modified) = (%v, %v, %v), want (false, true, nil)", removed, preserved, err)
	}
	if got, rerr := os.ReadFile(modPath); rerr != nil || string(got) != "user edit\n" {
		t.Fatalf("modified file damaged: (%q, %v)", string(got), rerr)
	}

	// 2b. Preserves a directory at the leaf path without error (both Unix and Windows).
	dirLeaf := filepath.Join(root, "became-dir")
	if err := os.MkdirAll(dirLeaf, 0700); err != nil {
		t.Fatal(err)
	}
	removed, preserved, err = RemoveVerifiedRegularFile(root, "became-dir", func([]byte) bool { return true })
	if err != nil || removed || !preserved {
		t.Fatalf("RemoveVerifiedRegularFile(dirLeaf) = (%v, %v, %v), want (false, true, nil)", removed, preserved, err)
	}
	if !Exists(dirLeaf) {
		t.Fatal("directory leaf was removed")
	}

	// 3. Rejects path traversal.
	if _, _, err := RemoveVerifiedRegularFile(root, "../escape.txt", func([]byte) bool { return true }); err == nil {
		t.Fatal("expected path traversal error")
	}

	// 4. Refuses symlink leaf and symlink parent directory (no escape outside root).
	if runtime.GOOS != "windows" {
		victim := filepath.Join(outside, "victim.txt")
		if err := os.WriteFile(victim, want, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(root, "leaf-link")); err != nil {
			t.Fatal(err)
		}
		removed, preserved, err = RemoveVerifiedRegularFile(root, "leaf-link", func([]byte) bool { return true })
		if err != nil || removed || !preserved {
			t.Fatalf("symlink leaf = (%v, %v, %v), want (false, true, nil)", removed, preserved, err)
		}
		if !Exists(victim) {
			t.Fatal("symlink leaf removal deleted outside victim!")
		}

		if err := os.Symlink(outside, filepath.Join(root, "dir-link")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := RemoveVerifiedRegularFile(root, "dir-link/victim.txt", func([]byte) bool { return true }); err == nil {
			t.Fatal("expected error traversing symlink parent directory")
		}
		if !Exists(victim) {
			t.Fatal("symlink parent traversal deleted outside victim!")
		}
		if err := RemoveEmptyDirWithin(root, "dir-link/sub"); err == nil {
			t.Fatal("expected error traversing symlink parent in RemoveEmptyDirWithin")
		}
	}
}
