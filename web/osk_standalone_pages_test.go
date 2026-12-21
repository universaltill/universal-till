package web_test

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/web"
)

// Owner 2026-12-16 (double keyboard on an Android tablet during first run):
// the system keyboard must never show next to ours. osk.js can only guard a
// field (inputmode="none" before first focus) on a page that loads it, and it
// can only type letters when the layout data (osk-layouts.js) loaded first.
// setup.html and login.html are standalone documents (no base.html), so they
// load both themselves; when osk-layouts.js arrived they were missed, the
// keyboard opened with no layout and text fields went unguarded, so the
// system keyboard showed as well.
//
// Every document under web/ui that has a text-like field must load
// osk-layouts.js and then osk.js, or turn the keyboard off for the page.

var (
	oskInput      = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	oskTypedInput = regexp.MustCompile(`(?is)<input\b[^>]*\btype="([a-z-]+)"`)
)

// hasTextField reports whether the template has a field a keyboard types in.
// An <input> without a type is a text field.
func hasTextField(src string) bool {
	if strings.Contains(strings.ToLower(src), "<textarea") {
		return true
	}
	inputs := oskInput.FindAllString(src, -1)
	for _, in := range inputs {
		m := oskTypedInput.FindStringSubmatch(in)
		if m == nil {
			return true
		}
		switch strings.ToLower(m[1]) {
		case "text", "search", "password", "email", "url", "number", "tel":
			return true
		}
	}
	return false
}

func TestOSK_StandaloneDocumentsLoadLayoutsThenKeyboard(t *testing.T) {
	var docs []string
	err := fs.WalkDir(web.FS, "ui", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		b, rerr := fs.ReadFile(web.FS, path)
		if rerr != nil {
			return rerr
		}
		src := string(b)
		if !strings.Contains(strings.ToLower(src), "<html") {
			return nil // a page or partial rendered inside base.html
		}
		docs = append(docs, path)
		lower := strings.ToLower(src)
		layoutsAt := strings.Index(lower, `src="/public/osk-layouts.js`)
		oskAt := strings.Index(lower, `src="/public/osk.js`)
		if !hasTextField(src) && !strings.Contains(path, "layouts/base.html") {
			return nil
		}
		if strings.Contains(src, `data-osk="off"`) {
			return nil
		}
		switch {
		case oskAt < 0:
			t.Errorf("%s: has a text field but does not load /public/osk.js: the system keyboard is the only keyboard and nothing guards it", path)
		case layoutsAt < 0:
			t.Errorf("%s: loads osk.js without /public/osk-layouts.js: the keyboard opens with no letters and text fields stay unguarded (system keyboard shows too)", path)
		case layoutsAt > oskAt:
			t.Errorf("%s: osk-layouts.js must load before osk.js", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) < 2 {
		t.Fatalf("found only %d standalone documents under web/ui: the walk is broken", len(docs))
	}
}

func TestOSK_HasTextField(t *testing.T) {
	cases := map[string]bool{
		`<input type="hidden" name="x">`:               false,
		`<input type="radio" name="x">`:                false,
		`<input name="x">`:                             true,
		`<input type="password" name="pin">`:           true,
		`<input class="a" type="email" name="e">`:      true,
		`<textarea name="n"></textarea>`:               true,
		`<input type="checkbox"><input type="search">`: true,
	}
	for src, want := range cases {
		if got := hasTextField(src); got != want {
			t.Errorf("hasTextField(%q) = %v, want %v", src, got, want)
		}
	}
}
