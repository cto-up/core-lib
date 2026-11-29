package util

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareFolders_EmptyLogFolderStartsAndLogsToStdoutOnly(t *testing.T) {
	if err := PrepareFolders("", ""); err != nil {
		t.Fatalf("PrepareFolders with empty LOG_FOLDER: %v", err)
	}
	w, closer := NewLogWriter("", "")
	if w == nil {
		t.Fatal("NewLogWriter returned no writer")
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestPrepareFolders_CreatesLogAndFileFolders(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, "logs")
	files := filepath.Join(root, "files")
	if err := PrepareFolders(logs, "file://"+files); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{logs, files} {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			t.Fatalf("%s not created: %v", d, err)
		}
		if perm := fi.Mode().Perm(); perm&0o027 != 0 {
			t.Errorf("%s has mode %o, want 0750 or less", d, perm)
		}
	}
}

func TestPrepareFolders_UncreatableFolderNamesItsPath(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(blocker, "logs")
	err := PrepareFolders(bad, "")
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("PrepareFolders() = %v, want an error naming %s", err, bad)
	}
}

func TestNewLogWriter_WritesToInstanceFile(t *testing.T) {
	dir := t.TempDir()
	w, closer := NewLogWriter(dir, "api1")
	if _, err := w.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "api1.log"))
	if err != nil || !strings.Contains(string(b), "hello") {
		t.Fatalf("api1.log = %q, %v; want it to hold the line", b, err)
	}
}
