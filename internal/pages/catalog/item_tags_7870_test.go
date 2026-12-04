package catalog

// ut-docs#7870 (ADR-0246): item tags on the item form, the catalogue card
// and the vocabulary endpoint, over the real migrated schema.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

var tagsManager = auth.User{ID: "m1", Role: "manager"}

func tagsPost(mux *http.ServeMux, path string, form url.Values, u auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

func tagsGet(mux *http.ServeMux, path string, u auth.User) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), u))
	return rec
}

// createTagged creates an item through the form route and returns its id.
func createTagged(t *testing.T, mux *http.ServeMux, d *common.Deps, name, tagsField string) string {
	t.Helper()
	form := url.Values{"name": {name}, "price": {"100"}}
	if tagsField != "-" {
		form.Set("tags", tagsField)
	}
	rec := tagsPost(mux, "/api/catalog/item", form, tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body.String())
	}
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM items WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatalf("item %s: %v", name, err)
	}
	return id
}

func storedTags(t *testing.T, d *common.Deps, itemID string) []string {
	t.Helper()
	tags, err := data.NewCatalogRepo(d.Db).ItemTagsFor(t.Context(), itemID)
	if err != nil {
		t.Fatalf("ItemTagsFor: %v", err)
	}
	return tags
}

func TestItemCreate_WithTags_StoredAndOnTheCard(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)

	form := url.Values{"name": {"Sun hat"}, "price": {"999"}, "tags": {`["Summer","  gifts ","SUMMER"]`}}
	rec := tagsPost(mux, "/api/catalog/item", form, tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	// html/template writes the JSON array into the attribute with its
	// quotes escaped; the browser hands dataset.tags back as the JSON.
	const wantAttr = `data-tags="[&#34;Summer&#34;,&#34;gifts&#34;]"`
	if !strings.Contains(rec.Body.String(), wantAttr) {
		t.Fatalf("card fragment has no %s: %s", wantAttr, rec.Body.String())
	}
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM items WHERE name = 'Sun hat'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if got, want := storedTags(t, d, id), []string{"Summer", "gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored tags = %v, want %v", got, want)
	}
}

func TestItemCreate_WithoutTags_CardHasEmptyArray(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newCatalogMuxRealSession(t)
	rec := tagsPost(mux, "/api/catalog/item", url.Values{"name": {"Plain"}, "price": {"100"}}, tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `data-tags="[]"`) {
		t.Fatalf(`card fragment has no data-tags="[]": %s`, rec.Body.String())
	}
}

// The form's tags field is the FULL set: an update replaces, an empty array
// clears, and a form without the field (an older page, a script that did
// not run) leaves the tags alone.
func TestItemUpdate_TagsReplaceClearAndAbsentKeeps(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	id := createTagged(t, mux, d, "Sun hat", `["Summer","Gifts"]`)
	update := func(tagsField string) *httptest.ResponseRecorder {
		form := url.Values{"id": {id}, "name": {"Sun hat"}, "price": {"100"}}
		if tagsField != "-" {
			form.Set("tags", tagsField)
		}
		return tagsPost(mux, "/api/catalog/item/update", form, tagsManager)
	}

	if rec := update("-"); rec.Code != http.StatusOK {
		t.Fatalf("update without the field: %d %s", rec.Code, rec.Body.String())
	}
	if got, want := storedTags(t, d, id), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("no tags field: tags = %v, want %v kept", got, want)
	}

	rec := update(`["Gifts","Beach"]`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	if got, want := storedTags(t, d, id), []string{"Gifts", "Beach"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replaced: tags = %v, want %v", got, want)
	}
	if want := `data-tags="[&#34;Gifts&#34;,&#34;Beach&#34;]"`; !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("card fragment has no %s: %s", want, rec.Body.String())
	}

	if rec := update(`[]`); rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if got := storedTags(t, d, id); len(got) != 0 {
		t.Fatalf("cleared: tags = %v, want none", got)
	}
}

// A refused tag refuses the save BEFORE the item is written: nothing is
// half-saved, and the operator reads why in their own words.
func TestItemSave_RefusedTagWritesNothing(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	twentyOne := make([]string, 21)
	for i := range twentyOne {
		twentyOne[i] = fmt.Sprintf("tag %d", i)
	}
	tooMany, _ := json.Marshal(twentyOne)
	cases := []struct{ name, tags, want string }{
		{"too long", `["` + strings.Repeat("x", 41) + `"]`, "A tag can be 40 characters at most."},
		{"separator", `["a|b"]`, "Tags cannot contain commas or vertical bars."},
		{"reserved", `["UT:forged"]`, `Tags cannot start with "ut:".`},
		{"twenty-one", string(tooMany), "20 tags at most"},
		{"not JSON", `Summer`, "Invalid request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := "Refused " + tc.name
			rec := tagsPost(mux, "/api/catalog/item", url.Values{"name": {name}, "price": {"100"}, "tags": {tc.tags}}, tagsManager)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("create = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("body = %q, want it to say %q", rec.Body.String(), tc.want)
			}
			var n int
			if err := d.Db.QueryRow(`SELECT COUNT(*) FROM items WHERE name = ?`, name).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("the item was created although its tags were refused")
			}
		})
	}

	// The same on an update: the rename riding with the bad tag is not saved.
	id := createTagged(t, mux, d, "Kept name", `["Summer"]`)
	rec := tagsPost(mux, "/api/catalog/item/update",
		url.Values{"id": {id}, "name": {"New name"}, "price": {"100"}, "tags": {`["a,b"]`}}, tagsManager)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var name string
	if err := d.Db.QueryRow(`SELECT name FROM items WHERE id = ?`, id).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Kept name" {
		t.Errorf("name = %q, want %q: the refused save must write nothing", name, "Kept name")
	}
	if got, want := storedTags(t, d, id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
}

// The catalogue page carries every card's tags, the editor block and the
// filter control.
func TestCatalogPage_TagsEditorFilterAndCards(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	createTagged(t, mux, d, "Sun hat", `["Summer","Gifts"]`)
	createTagged(t, mux, d, "Mug", "-")

	rec := tagsGet(mux, "/catalog", tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /catalog = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`data-tags="[&#34;Summer&#34;,&#34;Gifts&#34;]"`,
		`data-tags="[]"`,
		// The editor: bounds from catalogrules, the type-ahead endpoint, and
		// the submitted field shipped disabled (a page whose script did not
		// run must not clear an item's tags).
		`id="item-tags" data-item-tags`,
		`data-max="20" data-max-runes="40"`,
		`data-suggest-url="/api/catalog/tags"`,
		`<input type="hidden" name="tags" id="item-tags-value" value="[]" data-item-tags-value disabled>`,
		`aria-live="polite" data-item-tags-msg`,
		// The filter: a non-modal dialog with its trigger and clear control.
		`id="catalog-tag-filter-trigger"`,
		`aria-label="Filter by tag"`,
		`id="catalog-tag-filter-dialog"`,
		`data-tag-filter-clear`,
		`aria-label="Clear tag filter"`,
		`item-tags.js`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/catalog is missing %s", want)
		}
	}
	if strings.Contains(body, "autofocus data-item-tags-input") || strings.Contains(body, `id="item-tag-input" autofocus`) {
		t.Error("the tag input must not take focus on load")
	}
}

func TestCatalogHandlerTagsManagerOnly(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	id := createTagged(t, mux, d, "Sun hat", `["Summer"]`)
	cashier := auth.User{ID: "c1", Role: "cashier"}

	if rec := tagsGet(mux, "/api/catalog/tags", cashier); rec.Code != http.StatusForbidden {
		t.Errorf("cashier GET /api/catalog/tags = %d, want 403", rec.Code)
	}
	rec := tagsPost(mux, "/api/catalog/item/update",
		url.Values{"id": {id}, "name": {"Sun hat"}, "price": {"100"}, "tags": {`[]`}}, cashier)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cashier update = %d, want 403", rec.Code)
	}
	if got, want := storedTags(t, d, id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags after the cashier's attempt = %v, want %v", got, want)
	}
	// No session at all is refused like a cashier.
	anon := httptest.NewRecorder()
	mux.ServeHTTP(anon, httptest.NewRequest(http.MethodGet, "/api/catalog/tags", nil))
	if anon.Code != http.StatusForbidden {
		t.Errorf("no-session GET /api/catalog/tags = %d, want 403", anon.Code)
	}
	if rec := tagsGet(mux, "/api/catalog/tags", tagsManager); rec.Code != http.StatusOK {
		t.Errorf("manager GET /api/catalog/tags = %d, want 200", rec.Code)
	}
}

func vocabulary(t *testing.T, mux *http.ServeMux, query string) []string {
	t.Helper()
	rec := tagsGet(mux, "/api/catalog/tags"+query, tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/catalog/tags%s = %d %s", query, rec.Code, rec.Body.String())
	}
	var body struct {
		Data struct {
			Tags []string `json:"tags"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if body.Error != nil {
		t.Fatalf("error = %v, want null", body.Error)
	}
	if body.Data.Tags == nil {
		t.Fatalf("tags is null, want an array: %s", rec.Body.String())
	}
	return body.Data.Tags
}

func TestCatalogTagsAPIBoundedTo20(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	if got := vocabulary(t, mux, ""); len(got) != 0 {
		t.Fatalf("empty shop: tags = %v, want []", got)
	}
	// 30 tags over two items (20 is the most one item carries).
	var first, second []string
	for i := 0; i < 30; i++ {
		label := fmt.Sprintf("Sale %02d", i)
		if i < 20 {
			first = append(first, label)
		} else {
			second = append(second, label)
		}
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(append(second, "Summer"))
	createTagged(t, mux, d, "One", string(a))
	createTagged(t, mux, d, "Two", string(b))

	if got := vocabulary(t, mux, "?q=sale"); len(got) != 20 {
		t.Errorf("?q=sale gave %d tags, want the default 20", len(got))
	}
	if got := vocabulary(t, mux, "?q=sale&limit=500"); len(got) != 30 {
		t.Errorf("?q=sale&limit=500 gave %d tags, want all 30", len(got))
	}
	if got := vocabulary(t, mux, "?q=sale&limit=100000"); len(got) != 30 {
		t.Errorf("an oversized limit gave %d tags, want 30 (capped, not refused)", len(got))
	}
	if got := vocabulary(t, mux, "?q=sale&limit=-3"); len(got) != 20 {
		t.Errorf("a negative limit gave %d tags, want the default 20", len(got))
	}
	// Case-insensitive, and the text is data, never a pattern.
	if got, want := vocabulary(t, mux, "?q=SUMM"), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("?q=SUMM = %v, want %v", got, want)
	}
	if got := vocabulary(t, mux, "?q=%25"); len(got) != 0 {
		t.Errorf("?q=%% = %v, want none (a percent sign is not a wildcard)", got)
	}
}

// The page script holds no text of its own, opens no modal dialog, and the
// sizes a finger meets are 44px (2.75rem) with no kiosk-only override.
func TestItemTagsAssets(t *testing.T) {
	chdirToRepoRoot(t)
	js, err := os.ReadFile("web/public/item-tags.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "showModal") {
		t.Error("item-tags.js opens a modal dialog; the till uses .show()")
	}
	if strings.Contains(string(js), "pointerdown") || strings.Contains(string(js), "touchstart") {
		t.Error("item-tags.js adds a pointer/touch handler that could eat a pan gesture")
	}
	css, err := os.ReadFile("web/public/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, sel := range []string{".item-tag-chip {", ".item-tag-remove {", ".item-tags-option {", ".tag-filter-option {"} {
		i := strings.Index(string(css), sel)
		if i < 0 {
			t.Errorf("app.css has no %s rule", sel)
			continue
		}
		rule := string(css)[i : i+strings.Index(string(css)[i:], "}")]
		if !strings.Contains(rule, "2.75rem") {
			t.Errorf("%s rule has no 2.75rem (44px) size: %s", sel, rule)
		}
	}
	if strings.Contains(string(css), "body.kiosk .item-tag") || strings.Contains(string(css), "body.kiosk .tag-filter") {
		t.Error("a kiosk-only tag rule exists: the 44px sizes must hold outside kiosk mode too")
	}
}
