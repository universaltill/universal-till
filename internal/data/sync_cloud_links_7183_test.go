package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ut-docs#7183 (ADR-0162 §4 amendment 2026-12-10): the main till serves its
// cloud_links read-only as their own bundle and a replica mirrors it.

func clRow(entity, cloud, local string, v int64, base string) CloudLinkRow {
	r := CloudLinkRow{Entity: entity, CloudID: cloud, LocalID: local, Version: v}
	if base != "" {
		b := base
		r.Base = &b
	}
	return r
}

type linkSnap struct {
	local   string
	version int64
	gen     int64
	echo    int64
	base    sql.NullString
	updated string
}

func linkSnapshot(t *testing.T, d *sql.DB) map[string]linkSnap {
	t.Helper()
	rows, err := d.Query(`SELECT entity, cloud_id, local_id, version, gen, echo_version, base, updated_at FROM cloud_links`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]linkSnap{}
	for rows.Next() {
		var e, c string
		var s linkSnap
		if err := rows.Scan(&e, &c, &s.local, &s.version, &s.gen, &s.echo, &s.base, &s.updated); err != nil {
			t.Fatal(err)
		}
		out[e+"/"+c] = s
	}
	return out
}

func linksGeneration(t *testing.T, d *sql.DB) int64 {
	t.Helper()
	var g int64
	if err := d.QueryRow(`SELECT generation FROM cloud_links_sync_version WHERE id = 1`).Scan(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

// T1
func TestCloudLinksBundle_CarriesTravellingColumnsOnly_7183(t *testing.T) {
	d := openMigratedDB(t, "cl-bundle.db")
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, gen, updated_at, base, echo_version) VALUES ('item', 'c2', 'l2', 3, 7, 'x', '{"price":100}', 2)`)
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('category', 'c1', 'l1', 0, 'x')`)
	b, fp, err := NewSyncCloudLinksRepo(d.DB).Dump(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Links) != 2 || b.Links[0].Entity != "category" || b.Links[1].Entity != "item" {
		t.Fatalf("bundle = %+v, want [category/c1 item/c2] in PK order", b.Links)
	}
	if b.Links[0].Base != nil || b.Links[0].Version != 0 {
		t.Fatalf("version-0 link: %+v", b.Links[0])
	}
	if b.Links[1].Base == nil || *b.Links[1].Base != `{"price":100}` || b.Links[1].Version != 3 || b.Links[1].LocalID != "l2" {
		t.Fatalf("item link: %+v", b.Links[1])
	}
	if fp == "" || fp != b.Fingerprint() {
		t.Fatalf("fingerprint %q vs %q", fp, b.Fingerprint())
	}
	raw, _ := json.Marshal(b.Links[1])
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, want := range []string{"entity", "cloud_id", "local_id", "version", "base"} {
		if _, ok := m[want]; !ok {
			t.Errorf("JSON lacks %q: %s", want, raw)
		}
	}
	for _, bad := range []string{"gen", "echo_version", "updated_at"} {
		if _, ok := m[bad]; ok {
			t.Errorf("JSON carries per-till %q: %s", bad, raw)
		}
	}
}

// T2
func TestCloudLinksBundle_GenerationMovesOnlyOnTravellingChange_7183(t *testing.T) {
	d := openMigratedDB(t, "cl-gen.db")
	ctx := context.Background()
	repo := NewCloudLinkRepo()
	sync := NewSyncCloudLinksRepo(d.DB)
	g0 := linksGeneration(t, d.DB)
	step := func(name string, move bool, fn func()) {
		t.Helper()
		before := linksGeneration(t, d.DB)
		_, fpBefore, _ := sync.Dump(ctx)
		fn()
		after := linksGeneration(t, d.DB)
		_, fpAfter, _ := sync.Dump(ctx)
		if move && after == before {
			t.Errorf("%s: counter did not move", name)
		}
		// Tester (ut-docs#7183): the cached Dump must follow the counter, or
		// a replica is served a stale bundle after a link change.
		if move && fpAfter == fpBefore {
			t.Errorf("%s: Dump served the cached fingerprint after a travelling change", name)
		}
		if !move && (after != before || fpAfter != fpBefore) {
			t.Errorf("%s: counter moved %d -> %d or fingerprint changed", name, before, after)
		}
	}
	step("insert", true, func() {
		if err := repo.Upsert(ctx, d.DB, CloudLink{Entity: "item", CloudID: "c1", LocalID: "l1", Version: 1}); err != nil {
			t.Fatal(err)
		}
	})
	step("set base", true, func() {
		if err := repo.SetBase(ctx, d.DB, "item", "c1", `{"a":1}`); err != nil {
			t.Fatal(err)
		}
	})
	step("same base", false, func() {
		if err := repo.SetBase(ctx, d.DB, "item", "c1", `{"a":1}`); err != nil {
			t.Fatal(err)
		}
	})
	step("touch gen", false, func() {
		if err := repo.Touch(ctx, d.DB, "item", "c1", 9); err != nil {
			t.Fatal(err)
		}
	})
	step("set echo", false, func() {
		if err := repo.SetEcho(ctx, d.DB, "item", "c1", 4); err != nil {
			t.Fatal(err)
		}
	})
	step("clear echoes", false, func() {
		if err := repo.ClearEchoes(ctx, d.DB); err != nil {
			t.Fatal(err)
		}
	})
	step("no-op upsert", false, func() {
		// Upsert always SETs version/local_id; an identical value must not bump.
		if err := repo.Upsert(ctx, d.DB, CloudLink{Entity: "item", CloudID: "c1", LocalID: "l1", Version: 1, Gen: 9}); err != nil {
			t.Fatal(err)
		}
	})
	step("re-point", true, func() {
		if err := repo.Upsert(ctx, d.DB, CloudLink{Entity: "item", CloudID: "c1", LocalID: "l9", Version: 1, Gen: 9}); err != nil {
			t.Fatal(err)
		}
	})
	step("delete", true, func() {
		if err := repo.Delete(ctx, d.DB, "item", "c1"); err != nil {
			t.Fatal(err)
		}
	})
	if linksGeneration(t, d.DB) <= g0 {
		t.Fatal("generation never moved")
	}
}

// T3
func TestApplyCloudLinks_MirrorsMainWholesale_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-mirror.db")
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, gen, updated_at, base, echo_version) VALUES ('item', 'A', 'la', 1, 3, 'x', '{"p":1}', 1)`)
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'B', 'lb', 1, 'x')`)
	repo := NewSyncCloudLinksRepo(d.DB)
	b := CloudLinksBundle{Links: []CloudLinkRow{clRow("item", "A", "la", 4, `{"p":4}`), clRow("item", "C", "lc", 2, "")}}
	if err := repo.Apply(context.Background(), b, "v1"); err != nil {
		t.Fatal(err)
	}
	got := linkSnapshot(t, d.DB)
	a := got["item/A"]
	if a.version != 4 || a.base.String != `{"p":4}` || a.echo != 0 || a.gen != 3 {
		t.Errorf("A = %+v, want v4 base4 echo0 gen3", a)
	}
	if _, ok := got["item/B"]; ok {
		t.Error("B survived the mirror")
	}
	c, ok := got["item/C"]
	if !ok || c.gen != 0 || c.echo != 0 || c.version != 2 || c.base.Valid {
		t.Errorf("C = %+v ok=%v", c, ok)
	}
	if v, _ := settingVal(t, d.DB, SyncCloudLinksVersionKey); v != "v1" {
		t.Errorf("version setting = %q", v)
	}
}

// T4
func TestApplyCloudLinks_RepointPropagates_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-repoint.db")
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'K', 'old', 1, 'x')`)
	b := CloudLinksBundle{Links: []CloudLinkRow{clRow("item", "K", "new", 1, "")}}
	if err := NewSyncCloudLinksRepo(d.DB).Apply(context.Background(), b, "v"); err != nil {
		t.Fatal(err)
	}
	id, ok, err := NewCloudLinkRepo().LocalID(context.Background(), d.DB, "item", "K")
	if err != nil || !ok || id != "new" {
		t.Fatalf("LocalID = %q %v %v, want new", id, ok, err)
	}
}

// T5
func TestApplyCloudLinks_RefusesOnNonReplica_7183(t *testing.T) {
	d := openMigratedDB(t, "cl-nonreplica.db")
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'A', 'la', 1, 'x')`)
	before := linkSnapshot(t, d.DB)
	b := CloudLinksBundle{Links: []CloudLinkRow{clRow("item", "Z", "lz", 1, "")}}
	err := NewSyncCloudLinksRepo(d.DB).Apply(context.Background(), b, "v")
	if !errors.Is(err, ErrNotReplica) {
		t.Fatalf("err = %v, want ErrNotReplica", err)
	}
	after := linkSnapshot(t, d.DB)
	if fmt.Sprint(before) != fmt.Sprint(after) {
		t.Errorf("cloud_links changed: %v -> %v", before, after)
	}
	if _, ok := settingVal(t, d.DB, SyncCloudLinksVersionKey); ok {
		t.Error("version setting written on a main till")
	}
}

// T6
func TestApplyCloudLinks_SkipsInvalidRowKeepsExisting_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-invalid.db")
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'keepme', 'lk', 1, 'x')`)
	obExec(t, d.DB, `INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('item', 'gone', 'lg', 1, 'x')`)
	badBase := "{not json"
	neg := clRow("item", "neg", "ln", -1, "")
	oversize := clRow("item", strings.Repeat("x", 257), "lo", 1, "")
	b := CloudLinksBundle{Links: []CloudLinkRow{
		clRow("item", "", "l0", 1, ""),
		{Entity: "item", CloudID: "keepme", LocalID: "lk", Version: 2, Base: &badBase}, // invalid, existing key kept
		neg, oversize,
		clRow("item", "good", "lgood", 5, `{"a":1}`),
	}}
	if err := NewSyncCloudLinksRepo(d.DB).Apply(context.Background(), b, "v"); err != nil {
		t.Fatal(err)
	}
	got := linkSnapshot(t, d.DB)
	if s, ok := got["item/keepme"]; !ok || s.version != 1 {
		t.Errorf("existing link whose row arrived invalid: %+v ok=%v (want kept untouched)", s, ok)
	}
	if _, ok := got["item/gone"]; ok {
		t.Error("absent link not deleted")
	}
	if s, ok := got["item/good"]; !ok || s.version != 5 {
		t.Errorf("valid row not applied: %+v", s)
	}
	if len(got) != 2 {
		t.Errorf("links = %v, want keepme and good only", got)
	}
}

// T7
func TestApplyCloudLinks_UnchangedBundleWritesNothing_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-nochange.db")
	repo := NewSyncCloudLinksRepo(d.DB)
	b := CloudLinksBundle{Links: []CloudLinkRow{clRow("item", "A", "la", 1, `{"a":1}`), clRow("item", "B", "lb", 2, "")}}
	if err := repo.Apply(context.Background(), b, "v"); err != nil {
		t.Fatal(err)
	}
	before := linkSnapshot(t, d.DB)
	g := linksGeneration(t, d.DB)
	time.Sleep(1100 * time.Millisecond) // updated_at has second resolution
	if err := repo.Apply(context.Background(), b, "v"); err != nil {
		t.Fatal(err)
	}
	if after := linkSnapshot(t, d.DB); fmt.Sprint(before) != fmt.Sprint(after) {
		t.Errorf("links rewritten: %v -> %v", before, after)
	}
	if linksGeneration(t, d.DB) != g {
		t.Error("counter moved on an unchanged bundle")
	}
}

// T8
func TestApplyCloudLinks_ChunksAndWritesVersionLast_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-chunks.db")
	repo := NewSyncCloudLinksRepo(d.DB)
	var links []CloudLinkRow
	for i := 0; i < 1201; i++ {
		links = append(links, clRow("item", fmt.Sprintf("c%05d", i), fmt.Sprintf("l%05d", i), 1, ""))
	}
	b := CloudLinksBundle{Links: links}
	if cloudLinksApplyChunk != 500 {
		t.Fatalf("chunk = %d, want 500", cloudLinksApplyChunk)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cloudLinksAfterChunk = func(n int) {
		if n == 1 {
			cancel()
		}
	}
	t.Cleanup(func() { cloudLinksAfterChunk = nil })
	if err := repo.Apply(ctx, b, "v1"); err == nil {
		t.Fatal("cancelled apply returned nil")
	}
	if got := len(linkSnapshot(t, d.DB)); got != 500 {
		t.Fatalf("after the first chunk: %d links, want 500", got)
	}
	if _, ok := settingVal(t, d.DB, SyncCloudLinksVersionKey); ok {
		t.Fatal("version written before the last chunk")
	}
	cloudLinksAfterChunk = nil
	if err := repo.Apply(context.Background(), b, "v1"); err != nil {
		t.Fatal(err)
	}
	if got := len(linkSnapshot(t, d.DB)); got != 1201 {
		t.Fatalf("links = %d, want 1201", got)
	}
	if v, _ := settingVal(t, d.DB, SyncCloudLinksVersionKey); v != "v1" {
		t.Errorf("version = %q", v)
	}
}

// T9
func TestStockUploadPending_PromotedReplicaFindsMirroredLink_7183(t *testing.T) {
	f := newStockUploadFixture(t)
	mustExec(t, f.d, `INSERT INTO settings (key, value) VALUES ('sync.primary_url', 'http://main.local')`)
	f.item(t, "X", "") // the main's local id, no link yet
	f.setStock(t, "X", "", 5)
	ctx := context.Background()
	rows, err := f.repo.Pending(ctx, 0, time.Now(), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("control: Pending = %v %v, want nothing (waits for a link)", rows, err)
	}
	b := CloudLinksBundle{Links: []CloudLinkRow{clRow("item", "K", "X", 1, "")}}
	if err := NewSyncCloudLinksRepo(f.d.DB).Apply(ctx, b, "v"); err != nil {
		t.Fatal(err)
	}
	if err := NewSettingsRepo(f.d.DB).PromoteReplica(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err = f.repo.Pending(ctx, 0, time.Now(), 10)
	if err != nil || len(rows) != 1 || rows[0].ItemCloudID != "K" {
		t.Fatalf("Pending = %+v %v, want X's row with item_cloud_id K", rows, err)
	}
}

// F7: no committed intermediate state of a chunked apply holds two links for
// one local id of an entity (a promote between chunks would freeze it).
func TestApplyCloudLinks_NoDuplicateLocalIDBetweenChunks_7183(t *testing.T) {
	d := openReplicaDB(t, "cl-nodup.db")
	repo := NewSyncCloudLinksRepo(d.DB)
	// Start: a->X, b->Y, d->Z. Main now: a->Y, b->X (swap), d gone,
	// e->Z (the freed local id re-linked under another cloud id).
	if err := repo.Apply(context.Background(), CloudLinksBundle{Links: []CloudLinkRow{
		clRow("item", "a", "X", 1, ""), clRow("item", "b", "Y", 1, ""), clRow("item", "d", "Z", 1, ""),
	}}, "v1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func(old int) func() { return func() { cloudLinksApplyChunk = old; cloudLinksAfterChunk = nil } }(cloudLinksApplyChunk))
	cloudLinksApplyChunk = 1
	steps := 0
	cloudLinksAfterChunk = func(int) {
		steps++
		var dup int
		if err := d.DB.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM cloud_links GROUP BY entity, local_id HAVING COUNT(*) > 1)`).Scan(&dup); err != nil {
			t.Error(err)
		}
		if dup != 0 {
			t.Errorf("after chunk %d: %d local id(s) linked twice: %v", steps, dup, linkSnapshot(t, d.DB))
		}
	}
	if err := repo.Apply(context.Background(), CloudLinksBundle{Links: []CloudLinkRow{
		clRow("item", "a", "Y", 1, ""), clRow("item", "b", "X", 1, ""), clRow("item", "e", "Z", 1, ""),
	}}, "v2"); err != nil {
		t.Fatal(err)
	}
	got := linkSnapshot(t, d.DB)
	if len(got) != 3 || got["item/a"].local != "Y" || got["item/b"].local != "X" || got["item/e"].local != "Z" {
		t.Fatalf("final state = %+v", got)
	}
}
