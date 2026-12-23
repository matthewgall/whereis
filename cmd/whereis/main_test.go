package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveConfigPath(t *testing.T) {
	dir := t.TempDir()
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	defer os.Chdir(origWd)
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	if got := resolveConfigPath(""); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	for _, name := range []string{"config.yaml", "config.yml"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("addr: :9090\n"), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if got := resolveConfigPath(""); got != name {
			t.Fatalf("expected %s, got %q", name, got)
		}
		os.Remove(path)
	}

	if got := resolveConfigPath("explicit.yaml"); got != "explicit.yaml" {
		t.Fatalf("expected explicit.yaml, got %q", got)
	}
}
