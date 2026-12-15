package pages

import (
	"path/filepath"
	"runtime"
	"testing"
)

func repoRootForTest(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}
