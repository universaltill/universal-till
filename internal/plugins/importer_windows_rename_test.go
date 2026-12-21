package plugins

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#8605: Windows cannot rename a directory while a file inside it is
// open, so manifest.json must be closed before the extracted tree is moved
// into place. The rename seam checks the parsed manifest file at that moment,
// which pins the order on every OS, not only on a Windows runner.
func TestImportClosesManifestBeforeRename(t *testing.T) {
	imp, _ := newTestImporter(t)
	archive := filepath.Join(t.TempDir(), "plugin.zip")
	writeZipArchive(t, archive, map[string][]byte{
		"manifest.json": validImportManifest("com.test.importclose"),
	})

	var manifestFile *os.File
	imp.manifestParser = func(r io.Reader) (*Manifest, error) {
		if f, ok := r.(*os.File); ok {
			manifestFile = f
		}
		return ParseManifest(r)
	}
	renamed := false
	imp.renameDir = func(oldpath, newpath string) error {
		renamed = true
		if manifestFile == nil {
			t.Fatal("manifest parser was not handed the opened manifest.json")
		}
		// Seek goes through the poll layer, so a closed file reports
		// os.ErrClosed on every OS (Stat does not on Windows).
		if _, err := manifestFile.Seek(0, io.SeekCurrent); !errors.Is(err, os.ErrClosed) {
			t.Errorf("manifest.json still open when the plugin folder is renamed (Seek err = %v); Windows refuses this rename", err)
		}
		return os.Rename(oldpath, newpath)
	}

	if _, err := imp.Import(context.Background(), &ImportRequest{
		FilePath:      archive,
		TrustLevel:    "untrusted",
		Uploader:      "tester",
		SkipSignature: true,
	}); err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !renamed {
		t.Fatal("Import never moved the extracted tree into place")
	}
}
