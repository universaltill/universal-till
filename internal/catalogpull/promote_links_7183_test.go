package catalogpull

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
)

// ut-docs#7183 (ADR-0162 §4 amendment 2026-12-10): two tills on one fake
// cloud. The main creates rows after the replica joined; the cloud answers
// under the ids the main minted; the replica mirrors the main's cloud_links
// and is promoted. Its first pull must find every row already linked.

type twoTills struct {
	main    *pushHarness
	replica *pushHarness
	links   bool // mirror the cloud_links bundle in syncFromMain
}

// newReplicaOf joins a replica to main: a copy of its join snapshot,
// primary_url set, sharing main's fake cloud, feed and server.
func newReplicaOf(t *testing.T, main *pushHarness, links bool) *twoTills {
	t.Helper()
	snap, cleanup, err := db.RedactedJoinSnapshot(main.db, main.path)
	if err != nil {
		t.Fatalf("join snapshot: %v", err)
	}
	defer cleanup()
	rpath := filepath.Join(t.TempDir(), "replica.db")
	in, err := os.Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(rpath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	in.Close()
	out.Close()
	rd, err := db.Open(rpath)
	if err != nil {
		t.Fatalf("open replica: %v", err)
	}
	t.Cleanup(func() { rd.Close() })
	rep := &pushHarness{
		harness: &harness{t: t, db: rd.DB, path: rpath, feed: main.feed, srv: main.srv, fetch: main.fetch, opt: main.opt},
		cloud:   main.cloud, post: main.post,
	}
	rep.exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url', 'http://main.local') ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
	return &twoTills{main: main, replica: rep, links: links}
}

// syncFromMain is one tick's net effect on the replica: the admin bundle,
// then (links on) the cloud-links bundle. The ordering itself is the pages
// test's job.
func (tt *twoTills) syncFromMain() {
	tt.main.t.Helper()
	ctx := context.Background()
	bundle, err := data.NewSyncAdminRepo(tt.main.db).DumpAdmin(ctx)
	if err != nil {
		tt.main.t.Fatal(err)
	}
	if _, err := data.NewSyncAdminRepo(tt.replica.db).ApplyAdminWithResult(ctx, bundle); err != nil {
		tt.main.t.Fatalf("apply admin: %v", err)
	}
	if !tt.links {
		return
	}
	lb, fp, err := data.NewSyncCloudLinksRepo(tt.main.db).Dump(ctx)
	if err != nil {
		tt.main.t.Fatal(err)
	}
	if err := data.NewSyncCloudLinksRepo(tt.replica.db).Apply(ctx, lb, fp); err != nil {
		tt.main.t.Fatalf("apply links: %v", err)
	}
}

type created struct {
	taxLocal, catLocal, itemLocal string
	tax, cat, item                string // minted cloud ids
}

func (h *pushHarness) linkMap() string {
	h.t.Helper()
	rows, err := h.db.Query(`SELECT entity, cloud_id, local_id FROM cloud_links ORDER BY entity, cloud_id`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e, c, l string
		if err := rows.Scan(&e, &c, &l); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, e+"/"+c+"="+l)
	}
	return strings.Join(out, ",")
}

// mintedID is the cloud id the main sealed for the first create of kind.
func (h *pushHarness) mintedID(kind string) string {
	h.t.Helper()
	for _, ch := range h.sentChanges() {
		if ch.Kind == kind && ch.Op == opCreate {
			return ch.CloudID
		}
	}
	h.t.Fatalf("no %s create was sent", kind)
	return ""
}

// postJoinCreates: the main pulls a seed item, the replica joins, then the
// main creates a tax code, a category and an item with a barcode, and
// uploads them. The cloud accepts them under minted ids.
func postJoinCreates(t *testing.T, links bool) (*twoTills, created) {
	t.Helper()
	main := newPushHarness(t)
	main.seedPulled(1, "Seed", 100)
	tt := newReplicaOf(t, main, links)
	ctx := context.Background()
	cat := data.NewCatalogRepo(main.db)
	taxLocal, err := cat.CreateTaxCode(ctx, "Reduced 7183", 500, nil)
	if err != nil {
		t.Fatal(err)
	}
	catLocal, err := cat.CreateCategory(ctx, "Cakes 7183")
	if err != nil {
		t.Fatal(err)
	}
	c := created{taxLocal: taxLocal, catLocal: catLocal, itemLocal: "till-made-7183"}
	main.saveItem(data.ItemPatch{ID: c.itemLocal, Create: true, Name: ptrTo("Scone"), PriceMinor: ptrTo(int64(300)),
		SKU: ptrTo("I-1"), CategoryID: &catLocal, TaxCodeID: &taxLocal, Barcodes: &[]string{"5000112345670"}})
	if p := main.push(); p.Accepted < 3 || p.Pending != 0 {
		t.Fatalf("main push = %+v, want the three creates accepted (the barcode rides in the item's set)", p)
	}
	c.tax, c.cat, c.item = main.mintedID("tax_code"), main.mintedID("category"), main.mintedID("item")
	for local, cloud := range map[string]string{c.taxLocal: c.tax, c.catLocal: c.cat, c.itemLocal: c.item} {
		if local == cloud {
			t.Fatalf("minted id equals the local id %q: the scenario proves nothing", local)
		}
	}
	tt.syncFromMain()
	tt.replica.promote()
	return tt, c
}

var catalogTables = []string{"tax_codes", "categories", "items", "item_variants", "item_barcodes", "variant_barcodes"}

func (h *pushHarness) tableCounts() string {
	h.t.Helper()
	var parts []string
	for _, tb := range catalogTables {
		parts = append(parts, fmt.Sprintf("%s=%d", tb, h.count(`SELECT COUNT(*) FROM `+tb)))
	}
	return strings.Join(parts, " ")
}

// T12
func TestPromotedReplicaAdoptsMainsPostJoinCreates_7183(t *testing.T) {
	t.Run("with mirrored links", func(t *testing.T) {
		tt, c := postJoinCreates(t, true)
		r := tt.replica
		before := r.tableCounts()
		r.mustRun()
		if after := r.tableCounts(); after != before {
			t.Fatalf("the first pull changed row counts: %s -> %s", before, after)
		}
		for _, id := range []string{c.tax, c.cat, c.item} {
			for _, tb := range []string{"tax_codes", "categories", "items"} {
				if r.count(`SELECT COUNT(*) FROM `+tb+` WHERE id = ?`, id) != 0 {
					t.Fatalf("a %s row exists under the minted cloud id %s", tb, id)
				}
			}
		}
		if n := r.count(`SELECT COUNT(*) FROM cloud_apply_failures`); n != 0 {
			t.Fatalf("%d apply failures", n)
		}
		for entity, want := range map[string][2]string{
			"tax_code": {c.tax, c.taxLocal}, "category": {c.cat, c.catLocal}, "item": {c.item, c.itemLocal},
		} {
			if got, ok := r.link(entity, want[0]); !ok || got != want[1] {
				t.Fatalf("%s link = %q %v, want the main's local id %q", entity, got, ok, want[1])
			}
		}
	})
	t.Run("without mirrored links (control: the bug)", func(t *testing.T) {
		tt, c := postJoinCreates(t, false)
		r := tt.replica
		before := r.tableCounts()
		r.mustRun()
		dup := r.tableCounts() != before
		fail := r.count(`SELECT COUNT(*) FROM cloud_apply_failures`) > 0
		got, linked := r.link("item", c.item)
		wrongLink := !linked || got != c.itemLocal
		if !dup && !fail && !wrongLink {
			t.Fatal("control: the scenario no longer reproduces the bug (no duplicate, no refusal, no wrong link)")
		}
	})
}

// T13
func TestPromotedReplicaCloudEditReachesTillRow_7183(t *testing.T) {
	tt, c := postJoinCreates(t, true)
	r := tt.replica
	r.mustRun()
	v := r.myEdit("item", c.item, map[string]any{"price_minor": 450})
	r.mustRun()
	if it, ok := r.item(c.itemLocal); !ok || it.Price != 450 {
		t.Fatalf("item under the main's local id = %+v %v, want price 450", it, ok)
	}
	var lv int64
	var base string
	if err := r.db.QueryRow(`SELECT version, COALESCE(base,'') FROM cloud_links WHERE entity = 'item' AND cloud_id = ?`, c.item).Scan(&lv, &base); err != nil {
		t.Fatal(err)
	}
	if lv != v || !strings.Contains(base, "450") {
		t.Fatalf("link version %d base %s, want v%d with price 450", lv, base, v)
	}
}

// T14
func TestPromotedReplicaLocalEditUploadsUpdate_7183(t *testing.T) {
	for _, pullFirst := range []bool{false, true} {
		name := map[bool]string{false: "before first pull", true: "after first pull"}[pullFirst]
		t.Run(name, func(t *testing.T) {
			tt, c := postJoinCreates(t, true)
			r := tt.replica
			if pullFirst {
				r.mustRun()
			}
			itemsBefore := r.count(`SELECT COUNT(*) FROM items`)
			sent := len(r.sentChanges())
			r.saveItem(data.ItemPatch{ID: c.itemLocal, PriceMinor: ptrTo(int64(450))})
			r.push()
			var found bool
			for _, ch := range r.sentChanges()[sent:] {
				if ch.Kind != "item" {
					continue
				}
				found = true
				if ch.Op != opUpdate || ch.CloudID != c.item {
					t.Fatalf("item change = %+v, want an update of the main's minted id", ch)
				}
			}
			if !found {
				t.Fatal("no item change was sent")
			}
			if got := r.cloudRow("item", c.item); got == nil || num(got.Data["price_minor"]) != 450 {
				t.Fatalf("cloud row = %+v, want price 450", got)
			}
			if r.count(`SELECT COUNT(*) FROM items`) != itemsBefore {
				t.Fatal("item count changed")
			}
		})
	}
}

// T15
func TestPromotedReplicaLaggingBaseNeverRevertsCloud_7183(t *testing.T) {
	main := newPushHarness(t)
	tt := newReplicaOf(t, main, true)
	main.saveItem(data.ItemPatch{ID: "till-made-lag", Create: true, Name: ptrTo("Scone"), PriceMinor: ptrTo(int64(100)), SKU: ptrTo("LAG-1")})
	main.push()
	cloudID := main.mintedID("item")
	tt.syncFromMain() // rows and links at price 100
	main.myEdit("item", cloudID, map[string]any{"price_minor": 200})
	main.mustRun() // the main's row and base: 200
	// The replica receives only the admin bundle (row 200), not the newer links.
	bundle, err := data.NewSyncAdminRepo(main.db).DumpAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := data.NewSyncAdminRepo(tt.replica.db).ApplyAdminWithResult(context.Background(), bundle); err != nil {
		t.Fatal(err)
	}
	r := tt.replica
	if it, _ := r.item("till-made-lag"); it.Price != 200 {
		t.Fatalf("replica row price = %d, want 200", it.Price)
	}
	r.promote()
	r.saveItem(data.ItemPatch{ID: "till-made-lag", Name: ptrTo("Scone 2")})
	r.push()
	if got := r.cloudRow("item", cloudID); num(got.Data["price_minor"]) != 200 {
		t.Fatalf("cloud price = %v, want 200: a lagging base must never revert the cloud", got.Data["price_minor"])
	}
}

// T16
func TestReplicaWithMirroredLinksStaysPassive_7183(t *testing.T) {
	main := newPushHarness(t)
	main.seedPulled(1, "Seed", 100)
	tt := newReplicaOf(t, main, true)
	main.saveItem(data.ItemPatch{ID: "till-made-p", Create: true, Name: ptrTo("Scone"), PriceMinor: ptrTo(int64(300)), SKU: ptrTo("P-1")})
	main.push()
	sent := len(main.sentChanges())
	tt.syncFromMain()
	r := tt.replica
	if r.marks() != 0 || r.count(`SELECT COUNT(*) FROM cloud_outbox`) != 0 {
		t.Fatalf("a replica gained outbox rows: marks=%d", r.marks())
	}
	if _, ok := r.link("item", main.mintedID("item")); !ok {
		t.Fatal("the link was not mirrored")
	}
	r.push() // the gate lives in cloudsync; with no marks Push has nothing to send
	if got := len(r.sentChanges()); got != sent {
		t.Fatalf("the replica sent %d changes", got-sent)
	}
}

// T17
func TestPromotedReplicaMainDeletedOrRelinkedAfterJoin_7183(t *testing.T) {
	main := newPushHarness(t)
	seedLocal := main.seedPulled(1, "Seed", 100)
	tt := newReplicaOf(t, main, true)
	// (a) the cloud deletes S; the main pulls the tombstone.
	main.feed.add(feedRow{Kind: "item", CloudID: seedLocal, Version: main.feed.high + 1, Deleted: true})
	main.mustRun()
	// (b) a create the cloud rejected is re-minted under a new id.
	main.cloud.rejectNextCreate = true
	main.saveItem(data.ItemPatch{ID: "till-made-j", Create: true, Name: ptrTo("Jam"), PriceMinor: ptrTo(int64(250)), SKU: ptrTo("J-1")})
	main.push()
	main.push()
	tt.syncFromMain()
	r := tt.replica
	if _, ok := r.link("item", seedLocal); ok {
		t.Fatal("the replica kept the deleted row's link")
	}
	if got, want := r.linkMap(), main.linkMap(); got != want {
		t.Fatalf("replica links %q, want the main's %q", got, want)
	}
	r.promote()
	r.mustRun()
	if n := r.count(`SELECT COUNT(*) FROM cloud_apply_failures`); n != 0 {
		t.Fatalf("%d apply failures", n)
	}
	if n := r.count(`SELECT COUNT(*) FROM items WHERE name = 'Jam'`); n != 1 {
		t.Fatalf("%d Jam items, want exactly one", n)
	}
}

// T18
func TestPromotedReplicaUnansweredCreateKeepsMintedID_7183(t *testing.T) {
	main := newPushHarness(t)
	tt := newReplicaOf(t, main, true)
	main.saveItem(data.ItemPatch{ID: "till-made-u", Create: true, Name: ptrTo("Jam"), PriceMinor: ptrTo(int64(250)), SKU: ptrTo("U-1")})
	main.failUpload(false) // sealed, the answer never came
	minted := main.mintedID("item")
	tt.syncFromMain()
	r := tt.replica
	r.promote()
	r.saveItem(data.ItemPatch{ID: "till-made-u", PriceMinor: ptrTo(int64(260))})
	sent := len(r.sentChanges())
	r.push()
	var create *Change
	for _, ch := range r.sentChanges()[sent:] {
		if ch.Kind == "item" {
			c := ch
			create = &c
		}
	}
	if create == nil || create.Op != opCreate || create.CloudID != minted {
		t.Fatalf("sent %+v, want a create under the main's minted id %s", create, minted)
	}
	n := 0
	for _, row := range r.feed.rows {
		if row.Kind == "item" && row.CloudID != "" && !row.Deleted {
			if row.Data["name"] == "Jam" {
				n++
				if row.CloudID != minted {
					t.Fatalf("a Jam under another id %s", row.CloudID)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("the cloud holds no Jam")
	}
}
