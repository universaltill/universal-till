package cloudsync

import (
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// notYetTill runs ticks against a cloud that delivers the same directive on
// every tick, on one database, with a clock the test moves.
type notYetTill struct {
	t     *testing.T
	db    *sql.DB
	cloud *guestCloud
	url   string
	now   time.Time
}

func newNotYetTill(t *testing.T, name string, dir map[string]any, ticks int) *notYetTill {
	t.Helper()
	nt := &notYetTill{t: t, now: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)} // fixed-date:ok fake clock
	batches := make([][]map[string]any, ticks)
	for i := range batches {
		batches[i] = []map[string]any{dir}
	}
	nt.cloud = &guestCloud{batches: batches}
	srv := httptest.NewServer(nt.cloud.handler())
	t.Cleanup(srv.Close)
	nt.url = srv.URL
	nt.db = openMigratedDB(t, name).DB
	notYetNow = func() time.Time { return nt.now }
	t.Cleanup(func() { notYetNow = time.Now })
	return nt
}

func (nt *notYetTill) tick(hooks Hooks) []map[string]any {
	nt.t.Helper()
	if err := Tick(context.Background(), testCfg(nt.url), nt.db, hooks); err != nil {
		nt.t.Fatal(err)
	}
	return nt.cloud.snapshot()
}

func (nt *notYetTill) mark(id string) (string, bool) {
	v, ok, err := data.NewSettingsRepo(nt.db).Get(context.Background(), NotYetWaitPrefix+id)
	if err != nil {
		nt.t.Fatal(err)
	}
	return v, ok && v != ""
}

// A set_catalog_image for an item that the catalogue pull has not brought yet
// must wait, not fail for good: tick applies directives BEFORE the pull, so a
// gallery imported from a sales channel (queued by the cloud in the same
// moment as its item) always met an item that was "not on this till" and the
// cloud recorded the failure (images-1220).
func TestApplySetCatalogImage_ItemNotPulledYetStaysPending(t *testing.T) {
	dir := map[string]any{"id": "dir-1", "type": "set_catalog_image", "payload": map[string]any{"entity": "item", "id": "i9", "clear": true}}
	nt := newNotYetTill(t, "notyet_pending.db", dir, 3)
	calls := 0
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		calls++
		return "", NotOnTillYet("item i9 is not on this till")
	}}
	if res := nt.tick(hooks); len(res) != 0 {
		t.Fatalf("first delivery posted %v, want it left pending", res)
	}
	if _, ok := nt.mark("dir-1"); !ok {
		t.Fatal("first delivery must store when the wait started")
	}
	nt.now = nt.now.Add(notYetGrace - time.Minute)
	if res := nt.tick(hooks); len(res) != 0 {
		t.Fatalf("inside the grace window posted %v, want pending", res)
	}
	// An item that never arrives (deleted meanwhile) must not stay pending for
	// ever: it would count against the cloud's pending ceiling.
	nt.now = nt.now.Add(2 * time.Minute)
	res := nt.tick(hooks)
	if len(res) != 1 || res[0]["status"] != "failed" || res[0]["message"] != "item i9 is not on this till" {
		t.Fatalf("after the grace window posted %v, want one failed result", res)
	}
	if calls != 3 {
		t.Fatalf("hook ran %d times", calls)
	}
	if _, ok := nt.mark("dir-1"); ok {
		t.Fatal("a failed directive left its wait mark behind")
	}
}

func TestApplySetCatalogImage_OtherErrorsStayFinal(t *testing.T) {
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		return "", errors.New("the image from the cloud could not be read as a PNG or JPEG")
	}}
	d := directive{ID: "dir-2", Type: "set_catalog_image", Payload: map[string]any{"entity": "item", "id": "i1", "clear": true}}
	if status, _ := apply(context.Background(), d, hooks); status != "failed" {
		t.Fatalf("status %q, want failed", status)
	}
}

func TestApplySetCatalogImage_ArrivalAfterWaitApplies(t *testing.T) {
	dir := map[string]any{"id": "dir-3", "type": "set_catalog_image", "payload": map[string]any{"entity": "item", "id": "i1", "clear": true}}
	nt := newNotYetTill(t, "notyet_arrival.db", dir, 2)
	here := false
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		if !here {
			return "", NotOnTillYet("item i1 is not on this till")
		}
		return "images removed from item Apple", nil
	}}
	if res := nt.tick(hooks); len(res) != 0 {
		t.Fatalf("before the pull posted %v", res)
	}
	here = true
	res := nt.tick(hooks)
	if len(res) != 1 || res[0]["status"] != "applied" || res[0]["message"] != "images removed from item Apple" {
		t.Fatalf("after the pull posted %v", res)
	}
	if _, ok := nt.mark("dir-3"); ok {
		t.Fatal("an applied directive left its first-seen mark behind")
	}
}

// Review 1220 S2 (minor): a mark whose directive the cloud withdrew while it
// waited is never settled; it is dropped once it is a week old.
func TestApplySetCatalogImage_WithdrawnDirectivesMarkIsForgotten(t *testing.T) {
	dir := map[string]any{"id": "dir-new", "type": "set_catalog_image", "payload": map[string]any{"entity": "item", "id": "i2", "clear": true}}
	nt := newNotYetTill(t, "notyet_forget.db", dir, 1)
	old := nt.now.Add(-notYetForget - time.Hour).Format(time.RFC3339Nano)
	if err := data.NewSettingsRepo(nt.db).Set(context.Background(), NotYetWaitPrefix+"dir-withdrawn", old); err != nil {
		t.Fatal(err)
	}
	nt.tick(Hooks{SetCatalogImage: func(context.Context, CatalogImage) (string, error) {
		return "", NotOnTillYet("item i2 is not on this till")
	}})
	if _, ok := nt.mark("dir-withdrawn"); ok {
		t.Fatal("a week-old wait mark of a withdrawn directive must be dropped")
	}
	if _, ok := nt.mark("dir-new"); !ok {
		t.Fatal("the live directive's own mark must stay")
	}
}
