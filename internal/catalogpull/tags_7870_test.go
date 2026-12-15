package catalogpull

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
)

// ut-docs#7870 (ADR-0246): item tags through the cloud-master pull and the
// change upload. Tags are a set, merged three ways against the link base;
// a row without the key says nothing about them; the till uploads them only
// to a cloud that says it accepts the field.

func (h *harness) tags(id string) []string {
	h.t.Helper()
	got, err := data.NewCatalogRepo(h.db).ItemTags(context.Background(), h.db, id)
	if err != nil {
		h.t.Fatalf("ItemTags: %v", err)
	}
	return got
}

// sortedTags compares tag sets whose order the merge does not promise.
func sortedTags(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

// setTags is a till-side tag edit, as the item screen's save makes it.
func (h *harness) setTags(id string, labels ...string) {
	h.t.Helper()
	if err := data.NewCatalogRepo(h.db).SetItemTags(context.Background(), id, labels); err != nil {
		h.t.Fatalf("SetItemTags: %v", err)
	}
}

func (h *harness) baseTags(id string) (tags []string, present bool) {
	h.t.Helper()
	var raw string
	if err := h.db.QueryRow(`SELECT COALESCE(base, '') FROM cloud_links WHERE entity = 'item' AND cloud_id = ?`, id).Scan(&raw); err != nil {
		h.t.Fatalf("base of %s: %v", id, err)
	}
	b := parseBase(raw)
	v, ok := b[tagsField]
	return tagsOf(v), ok
}

// serveItem adds a new cloud version of item n with the given tags (nil =
// the row carries no tags key, as an older cloud serves it).
func (h *harness) serveItem(n int, name string, price int64, tags any) {
	h.t.Helper()
	d := itemRowData(name, price)
	if tags != nil {
		d[tagsField] = tags
	}
	h.feed.add(feedRow{Kind: "item", CloudID: itemID(n), Version: h.feed.high + 1, Data: d})
}

// acceptTags is the check-in caching a cloud that lists item tags among its
// accepted change fields; it runs the same catch-up marking as the real one.
func (h *pushHarness) acceptTags(on bool) {
	h.t.Helper()
	kv := map[string]string{entitlement.KeyCatalogTagsUpload: strconv.FormatBool(on)}
	if _, err := data.NewSettingsRepo(h.db).SetManyMarkingCatalogModeEntry(context.Background(), kv); err != nil {
		h.t.Fatalf("cache accepted fields: %v", err)
	}
}

func TestCatalogPullApplyTagsAbsentKeepsLocal(t *testing.T) {
	h := newHarness(t)
	h.serveItem(1, "Mug", 500, nil)
	h.mustRun()
	id := itemID(1)
	h.setTags(id, "Summer", "Gifts")

	// The cloud changes the price; its row still has no tags key.
	h.serveItem(1, "Mug", 550, nil)
	h.mustRun()
	if it, _ := h.item(id); it.Price != 550 {
		t.Fatalf("price = %d, want the cloud's 550", it.Price)
	}
	if got, want := h.tags(id), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v kept (a row without the key says nothing)", got, want)
	}
	if _, present := h.baseTags(id); present {
		t.Error("the base gained a tags entry from a row that carried none")
	}

	// JSON null is "not told" too, never "clear".
	d := itemRowData("Mug", 560)
	d[tagsField] = nil
	h.feed.add(feedRow{Kind: "item", CloudID: id, Version: h.feed.high + 1, Data: d})
	h.mustRun()
	if got, want := h.tags(id), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags after a null = %v, want %v kept", got, want)
	}
	if _, present := h.baseTags(id); present {
		t.Error("the base gained a tags entry from a null")
	}
}

func TestCatalogPullApplyTagsEmptyClears(t *testing.T) {
	h := newHarness(t)
	h.serveItem(1, "Mug", 500, []string{"Summer", "Gifts"})
	h.mustRun()
	id := itemID(1)
	if got, want := h.tags(id), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a new item's tags = %v, want the cloud's %v", got, want)
	}
	if got, present := h.baseTags(id); !present || !reflect.DeepEqual(got, []string{"Summer", "Gifts"}) {
		t.Fatalf("base tags = %v (present %v), want the applied set", got, present)
	}
	h.serveItem(1, "Mug", 500, []string{})
	h.mustRun()
	if got := h.tags(id); len(got) != 0 {
		t.Errorf("tags = %v, want none: an empty list clears", got)
	}
	if n := h.count(`SELECT COUNT(*) FROM tags`); n != 0 {
		t.Errorf("vocabulary rows = %d, want 0 once no item carries a tag", n)
	}
	if got, present := h.baseTags(id); !present || len(got) != 0 {
		t.Errorf("base tags = %v (present %v), want an empty set", got, present)
	}
}

func TestCatalogPullTagsThreeWayMerge(t *testing.T) {
	h := newPushHarness(t)
	h.serveItem(1, "Mug", 500, []string{"a", "b"})
	h.mustRun()
	id := itemID(1)

	// The till adds d (not uploaded: the cloud is not known to accept tags),
	// my. removes b and adds c.
	h.setTags(id, "a", "b", "d")
	h.myEdit("item", id, map[string]any{tagsField: []string{"a", "c"}})
	h.mustRun()
	if got, want := sortedTags(h.tags(id)), []string{"a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("merged tags = %v, want %v", got, want)
	}
	if got, _ := h.baseTags(id); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Errorf("base tags = %v, want the cloud's [a c]", got)
	}

	// A tag removed here and untouched by the cloud stays removed.
	h.setTags(id, "c", "d")
	h.myEdit("item", id, map[string]any{"price_minor": 520})
	h.mustRun()
	if got, want := sortedTags(h.tags(id)), []string{"c", "d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v: the cloud did not re-add what the till removed", got, want)
	}

	// Add against remove: the cloud adds x, the till (which never had it)
	// has nothing to say about x. The add wins, and the till's d stays.
	h.myEdit("item", id, map[string]any{tagsField: []string{"a", "c", "x"}})
	h.mustRun()
	if got, want := sortedTags(h.tags(id)), []string{"c", "d", "x"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
}

// A label the till would refuse is dropped from the served set and from the
// base, so it never reads as a till edit that removes it from the cloud.
func TestCatalogPullTagsDropsRefusedLabels(t *testing.T) {
	h := newHarness(t)
	h.serveItem(1, "Mug", 500, []string{"Summer", "a|b", "ut:forged", "  summer "})
	res := h.mustRun()
	if res.Refused != 0 {
		t.Fatalf("refused %d rows, want 0: one bad tag never fails a row", res.Refused)
	}
	id := itemID(1)
	if got, want := h.tags(id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
	if got, _ := h.baseTags(id); !reflect.DeepEqual(got, []string{"Summer"}) {
		t.Errorf("base tags = %v, want [Summer]", got)
	}
}

func TestCatalogPullTagsNotAListRefusesTheRow(t *testing.T) {
	h := newHarness(t)
	h.serveItem(1, "Mug", 500, "Summer")
	res := h.mustRun()
	if res.Refused != 1 {
		t.Fatalf("refused = %d, want 1", res.Refused)
	}
	if n := h.count(`SELECT COUNT(*) FROM items`); n != 0 {
		t.Errorf("items = %d, want 0: a refused row writes nothing", n)
	}
}

func TestApplierVersionBumpRepulls(t *testing.T) {
	const wantVersion = 6
	if ApplierVersion != wantVersion {
		t.Fatalf("ApplierVersion = %d, want %d", ApplierVersion, wantVersion)
	}
	h := newHarness(t)
	// An applier-5 till pulled the item when the row carried no tags.
	h.serveItem(1, "Mug", 500, nil)
	h.mustRun()
	id := itemID(1)
	if err := data.NewSettingsRepo(h.db).Set(context.Background(), KeyApplierVersion, "5"); err != nil {
		t.Fatal(err)
	}
	// Since then the cloud learnt tags (same price, a version the old
	// cursor is already past is simulated by the full re-pull), and the
	// operator tagged the item on the till.
	h.setTags(id, "Local")
	h.serveItem(1, "Mug", 500, []string{"Cloud"})
	h.mustRun()
	reqs := h.feed.requests()
	sawZero := false
	for _, since := range reqs[1:] {
		sawZero = sawZero || since == 0
	}
	if !sawZero {
		t.Fatalf("pull requests since = %v, want a re-pull from 0 after the applier bump", reqs)
	}
	if h.setting(KeyApplierVersion) != strconv.Itoa(wantVersion) {
		t.Errorf("stored applier version = %q, want %d", h.setting(KeyApplierVersion), wantVersion)
	}
	if got, want := sortedTags(h.tags(id)), []string{"Cloud", "Local"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v: the re-pull adds the cloud's and keeps the till's", got, want)
	}
}

func TestUploadTagsOnlyWhenAdvertised(t *testing.T) {
	h := newPushHarness(t)
	id := h.seedPulled(1, "Mug", 500)

	// The cloud does not list tags: the edit stays on the till.
	h.setTags(id, "Summer")
	if h.marks() != 1 {
		t.Fatalf("marks = %d, want 1 for the tag edit", h.marks())
	}
	p, _ := h.tick()
	if p.Sent != 0 {
		t.Fatalf("sent %d changes to a cloud that does not accept tags, want 0: %+v", p.Sent, h.sentChanges())
	}
	if got, want := h.tags(id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v retained", got, want)
	}

	// A price edit still uploads, without the tags.
	h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(520))})
	h.tick()
	ch := onlyChange(t, h.sentChanges())
	if !reflect.DeepEqual(ch.ChangedFields, []string{"price_minor"}) {
		t.Fatalf("changed_fields = %v, want [price_minor]", ch.ChangedFields)
	}
	if _, has := ch.After[tagsField]; has {
		t.Fatal("after carries tags for a cloud that does not accept them")
	}
	if _, has := ch.Before[tagsField]; has {
		t.Fatal("before carries tags for a cloud that does not accept them")
	}
	if got, want := h.tags(id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags after the answer = %v, want %v retained", got, want)
	}

	// The cloud starts listing tags: the kept edit uploads with no new
	// edit by the operator, its before the empty set the cloud held.
	h.acceptTags(true)
	if h.marks() != 1 {
		t.Fatalf("marks after the cloud began to accept tags = %d, want 1", h.marks())
	}
	h.tick()
	sent := h.sentChanges()
	last := sent[len(sent)-1]
	if !reflect.DeepEqual(last.ChangedFields, []string{tagsField}) {
		t.Fatalf("changed_fields = %v, want [tags]", last.ChangedFields)
	}
	if got := string(last.Before[tagsField]); got != "[]" {
		t.Errorf("before.tags = %s, want []", got)
	}
	if got := string(last.After[tagsField]); got != `["Summer"]` {
		t.Errorf("after.tags = %s, want [\"Summer\"]", got)
	}
	if got := anyTags(h.cloudRow("item", id).Data[tagsField]); !reflect.DeepEqual(got, []string{"Summer"}) {
		t.Errorf("cloud tags = %v, want [Summer]", got)
	}
	if h.marks() != 0 {
		t.Errorf("marks = %d, want 0 after the accepted answer", h.marks())
	}
	if got, _ := h.baseTags(id); !reflect.DeepEqual(got, []string{"Summer"}) {
		t.Errorf("base tags = %v, want [Summer]", got)
	}
	// Nothing more to send: the echo is not a new edit.
	before := len(h.sentChanges())
	h.tick()
	if got := len(h.sentChanges()); got != before {
		t.Errorf("a second tick sent %d more changes, want 0", got-before)
	}
}

// A cloud that stops listing the field (a rollback) stops the upload.
func TestUploadTagsStopsWhenNoLongerAdvertised(t *testing.T) {
	h := newPushHarness(t)
	id := h.seedPulled(1, "Mug", 500)
	h.acceptTags(true)
	h.acceptTags(false)
	h.setTags(id, "Summer")
	if p, _ := h.tick(); p.Sent != 0 {
		t.Fatalf("sent %d changes, want 0", p.Sent)
	}
	if got, want := h.tags(id), []string{"Summer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v retained", got, want)
	}
}

func TestUploadTagsMergeOnTheCloudAndComeBack(t *testing.T) {
	h := newPushHarness(t)
	h.acceptTags(true)
	h.serveItem(1, "Mug", 500, []string{"a"})
	h.mustRun()
	id := itemID(1)
	// The till adds d; my. adds c before the till uploads or pulls.
	h.setTags(id, "a", "d")
	h.myEdit("item", id, map[string]any{tagsField: []string{"a", "c"}})
	p := h.push()
	if p.Accepted != 1 || p.Conflicts != 0 {
		t.Fatalf("push = %+v, want one accepted change and no conflict (a set never conflicts)", p)
	}
	ch := onlyChange(t, h.sentChanges())
	if string(ch.Before[tagsField]) != `["a"]` || string(ch.After[tagsField]) != `["a","d"]` {
		t.Fatalf("before = %s, after = %s; want [a] and [a d]", ch.Before[tagsField], ch.After[tagsField])
	}
	if got, want := sortedTags(anyTags(h.cloudRow("item", id).Data[tagsField])), []string{"a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cloud tags = %v, want %v", got, want)
	}
	// The answer's current row brought the cloud's own addition back.
	if got, want := sortedTags(h.tags(id)), []string{"a", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("till tags = %v, want %v", got, want)
	}
	h.mustRun()
	if h.marks() != 0 {
		t.Errorf("marks = %d, want 0", h.marks())
	}
}

func TestUploadCreateCarriesTagsOnlyWhenAdvertised(t *testing.T) {
	for _, tc := range []struct {
		name     string
		accepted bool
	}{{"advertised", true}, {"not advertised", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPushHarness(t)
			h.acceptTags(tc.accepted)
			id := uuid.NewString()
			h.saveItem(data.ItemPatch{ID: id, Create: true, Name: ptrTo("Candle"), PriceMinor: ptrTo(int64(900)), Tags: &[]string{"Gifts"}})
			h.tick()
			ch := onlyChange(t, h.sentChanges())
			if ch.Op != opCreate {
				t.Fatalf("op = %q, want create", ch.Op)
			}
			raw, has := ch.After[tagsField]
			if has != tc.accepted {
				t.Fatalf("after carries tags = %v, want %v", has, tc.accepted)
			}
			if tc.accepted && string(raw) != `["Gifts"]` {
				t.Errorf("after.tags = %s, want [\"Gifts\"]", raw)
			}
			if got, want := h.tags(id), []string{"Gifts"}; !reflect.DeepEqual(got, want) {
				t.Errorf("till tags = %v, want %v", got, want)
			}
		})
	}
}

// A conflict answer (the cloud kept its own value of another field of the
// same change) makes the cloud's row win as a whole, tags included.
func TestUploadConflictAnswerTakesTheCloudsTags(t *testing.T) {
	h := newPushHarness(t)
	h.acceptTags(true)
	h.serveItem(1, "Mug", 500, []string{"a"})
	h.mustRun()
	id := itemID(1)
	h.setTags(id, "a", "mine")
	h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(520))})
	h.myEdit("item", id, map[string]any{"price_minor": 540})
	p := h.push()
	if p.Conflicts != 1 {
		t.Fatalf("push = %+v, want one conflict", p)
	}
	if got, want := h.tags(id), []string{"a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want the cloud's %v after a conflict", got, want)
	}
}

func TestChangedFieldsTags(t *testing.T) {
	tagged := func(labels ...string) local {
		l := local{exists: true, vals: values{}}
		if labels != nil {
			l.vals[tagsField] = rawJSON(labels)
		}
		return l
	}
	base := func(raw string) values {
		v := values{}
		if raw != "" {
			v[tagsField] = json.RawMessage(raw)
		}
		return v
	}
	for _, tc := range []struct {
		name string
		l    local
		base values
		want []string
	}{
		{"withheld: no local value", tagged(), base(`["a"]`), nil},
		{"same set, other order and spelling", tagged("B", "a"), base(`["A","b"]`), nil},
		{"added", tagged("a", "b"), base(`["a"]`), []string{tagsField}},
		{"removed", tagged("a"), base(`["a","b"]`), []string{tagsField}},
		{"a base without tags is the empty set", tagged("a"), base(""), []string{tagsField}},
		{"no tags against a base without tags", tagged([]string{}...), base(""), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "no tags against a base without tags" {
				tc.l.vals[tagsField] = rawJSON([]string{})
			}
			got := changedFields(kindItem, tc.l, tc.base)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("changedFields = %v, want %v", got, tc.want)
			}
		})
	}
}
