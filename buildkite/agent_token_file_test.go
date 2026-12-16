package buildkite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAgentTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := writeAgentTokenFile(path, "fake-first"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected token file mode %v", info.Mode())
	}
	if err := writeAgentTokenFile(path, "fake-second"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected existing file error, got %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "fake-first" {
		t.Fatal("original token not preserved")
	}
}
