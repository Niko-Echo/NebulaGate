package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateStateDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "LauncherShare")
	for range 2 {
		if err := ensurePrivateDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join(root, "inherited")
	if err := os.Mkdir(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(existing); err == nil {
		t.Fatal("accepted a directory with inherited ACL")
	}
}
