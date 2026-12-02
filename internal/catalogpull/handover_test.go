package catalogpull

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7443 (ADR-0162 amendment 2026-11-30): when the plan lapses the
// till pulls once more, drops its outbox and is master again.

// stopAfter serves fetch from the fake feed until n requests were made, then
// answers 409 catalog_master_till (the handover signal).
func stopAfter(h *harness, n int) (Fetcher, *int) {
	calls := 0
	return func(ctx context.Context, since int64, limit int) (Page, error) {
		calls++
		if calls > n {
			return Page{}, &StopError{Status: 409, Code: "catalog_master_till"}
		}
		return h.fetch(ctx, since, limit)
	}, &calls
}

// T14: an offline edit survives the final pull, an unpulled cloud edit
// arrives, nothing uploads, the outbox is dropped, the till is master again.
func TestHandover_OfflineAtDowngrade(t *testing.T) {
	h := newPushHarness(t)
	a := h.seedPulled(1, "Latte", 250)
	b := h.seedPulled(2, "Mocha", 300)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeCloud)
	h.saveItem(data.ItemPatch{ID: a, PriceMinor: ptrTo(int64(280))}) // offline edit, never uploaded
	h.myEdit("item", b, map[string]any{"name": "Mocha Large"})       // cloud edit the till never pulled
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	fetch, _ := stopAfter(h.harness, 2)
	res, err := Handover(context.Background(), h.db, fetch, h.opt)
	if err != nil || !res.Finished {
		t.Fatalf("Handover = %+v, %v; want Finished", res, err)
	}
	if it, _ := h.item(b); it.Name != "Mocha Large" {
		t.Fatalf("the unpulled cloud edit did not arrive: %q", it.Name)
	}
	if it, _ := h.item(a); it.Price != 280 {
		t.Fatalf("the offline price edit was lost: %d", it.Price)
	}
	if len(h.sentChanges()) != 0 {
		t.Fatalf("handover uploaded %d changes, want none", len(h.sentChanges()))
	}
	if h.marks() != 0 || h.setting(KeyModeSeen) != ModeTill || h.setting(KeyHandoverAt) == "" {
		t.Fatalf("marks %d mode_seen %q handover_at %q, want 0 till set", h.marks(), h.setting(KeyModeSeen), h.setting(KeyHandoverAt))
	}
	// Links and cursor stay for a re-upgrade; the cache is never written by a handover.
	if h.cursor() == 0 || h.count(`SELECT COUNT(*) FROM cloud_links WHERE entity = 'item'`) != 2 {
		t.Fatalf("cursor %d links kept %d, want both kept", h.cursor(), h.count(`SELECT COUNT(*) FROM cloud_links WHERE entity = 'item'`))
	}
}

// T15: a feed that answers 409 at once finishes the handover; links and
// cursor are unchanged.
func TestHandover_FirstCall409Finishes(t *testing.T) {
	h := newPushHarness(t)
	h.seedPulled(1, "Latte", 250)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeCloud)
	cursor := h.cursor()
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	fetch, calls := stopAfter(h.harness, 0)
	res, err := Handover(context.Background(), h.db, fetch, h.opt)
	if err != nil || !res.Finished || *calls != 1 {
		t.Fatalf("Handover = %+v, %v after %d feed calls, want Finished after 1", res, err, *calls)
	}
	if h.cursor() != cursor || h.count(`SELECT COUNT(*) FROM cloud_links`) == 0 {
		t.Fatal("cursor or links changed")
	}
}

// A failing feed keeps everything for the next tick.
func TestHandover_OtherFailureKeepsState(t *testing.T) {
	h := newPushHarness(t)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeCloud)
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	h.exec(`INSERT INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','x','2030-01-01T00:00:00Z')`)
	h.feed.status, h.feed.code = 503, "catalog_unavailable"
	res, err := Handover(context.Background(), h.db, h.fetch, h.opt)
	if res.Finished || err == nil {
		t.Fatalf("Handover = %+v, %v; want not finished with the error", res, err)
	}
	if h.marks() != 1 || h.setting(KeyModeSeen) != ModeCloud {
		t.Fatalf("marks %d mode_seen %q, want state kept", h.marks(), h.setting(KeyModeSeen))
	}
}

// T16: after a handover a local edit writes no outbox mark.
func TestHandover_NoMarksAfter(t *testing.T) {
	h := newPushHarness(t)
	id := h.seedPulled(1, "Latte", 250)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeCloud)
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	fetch, _ := stopAfter(h.harness, 0)
	if _, err := Handover(context.Background(), h.db, fetch, h.opt); err != nil {
		t.Fatal(err)
	}
	h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(999))})
	if h.marks() != 0 {
		t.Fatalf("a till-master edit left %d marks", h.marks())
	}
}
