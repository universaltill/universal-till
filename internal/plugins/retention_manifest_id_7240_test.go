package plugins

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// ut-docs#7240 (finding L2): a manifest that decodes but is not this plugin's
// manifest is unreadable, never "readable, 0 years".

func TestRetentionFromTree_ManifestMustBeThisPlugins(t *testing.T) {
	const id = "com.test.own"
	bodies := map[string]string{
		"null":                    `null`,
		"empty object":            `{}`,
		"json string":             `"com.test.own"`,
		"json number":             `7`,
		"json bool":               `true`,
		"json array":              `[]`,
		"other plugin id":         `{"id":"other.plugin","retention":{"keep_years":6}}`,
		"retention without id":    `{"retention":{"keep_years":6}}`,
		"id differs only by case": `{"id":"Com.Test.Own"}`,
		"empty id":                `{"id":""}`,
		"id of wrong type":        `{"id":5}`,
	}
	for name, body := range bodies {
		for _, loc := range []string{"live", "snapshot"} {
			t.Run(name+"/"+loc, func(t *testing.T) {
				base := t.TempDir()
				dir := filepath.Join(base, id, "1.0.0")
				if loc == "snapshot" {
					dir = filepath.Join(base, id, "versions", "0.9.0")
					writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
				}
				writeManifest(t, dir, body)
				y, r, err := retentionFromTree(base, id, "")
				if !errors.Is(err, errRetentionUnreadable) {
					t.Fatalf("err = %v (years %d %q), want errRetentionUnreadable", err, y, r)
				}
				if y != 0 || r != "" {
					t.Fatalf("got %d %q with an error, want 0 \"\"", y, r)
				}
				if !strings.Contains(err.Error(), "manifest.json") {
					t.Fatalf("error %q should name the path", err)
				}
			})
		}
	}
}

func TestRetentionFromTree_OwnIDNoRetentionIsZero(t *testing.T) {
	const id = "com.test.own0"
	base := t.TempDir()
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
	y, r, err := retentionFromTree(base, id, "")
	if err != nil || y != 0 || r != "" {
		t.Fatalf("got %d %q %v, want 0 \"\" nil", y, r, err)
	}
}

func TestRetentionFromTree_OwnIDLongestStillWins(t *testing.T) {
	const id = "com.test.own6"
	base := t.TempDir()
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`","retention":{"keep_years":3,"reason_key":"a"}}`)
	writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"`+id+`","retention":{"keep_years":6,"reason_key":"b"}}`)
	y, r, err := retentionFromTree(base, id, "")
	if err != nil || y != 6 || r != "b" {
		t.Fatalf("got %d %q %v, want 6 b nil", y, r, err)
	}
}

func TestRetentionFromTree_ForeignManifestPoisonsOwn(t *testing.T) {
	const id = "com.test.mix"
	base := t.TempDir()
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`","retention":{"keep_years":3}}`)
	writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"other.plugin"}`)
	if _, _, err := retentionFromTree(base, id, ""); !errors.Is(err, errRetentionUnreadable) {
		t.Fatalf("err = %v, want errRetentionUnreadable", err)
	}
}

// A huge foreign id is cut in the error, so it can't become a multi-MB log line.
func TestRetentionFromTree_ForeignIDCappedInError(t *testing.T) {
	const id = "com.test.own"
	base := t.TempDir()
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+strings.Repeat("a", 100000)+`"}`)
	_, _, err := retentionFromTree(base, id, "")
	if !errors.Is(err, errRetentionUnreadable) {
		t.Fatalf("err = %v, want errRetentionUnreadable", err)
	}
	if n := len(err.Error()); n > 1024 {
		t.Fatalf("error is %d bytes, want the foreign id capped", n)
	}
}
