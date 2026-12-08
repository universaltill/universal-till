// Package galleryfetch downloads and bounds the extra pictures of an item or
// variant gallery on the till (ut-docs#7101, ADR-0218). The primary picture
// (items/<id>/thumb.png) is written by the directive itself, on the sale
// path's terms; everything from position 2 on is a cache: fetched one at a
// time in the background, one decode in memory, kept within a disk budget by
// least-recently-used eviction, and switched off (never shrunk) below a memory
// floor or a low-disk floor. A sale never waits for any of it.
package galleryfetch

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/universaltill/universal-till/internal/itemimages"
	"github.com/universaltill/universal-till/internal/paths"
)

// AssetURLPrefix is where item picture files are served (itemAssetDir).
const AssetURLPrefix = "/public/assets/items/"

// ManifestName is the per-item file a replica reads in place of item_images
// rows (rows do not travel; the files do, in the existing asset sync).
const ManifestName = "gallery.json"

var fileNameRe = regexp.MustCompile(`^[gv]-[A-Za-z0-9_-]{1,80}\.(jpg|png)$`)

// ValidFileName reports whether name is a gallery file name: g-<n>-<sha16>
// (item) or v-<variant>-<n>-<sha16> (variant), .jpg or .png, no separators.
func ValidFileName(name string) bool { return fileNameRe.MatchString(name) }

// FileName builds a gallery file name. prefix is "g-" or "v-<variant>-".
func FileName(prefix string, n int, sum, ext string) string {
	return fmt.Sprintf("%s%d-%s.%s", prefix, n, sum[:16], ext)
}

// URL is the public path of an item's file.
func URL(itemID, file string) string { return AssetURLPrefix + itemID + "/" + file }

// SplitURL parses a gallery picture's public path into item id and file name.
// The primary thumb.png and any other shape is refused.
func SplitURL(url string) (itemID, file string, ok bool) {
	rest, found := strings.CutPrefix(url, AssetURLPrefix)
	if !found {
		return "", "", false
	}
	itemID, file, found = strings.Cut(rest, "/")
	if !found || !itemimages.ValidID(itemID) || !ValidFileName(file) {
		return "", "", false
	}
	return itemID, file, true
}

// DiskPath maps a gallery picture's public path to its file under the data
// directory (paths.Data, never cwd-relative). Anything but a gallery file of a
// valid item id is refused, so a state row can never point outside items/<id>/.
func DiskPath(url string) (string, bool) {
	itemID, file, ok := SplitURL(url)
	if !ok {
		return "", false
	}
	return paths.Data("public", "assets", "items", itemID, file), true
}

// ItemDir is an item's picture directory.
func ItemDir(itemID string) string { return paths.Data("public", "assets", "items", itemID) }
