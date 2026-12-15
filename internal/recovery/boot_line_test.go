package recovery

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

func TestBootFailedLineCarriesVersion(t *testing.T) {
	got := bootFailedLine("db_open", ":8080", "UT-1", "boom")
	if !strings.Contains(got, "version="+buildinfo.Version) {
		t.Fatalf("line lacks version: %q", got)
	}
	if !strings.Contains(got, "ref UT-1") || !strings.Contains(got, "boom") {
		t.Fatalf("line lost fields: %q", got)
	}
}
