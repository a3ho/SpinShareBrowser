package version

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionMatchesRootFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		t.Fatalf("read root VERSION: %v", err)
	}
	want := strings.TrimSpace(string(raw))
	if got := String(); got != want {
		t.Fatalf("version.String() = %q, want root VERSION %q", got, want)
	}
}
