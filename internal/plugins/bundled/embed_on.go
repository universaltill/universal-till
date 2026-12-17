//go:build bundledplugins

package bundled

import (
	"embed"
	"io/fs"
)

// The release bundles fetched by scripts/ci/fetch-bundled-plugins.sh sit in
// embedded/<plugin id>/ ; the iOS/appstore build sets the bundledplugins tag.
//
// The whole directory is embedded, never a glob or all: (owner ruling
// 2026-12-16: which plugins are bundled is bundled.lock.json's data, core
// code names none). The fetch is all-or-nothing, so a skipped or failed fetch
// leaves only .gitkeep, which is not embeddable: `go build -tags
// bundledplugins` then stops with "contains no embeddable files" instead of
// shipping an app with no payment or tax plugins (ut-docs#6565, finding 19).
// TestEmbeddedSetMatchesLock (run under the tag before every app build)
// checks every locked file is present with its pinned hash, and Sync verifies
// the bytes against the compiled lock again at boot.
//
//go:embed embedded
var embeddedRoot embed.FS

func embeddedFS() fs.FS {
	sub, err := fs.Sub(embeddedRoot, "embedded")
	if err != nil {
		return nil
	}
	return sub
}
